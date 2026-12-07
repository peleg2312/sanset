package api

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

// App and owner tags (api.apps, Settings > Apps): every VM, host, datastore,
// LUN and storage group gets an application from, in order,
//  1. an explicit tag (CSV import) on the object,
//  2. the first rule of its kind whose pattern matches its name,
//  3. what it belongs to or who uses it: a VM or host takes its cluster's
//     app; a LUN its datastore's or storage group's own app, else the app
//     most of its VMs have (datastore and RDM), else its OpenShift cluster's;
//     a datastore, storage group or host the app most of its VMs (devices) have.
// The result is computed once per snapshot and settings change, and drives
// the app filters (VMs, LUNs, capacity) and the Apps showback page.

// How an object got its app.
const (
	appByTag     = "tag"     // explicit (CSV)
	appByRule    = "rule"    // a rule matched its name
	appByCluster = "cluster" // its vSphere cluster has an app
	appByStorage = "storage" // its datastore or storage group has one
	appByUse     = "use"     // most of the VMs (or devices) using it have one
)

// appNone in a filter means "objects with no app".
const appNone = "-"

type appRef struct{ App, Owner, By string }

type appRule struct {
	re         *regexp.Regexp
	app, owner string
}

// appRules is api.apps compiled.
type appRules struct {
	rules  map[string][]appRule                // by kind
	tags   map[string]map[string]config.AppTag // kind -> lower-case name
	intern map[string]string
	nRules int
	nTags  int
}

func compileApps(a config.Apps) *appRules {
	r := &appRules{rules: map[string][]appRule{}, tags: map[string]map[string]config.AppTag{}, intern: map[string]string{}}
	for _, x := range a.Rules {
		re, err := regexp.Compile(x.Match)
		if err != nil || x.Match == "" {
			continue // validation refused it already
		}
		app := x.App
		if app == "" {
			app = "$0"
			if re.NumSubexp() > 0 {
				app = "$1"
			}
		}
		r.rules[x.Kind] = append(r.rules[x.Kind], appRule{re, app, x.Owner})
		r.nRules++
	}
	tags, err := config.ParseAppTags(a.Tags)
	if err != nil {
		slog.Warn("apps: tags ignored", "err", err)
	}
	for _, t := range tags {
		m := r.tags[t.Kind]
		if m == nil {
			m = map[string]config.AppTag{}
			r.tags[t.Kind] = m
		}
		m[strings.ToLower(t.Name)] = t
		r.nTags++
	}
	return r
}

func (r *appRules) str(s string) string {
	if v, ok := r.intern[s]; ok {
		return v
	}
	r.intern[s] = s
	return s
}

// own is an object's own app: an explicit tag (by "scope/name" or by name),
// else the first rule of its kind that matches. scope is the vCenter (VMs,
// hosts, datastores) or the array (storage groups); empty for the rest.
func (r *appRules) own(kind, scope, name string) appRef {
	if name == "" {
		return appRef{}
	}
	if m := r.tags[kind]; m != nil {
		lname := strings.ToLower(name)
		t, ok := m[strings.ToLower(scope)+"/"+lname]
		if !ok || scope == "" {
			t, ok = m[lname]
		}
		if ok {
			return appRef{r.str(t.App), r.str(t.Owner), appByTag}
		}
	}
	for _, x := range r.rules[kind] {
		if m := x.re.FindStringSubmatchIndex(name); m != nil {
			if app := strings.TrimSpace(string(x.re.ExpandString(nil, x.app, name, m))); app != "" {
				return appRef{r.str(app), r.str(x.owner), appByRule}
			}
		}
	}
	return appRef{}
}

// appIndex is every object's app for one snapshot and one api.apps.
type appIndex struct {
	g                          *topology.AppGraph
	vm, host, ds, lun, sg      []appRef // aligned with g's slices
	vmByKey, lunByNAA, sgByKey map[string]int
	lunByID                    map[int64]int
	ocp                        map[string]appRef // OpenShift clusters' own apps
	owner                      map[string]string // each app's owner team (the most common one)
	nRules, nTags              int
}

// tally counts apps; top is the most common (ties: first by name).
type tally map[string]int

func (t tally) top() string {
	best, n := "", 0
	for a, c := range t {
		if a != "" && (c > n || (c == n && a < best)) {
			best, n = a, c
		}
	}
	return best
}

func inc(ts []tally, i int, app string) {
	if app == "" {
		return
	}
	if ts[i] == nil {
		ts[i] = tally{}
	}
	ts[i][app]++
}

func buildAppIndex(g *topology.AppGraph, r *appRules) *appIndex {
	x := &appIndex{g: g, nRules: r.nRules, nTags: r.nTags,
		vm: make([]appRef, len(g.VMs)), host: make([]appRef, len(g.Hosts)), ds: make([]appRef, len(g.Datastores)),
		lun: make([]appRef, len(g.LUNs)), sg: make([]appRef, len(g.Groups)),
		vmByKey: make(map[string]int, len(g.VMs)), lunByNAA: make(map[string]int, len(g.LUNs)), sgByKey: make(map[string]int, len(g.Groups)),
		lunByID: make(map[int64]int, len(g.LUNs)), ocp: map[string]appRef{}, owner: map[string]string{}}
	owners := map[string]tally{}
	seen := func(a appRef) appRef {
		if a.App != "" && a.Owner != "" {
			if owners[a.App] == nil {
				owners[a.App] = tally{}
			}
			owners[a.App][a.Owner]++
		}
		return a
	}
	used := func(app, by string) appRef { return appRef{App: app, By: by} } // owner filled at the end

	clusters := map[string]appRef{}
	cluster := func(name string) appRef {
		if name == "" {
			return appRef{}
		}
		v, ok := clusters[name]
		if !ok {
			v = seen(r.own("cluster", "", name))
			v.By = appByCluster
			clusters[name] = v
		}
		return v
	}
	for _, c := range g.OCPClusters {
		x.ocp[c] = seen(r.own("ocp", "", c))
	}
	ocpOwn := func(c string) appRef {
		if v, ok := x.ocp[c]; ok {
			return v
		}
		return seen(r.own("ocp", "", c))
	}

	// Own apps of storage.
	dsIdx := make(map[int64]int, len(g.Datastores))
	dsOwn := make([]appRef, len(g.Datastores))
	for i, d := range g.Datastores {
		dsIdx[d.ID] = i
		dsOwn[i] = seen(r.own("datastore", d.VC, d.Name))
	}
	lunOwn := make([]appRef, len(g.LUNs))
	for i, l := range g.LUNs {
		x.lunByID[l.ID], x.lunByNAA[l.NAA] = i, i
		lunOwn[i] = seen(r.own("lun", "", l.NAA))
	}
	sgOwn := make([]appRef, len(g.Groups))
	for i, k := range g.Groups {
		x.sgByKey[k] = i
		array, sg, _ := strings.Cut(k, "/")
		sgOwn[i] = seen(r.own("sg", array, sg))
	}

	// VMs: own, else their cluster's.
	vmIdx := make(map[int64]int, len(g.VMs))
	for i, v := range g.VMs {
		vmIdx[v.ID] = i
		x.vmByKey[v.VC+"/"+v.Name] = i
		ref := seen(r.own("vm", v.VC, v.Name))
		if ref.App == "" {
			ref = cluster(v.Cluster)
		}
		x.vm[i] = ref
	}

	// Who uses what.
	dsUsers, lunUsers, hostUsers := make([]tally, len(g.Datastores)), make([]tally, len(g.LUNs)), make([]tally, len(g.Hosts))
	hostIdx := make(map[int64]int, len(g.Hosts))
	for i, h := range g.Hosts {
		hostIdx[h.ID] = i
	}
	for i, v := range g.VMs {
		app := x.vm[i].App
		if di, ok := dsIdx[v.Datastore]; ok {
			inc(dsUsers, di, app)
			if li, ok := x.lunByID[g.Datastores[di].LUN]; ok {
				inc(lunUsers, li, app)
			}
		}
		if hi, ok := hostIdx[v.Host]; ok {
			inc(hostUsers, hi, app)
		}
	}
	for _, rd := range g.RDMs {
		vi, ok1 := vmIdx[rd[0]]
		li, ok2 := x.lunByID[rd[1]]
		if ok1 && ok2 {
			inc(lunUsers, li, x.vm[vi].App)
		}
	}
	lunDs := make([]appRef, len(g.LUNs)) // the own app of a datastore on the LUN
	for i, d := range g.Datastores {
		if li, ok := x.lunByID[d.LUN]; ok && dsOwn[i].App != "" && lunDs[li].App == "" {
			lunDs[li] = dsOwn[i]
		}
	}

	// LUNs: own, datastore's, storage group's, most of their VMs', OpenShift cluster's.
	for li, l := range g.LUNs {
		ref := lunOwn[li]
		if ref.App == "" && lunDs[li].App != "" {
			ref = lunDs[li]
			ref.By = appByStorage
		}
		if ref.App == "" && len(l.Groups) > 0 {
			gs := slices.Clone(l.Groups)
			slices.SortFunc(gs, func(a, b int) int { return cmp.Compare(g.Groups[a], g.Groups[b]) })
			for _, gi := range gs {
				if sgOwn[gi].App != "" {
					ref = sgOwn[gi]
					ref.By = appByStorage
					break
				}
			}
		}
		if ref.App == "" {
			if a := lunUsers[li].top(); a != "" {
				ref = used(a, appByUse)
			}
		}
		if ref.App == "" {
			for _, c := range l.OCP {
				if o := ocpOwn(c); o.App != "" {
					ref = o
					ref.By = appByUse
					break
				}
			}
		}
		x.lun[li] = ref
	}

	// Storage groups: own, else most of their devices'.
	sgUsers := make([]tally, len(g.Groups))
	for li, l := range g.LUNs {
		for _, gi := range l.Groups {
			inc(sgUsers, gi, x.lun[li].App)
		}
	}
	for gi := range g.Groups {
		x.sg[gi] = sgOwn[gi]
		if x.sg[gi].App == "" {
			if a := sgUsers[gi].top(); a != "" {
				x.sg[gi] = used(a, appByUse)
			}
		}
	}

	// Datastores: own, most of their VMs', else their LUN's.
	for di, d := range g.Datastores {
		ref := dsOwn[di]
		if ref.App == "" {
			if a := dsUsers[di].top(); a != "" {
				ref = used(a, appByUse)
			}
		}
		if li, ok := x.lunByID[d.LUN]; ok && ref.App == "" && x.lun[li].App != "" {
			ref = x.lun[li]
			ref.By = appByStorage
		}
		x.ds[di] = ref
	}

	// Hosts: own, their cluster's, most of their VMs'.
	for hi, h := range g.Hosts {
		ref := seen(r.own("host", h.VC, h.Name))
		if ref.App == "" {
			ref = cluster(h.Cluster)
		}
		if ref.App == "" {
			if a := hostUsers[hi].top(); a != "" {
				ref = used(a, appByUse)
			}
		}
		x.host[hi] = ref
	}

	for app, t := range owners {
		x.owner[app] = t.top()
	}
	for _, refs := range [][]appRef{x.vm, x.host, x.ds, x.lun, x.sg} {
		for i := range refs {
			if refs[i].App != "" && refs[i].Owner == "" {
				refs[i].Owner = x.owner[refs[i].App]
			}
		}
	}
	return x
}

// appMatch: an app filter ("" any, "-" none, else the app, any case).
func appMatch(filter, app string) bool {
	switch filter {
	case "":
		return true
	case appNone:
		return app == ""
	}
	return strings.EqualFold(filter, app)
}

func (x *appIndex) vmApp(vc, name string) string {
	if x == nil {
		return ""
	}
	if i, ok := x.vmByKey[vc+"/"+name]; ok {
		return x.vm[i].App
	}
	return ""
}

func (x *appIndex) lunApp(naa string) string {
	if x == nil {
		return ""
	}
	if i, ok := x.lunByNAA[naa]; ok {
		return x.lun[i].App
	}
	return ""
}

// groupApp is a capacity row's app: a PowerMax storage group's.
func (x *appIndex) groupApp(platform, array, group string) string {
	if x == nil || platform != "powermax" {
		return ""
	}
	if i, ok := x.sgByKey[array+"/"+group]; ok {
		return x.sg[i].App
	}
	return ""
}

// holdingApp is a device's app for the showback: its LUN's, else its storage
// group's, else its OpenShift cluster's.
func (x *appIndex) holdingApp(h *topology.Holding) appRef {
	if i, ok := x.lunByID[h.LUN]; ok && h.LUN != 0 && x.lun[i].App != "" {
		return x.lun[i]
	}
	if h.Platform == "powermax" {
		for _, g := range h.Groups {
			if i, ok := x.sgByKey[h.Array+"/"+g]; ok && x.sg[i].App != "" {
				return x.sg[i]
			}
		}
	}
	if h.OCP != "" {
		if o := x.ocp[h.OCP]; o.App != "" {
			return appRef{o.App, o.Owner, appByUse}
		}
	}
	return appRef{}
}

// vmIDs and lunIDs are the row ids an app filter keeps (never nil).
func (x *appIndex) vmIDs(app string) []int64 {
	out := []int64{}
	for i, v := range x.g.VMs {
		if appMatch(app, x.vm[i].App) {
			out = append(out, v.ID)
		}
	}
	return out
}

func (x *appIndex) lunIDs(app string) []int64 {
	out := []int64{}
	for i, l := range x.g.LUNs {
		if appMatch(app, x.lun[i].App) {
			out = append(out, l.ID)
		}
	}
	return out
}

// SetApps replaces the app rules and tags (Settings screen or config reload).
func (s *Server) SetApps(a config.Apps) {
	s.srcMu.Lock()
	s.Apps = a
	s.appGen++
	s.srcMu.Unlock()
	s.appsCache.reset()
}

func (s *Server) appConf() (config.Apps, int) {
	s.srcMu.Lock()
	defer s.srcMu.Unlock()
	return s.Apps, s.appGen
}

// appIndex is the snapshot's apps under the current settings (cached).
func (s *Server) appIndex(t *topology.Snapshot) (*appIndex, error) {
	conf, gen := s.appConf()
	return s.appCache.get(t, fmt.Sprint("apps:", gen), func() (*appIndex, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		g, err := t.AppGraph(ctx)
		if err != nil {
			return nil, err
		}
		t0 := time.Now()
		x := buildAppIndex(g, compileApps(conf))
		slog.Debug("apps resolved", "vms", len(g.VMs), "luns", len(g.LUNs), "took", time.Since(t0))
		return x, nil
	})
}

// appIndexFor is the app index for a list request: built (waited for) when
// the request filters on an app, else used only if it is ready, so a list
// never waits for it; a background build is started for the next page.
func (s *Server) appIndexFor(t *topology.Snapshot, filter string) (*appIndex, error) {
	if filter != "" {
		return s.appIndex(t)
	}
	_, gen := s.appConf()
	if x, ok := s.appCache.peek(t, fmt.Sprint("apps:", gen)); ok {
		return x, nil
	}
	go func() {
		if _, err := s.appIndex(t); err != nil {
			slog.Warn("apps: index", "err", err)
		}
	}()
	return nil, nil
}

// AppRow is one application on the Apps page.
type AppRow struct {
	App, Owner                           string
	VMs, Hosts, Datastores, LUNs, Groups int
	Tagged                               int      // VMs tagged by name (tag or rule), not through their cluster
	Bytes                                int64    // provisioned: devices and volumes
	Used, Growth                         *float64 // PowerMax allocated, and its 30-day change
	UsedOf                               int64    // the provisioned bytes Used covers
	Slow                                 *int     // VMs slow now; nil when metrics are not there
}

type appsResp struct {
	Apps        []AppRow
	None        AppRow // objects with no app
	Rules, Tags int
	Bytes       int64
	MetricsErr  string `json:",omitempty"` // used space or slow VMs not read
	SlowCapped  bool   `json:",omitempty"` // more slow VMs than the estate lists: counts are a floor
	Kinds       []string
}

func (s *Server) appsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/apps", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		sha, _ := s.Snaps.Info()
		_, gen := s.appConf()
		return s.appsCache.get(fmt.Sprint(sha, gen), func() (*appsResp, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			return s.loadApps(ctx, t)
		})
	}))
}

func (s *Server) loadApps(ctx context.Context, t *topology.Snapshot) (*appsResp, error) {
	x, err := s.appIndex(t)
	if err != nil {
		return nil, err
	}
	g := x.g
	rows := map[string]*AppRow{}
	row := func(app string) *AppRow {
		r := rows[app]
		if r == nil {
			r = &AppRow{App: app, Owner: x.owner[app]}
			rows[app] = r
		}
		return r
	}
	for i := range g.VMs {
		r := row(x.vm[i].App)
		r.VMs++
		if b := x.vm[i].By; b == appByTag || b == appByRule {
			r.Tagged++
		}
	}
	for _, ref := range x.host {
		row(ref.App).Hosts++
	}
	for _, ref := range x.ds {
		row(ref.App).Datastores++
	}
	for _, ref := range x.lun {
		row(ref.App).LUNs++
	}
	for _, ref := range x.sg {
		row(ref.App).Groups++
	}

	out := &appsResp{Rules: x.nRules, Tags: x.nTags, Kinds: config.AppKinds}
	// Capacity: PowerMax and PowerFlex from the holdings (with used space
	// from the capacity breakdown), other devices ESXi sees (NetApp) by size.
	if hs, err := t.Holdings(ctx); err == nil {
		var alloc map[string][2]*float64
		if b, err := s.breakdown(ctx, t); err == nil {
			alloc = b.alloc
			if b.summary.MetricsErr != "" {
				out.MetricsErr = b.summary.MetricsErr
			}
		}
		bd := buildBreakdownBy(hs, func(h *topology.Holding) (string, string) {
			a := x.holdingApp(h)
			return a.App, a.By
		}, alloc)
		for _, o := range bd.owners {
			r := row(o.Owner)
			r.Bytes, r.Used, r.Growth, r.UsedOf = o.Bytes, o.Used, o.Growth, o.UsedOf
		}
		held := make(map[int64]bool, len(hs))
		for _, h := range hs {
			if h.LUN != 0 {
				held[h.LUN] = true
			}
		}
		for i, l := range g.LUNs {
			if !held[l.ID] {
				row(x.lun[i].App).Bytes += l.Bytes
			}
		}
	} else {
		return nil, err
	}
	// Slow VMs now, from the cached estate.
	if s.Metrics != nil {
		e, err := s.estateCache.get("estate", func() (*Estate, error) {
			c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			return s.loadEstate(c, t)
		})
		if err != nil {
			out.MetricsErr = cmp.Or(out.MetricsErr, err.Error())
		} else {
			for _, r := range rows {
				r.Slow = new(int)
			}
			for _, k := range e.slowKeys {
				vc, name, _ := strings.Cut(k, "/")
				if r := rows[x.vmApp(vc, name)]; r != nil {
					*r.Slow++
				}
			}
			out.SlowCapped = e.slowCapped
		}
	} else if out.MetricsErr == "" {
		out.MetricsErr = errMetricsOff.Error()
	}
	out.Apps = []AppRow{}
	for app, r := range rows {
		out.Bytes += r.Bytes
		if app == "" {
			out.None = *r
			continue
		}
		out.Apps = append(out.Apps, *r)
	}
	slices.SortFunc(out.Apps, func(a, b AppRow) int {
		return cmp.Or(cmp.Compare(b.Bytes, a.Bytes), cmp.Compare(b.VMs, a.VMs), cmp.Compare(a.App, b.App))
	})
	return out, nil
}
