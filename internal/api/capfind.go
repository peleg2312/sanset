package api

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// Capacity search (/api/capacity/find) and overview (/api/capacity/overview):
// one list over arrays, pools (SRPs, aggregates, PowerFlex pools), storage
// groups, owners, datastores and datastore clusters, each with size, used,
// free, growth and runway where known. Built from the pools answer (metrics,
// 60 s), the owner breakdown (per snapshot) and the datastores (per snapshot),
// kept a minute, then filtered, sorted and paged per request (docs/capacity.md).

// CapRow is one object in the capacity search.
type CapRow struct {
	Kind     string // array | pool | group | owner | datastore | dscluster
	Platform string // powermax | powerflex | ontap | "" (owners, datastores on unknown storage)
	Name     string
	Array    string // array serial, PowerFlex system or ONTAP cluster; datastores: the array under the device
	VC       string `json:",omitempty"` // datastores and datastore clusters
	Parent   string `json:",omitempty"` // pool: none; group: owner; datastore: datastore cluster
	Size     int64  // pool and array: usable; group, owner: given (provisioned); datastore: its size
	Used     *float64
	Free     *float64 // pools and arrays only: what is left to give out
	Pct      *float64 // Used / Size
	Growth   *float64 // bytes over 30 days (trend for pools, measured for groups and owners)
	DaysLeft *float64 // pools and arrays: days until full at the trend
	Count    int      // array: pools; group: LUNs; owner: groups; datastore cluster: datastores
	VMs      int      `json:",omitempty"`
	NAA      string   `json:",omitempty"` // datastore: head device
	UsedBy   string   `json:",omitempty"` // what Used means when it is not plain: "array" (written on the array)
	Trend    string   `json:",omitempty"` // pools and arrays with no runway: "new" (under minTrendDays of history) | "stale" (old numbers)
	// FirstPool: array rows with more than one pool, the pool whose runway
	// DaysLeft is (the array is "full" when its first pool is, whatever
	// space the others have). "" when the array's own sum is sooner.
	FirstPool string `json:",omitempty"`
	// Note and Tone: NetApp LUN volume rows say why they fill (netapp_volfill.go); VAST quota rows their path.
	Note string `json:",omitempty"`
	Tone string `json:",omitempty"`
	// Datastores and datastore clusters with vSphere's numbers (capds_vsphere.go):
	// Used is then capacity - free (UsedBy "vsphere"), ArrayUsed what the array
	// holds for the LUN, Provisioned what thin disks may grow to, Overcommit
	// Provisioned / Size. nil = not read.
	ArrayUsed   *float64 `json:",omitempty"`
	Provisioned *float64 `json:",omitempty"`
	Overcommit  *float64 `json:",omitempty"`
	vs          *dsAgg
}

type capIndex struct {
	rows   []CapRow
	errors []string
}

type capFindResp struct {
	Rows   []CapRow
	Total  int
	Kinds  map[string]int // matches per kind before the kind filter, for the kind chips
	Errors []string       `json:",omitempty"`
}

// capScope narrows the overview to the list's own filters (platform, array, vCenter).
type capScope struct{ Platform, Array, VC string }

type capOverview struct {
	Used, Total, Free float64
	Pools, Arrays     int
	// NotRead: arrays and clusters sources list but SANset could not read. Not in
	// Arrays and not zero capacity: the page says "N arrays not read".
	NotRead        int      `json:",omitempty"`
	Soon           []CapRow // pools that fill within warn days, soonest first (the first 8)
	SoonN          int      // how many pools fill within warn days (Soon holds the first 8)
	Full           int      // pools at or over 90%
	Growers        []CapRow // fastest growing pools and storage groups over 30 days
	Shrinkers      int      // pools getting emptier
	Datastores     int
	DatastoreBytes int64
	Warn           int
	Errors         []string `json:",omitempty"`
	// NoTrend: pools with no runway yet (too new or old numbers), so "0
	// full within N days" is not read as "none will fill".
	NoTrend int `json:",omitempty"`
}

func (s *Server) capFindRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/capacity/find", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		ix, err := s.capIndexAt(w, r, t)
		if err != nil {
			return nil, err
		}
		return findCap(ix, r.URL.Query(), page(r)), nil
	}))
	mux.HandleFunc("GET /api/capacity/overview", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		ix, err := s.capIndexAt(w, r, t)
		if err != nil {
			return nil, err
		}
		q := r.URL.Query()
		o := capOverviewOf(ix, intParam(r, "warn", 90, 3650), capScope{q.Get("platform"), q.Get("array"), q.Get("vc")})
		o.NotRead = unreadCount(r.Context(), t, q.Get("platform"), q.Get("array"))
		return o, nil
	}))
}

// capSiteMap: the site of each array, PowerFlex system, ONTAP cluster and vCenter (docs/sites.md).
type capSiteMap struct{ pmax, pflex, ontap, vc map[string]string }

func capSites(ctx context.Context, t *topology.Snapshot) capSiteMap {
	return capSiteMap{t.SiteMap(ctx, topology.SiteArray), t.SiteMap(ctx, topology.SitePFlex), t.SiteMap(ctx, topology.SiteONTAP), t.SiteMap(ctx, topology.SiteVCenter)}
}

// of: a row's site, by its array (platform) or, for datastores, its vCenter.
func (m capSiteMap) of(platform, array, vc string) string {
	if vc != "" {
		return m.vc[vc]
	}
	switch platform {
	case "powermax":
		return m.pmax[array]
	case "powerflex":
		return m.pflex[array]
	case "ontap":
		return m.ontap[array]
	}
	return ""
}

// capIndexAt: the index for the request's window, narrowed to its site= when one is picked.
// Owners span sites (their totals are estate-wide), so a site view leaves them out.
func (s *Server) capIndexAt(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (*capIndex, error) {
	ix, err := s.capIndex(t, capWindow(r))
	if err != nil {
		return nil, err
	}
	site, err := siteParam(w, r, t)
	if err != nil || site == "" {
		return ix, err
	}
	sm := capSites(r.Context(), t)
	out := &capIndex{errors: ix.errors, rows: make([]CapRow, 0, len(ix.rows)/2)}
	for _, x := range ix.rows {
		if x.Kind != "owner" && sm.of(x.Platform, x.Array, x.VC) == site {
			out.rows = append(out.rows, x)
		}
	}
	return out, nil
}

func capWindow(r *http.Request) string {
	switch w := r.URL.Query().Get("window"); w {
	case "30d", "180d":
		return w
	}
	return "90d"
}

// capIndex builds (and keeps a minute) every searchable row.
func (s *Server) capIndex(t *topology.Snapshot, win string) (*capIndex, error) {
	sha, _ := s.Snaps.Info()
	return s.capFindCache.get(win+"/"+sha, held(s.Snaps, t, func() (*capIndex, error) {
		ix := &capIndex{}
		// Pools (metrics). Without a metrics store, or when every platform fails, the rest still answers.
		var pools []Pool
		if s.Metrics != nil {
			days := map[string]int{"30d": 30, "90d": 90, "180d": 180}[win]
			cr, err := s.capCache.get(win, func() (*capacityResp, error) {
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				resp := s.loadCapacity(ctx, win, days, time.Now())
				if len(resp.Errors) == len(capacitySources) {
					return nil, errors.New(strings.Join(resp.Errors, "; "))
				}
				return resp, nil
			})
			if err != nil {
				ix.errors = append(ix.errors, "pools: "+err.Error())
			} else {
				pools = cr.Pools
				ix.errors = append(ix.errors, cr.Errors...)
			}
		}
		ix.rows = append(ix.rows, poolRows(pools)...)
		if b, err := s.breakdown(t); err != nil {
			ix.errors = append(ix.errors, "storage groups: "+err.Error())
		} else {
			ix.rows = append(ix.rows, groupRows(b)...)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		ds, err := t.CapDatastores(ctx)
		if err != nil {
			ix.errors = append(ix.errors, "datastores: "+err.Error())
		} else {
			var naUsed map[string]float64
			if s.Metrics != nil && hasNetApp(ds) {
				c, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				naUsed, err = s.instant(c, "max by (cluster, svm, volume, lun) (last_over_time(lun_size_used[2h]))", func(l map[string]string) string {
					return l["cluster"] + "\x00" + l["svm"] + "\x00" + l["volume"] + "\x00" + l["lun"]
				})
				cancel()
				if err != nil {
					slog.Warn("capacity search: NetApp LUN used space", "err", err)
				}
			}
			capOvercommit.Store(t.VSphereLimitsOf(ctx).OvercommitPct / 100)
			ix.rows = append(ix.rows, datastoreRows(ds, naUsed)...)
		}
		ix.rows = append(ix.rows, naVolCapRows(s.naVolFillFor(t))...) // NetApp LUN volumes that fill (netapp_volfill.go)
		ix.rows = append(ix.rows, s.vastQuotaCapRows()...)            // VAST quotas near their hard limit (capacity_netapp.go)
		return ix, nil
	}))
}

func hasNetApp(ds []topology.CapDatastore) bool {
	for _, d := range ds {
		if d.Platform == "netapp" {
			return true
		}
	}
	return false
}

// poolRows: one row per pool, and one per array summing its pools.
func poolRows(pools []Pool) []CapRow {
	type ak struct{ platform, array string }
	arr := map[ak]*CapRow{}
	var order []ak
	var out []CapRow
	for _, p := range pools {
		r := CapRow{Kind: "pool", Platform: p.Platform, Name: p.Name, Array: p.Array, Size: int64(p.Total), Used: fp(p.Used)}
		if p.Total > 0 {
			r.Free, r.Pct = fp(math.Max(p.Total-p.Used, 0)), fp(p.Used/p.Total)
		}
		if p.GrowthPerDay != 0 {
			r.Growth = fp(p.GrowthPerDay * 30)
		}
		r.DaysLeft = p.DaysLeft
		switch {
		case p.Stale:
			r.Trend = "stale"
		case p.New:
			r.Trend = "new"
		}
		out = append(out, r)
		k := ak{p.Platform, p.Array}
		a := arr[k]
		if a == nil {
			a = &CapRow{Kind: "array", Platform: p.Platform, Name: p.Array, Array: p.Array, Used: fp(0), Growth: fp(0)}
			arr[k] = a
			order = append(order, k)
		}
		a.Size += int64(p.Total)
		*a.Used += p.Used
		*a.Growth += p.GrowthPerDay * 30
		a.Count++
		if r.Trend != "" && a.Trend == "" {
			a.Trend = r.Trend
		}
	}
	for _, k := range order {
		a := arr[k]
		if a.Size > 0 {
			free := math.Max(float64(a.Size)-*a.Used, 0)
			a.Free, a.Pct = &free, fp(*a.Used/float64(a.Size))
			if *a.Growth > 0 {
				a.DaysLeft = fp(free / (*a.Growth / 30))
			}
			if a.DaysLeft != nil && *a.DaysLeft > maxForecastDays { // nearly flat: not growing (dell_cap.go)
				a.DaysLeft = nil
			}
		}
		// The array runs out when its first pool does, whatever the sum says.
		for _, p := range out {
			if p.Platform == a.Platform && p.Array == a.Array && p.DaysLeft != nil && (a.DaysLeft == nil || *p.DaysLeft < *a.DaysLeft) {
				a.DaysLeft = fp(*p.DaysLeft)
				if a.Count > 1 {
					a.FirstPool = p.Name
				}
			}
		}
		if *a.Growth == 0 {
			a.Growth = nil
		}
		out = append(out, *a)
	}
	return out
}

func groupRows(b *breakdown) []CapRow {
	out := make([]CapRow, 0, len(b.groups)+len(b.owners))
	for _, g := range b.groups {
		out = append(out, CapRow{Kind: "group", Platform: g.Platform, Name: g.Group, Array: g.Array, Parent: g.Owner,
			Size: g.Bytes, Used: g.Used, Pct: pct(g.Used, g.Bytes), Growth: g.Growth, Count: g.Devices})
	}
	for _, o := range b.owners {
		out = append(out, CapRow{Kind: "owner", Name: o.Owner, Size: o.Bytes, Used: o.Used, Pct: pct(o.Used, o.UsedOf), Growth: o.Growth, Count: o.Groups})
	}
	return out
}

// datastoreRows: one row per datastore, and one per datastore cluster (per vCenter).
// Used is what the array holds for the datastore's device: vSphere free space
// is not in the export.
func datastoreRows(ds []topology.CapDatastore, naUsed map[string]float64) []CapRow {
	type ck struct{ vc, name string }
	cl := map[ck]*CapRow{}
	var order []ck
	out := make([]CapRow, 0, len(ds))
	for _, d := range ds {
		plat := d.Platform
		if plat == "netapp" {
			plat = "ontap"
		}
		r := CapRow{Kind: "datastore", Platform: plat, Name: d.Name, Array: d.Array, VC: d.VC, Parent: d.Cluster, Size: d.Size, VMs: d.VMs, NAA: d.NAA, UsedBy: "array"}
		if d.Alloc != nil {
			r.Used = fp(float64(*d.Alloc))
		} else if v, ok := naUsed[d.Array+"\x00"+d.SVM+"\x00"+d.Volume+"\x00"+d.LUN]; ok && d.Platform == "netapp" {
			r.Used = fp(v)
		}
		r.Pct = pct(r.Used, r.Size)
		vsDatastore(&r, d)
		out = append(out, r)
		if d.Cluster == "" {
			continue
		}
		k := ck{d.VC, d.Cluster}
		c := cl[k]
		if c == nil {
			c = &CapRow{Kind: "dscluster", Name: d.Cluster, VC: d.VC, UsedBy: "array"}
			cl[k] = c
			order = append(order, k)
		}
		c.Size += d.Size
		vsClusterAdd(c, &r)
		c.Count++
		c.VMs += d.VMs
		if r.Used != nil {
			if c.Used == nil {
				c.Used = fp(0)
			}
			*c.Used += *r.Used
		}
		switch {
		case c.Platform == "" && c.Array == "" && c.Count == 1:
			c.Platform, c.Array = plat, d.Array
		case c.Array != d.Array:
			c.Array = "" // spans arrays
		}
	}
	for _, k := range order {
		c := cl[k]
		vsClusterEnd(c)
		c.Pct = pct(c.Used, c.Size)
		out = append(out, *c)
	}
	return out
}

// capStatus: soon = full within warn days; full = 90% or more used; growing; shrinking.
func capStatus(r *CapRow, status string, warn int) bool {
	switch status {
	case "soon":
		return r.DaysLeft != nil && *r.DaysLeft < float64(warn)
	case "full":
		return r.Pct != nil && *r.Pct >= 0.9
	case "growing":
		return r.Growth != nil && *r.Growth >= 1<<30
	case "shrinking":
		return r.Growth != nil && *r.Growth <= -(1<<30)
	case "overcommit": // datastores thin overcommitted past the configured line
		return r.Overcommit != nil && *r.Overcommit > capOvercommit.Load().(float64)
	}
	return true
}

// capMatch: every word of q is in the name, array, vCenter, parent or (for groups) owner.
func capMatch(r *CapRow, words []string) bool {
	if len(words) == 0 {
		return true
	}
	hay := strings.ToLower(r.Name + " " + r.Array + " " + r.VC + " " + r.Parent + " " + r.NAA)
	for _, w := range words {
		if !strings.Contains(hay, w) {
			return false
		}
	}
	return true
}

func findCap(ix *capIndex, qv map[string][]string, p topology.Page) capFindResp {
	get := func(k string) string {
		if v := qv[k]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	words := strings.Fields(strings.ToLower(get("q")))
	kinds := map[string]bool{}
	for _, k := range strings.Split(get("kind"), ",") {
		if k != "" {
			kinds[k] = true
		}
	}
	platform, array, vc, parent, status := get("platform"), get("array"), get("vc"), get("parent"), get("status")
	warn, _ := strconv.Atoi(get("warn"))
	if warn <= 0 {
		warn = 90
	}
	resp := capFindResp{Kinds: map[string]int{}, Errors: ix.errors}
	// Pointers into the index: sorting 13k rows by value (CapRow is ~200
	// bytes, a stable sort moves each many times) took 80 ms per request.
	rows := make([]*CapRow, 0, 256)
	for i := range ix.rows {
		r := &ix.rows[i]
		if (platform != "" && r.Platform != platform) || (array != "" && r.Array != array) || (vc != "" && r.VC != vc) ||
			(parent != "" && r.Parent != parent) || !capStatus(r, status, warn) || !capMatch(r, words) {
			continue
		}
		resp.Kinds[r.Kind]++
		if len(kinds) > 0 && !kinds[r.Kind] {
			continue
		}
		rows = append(rows, r)
	}
	if len(kinds) == 0 {
		rows = dropSolePools(rows)
	}
	if p.Sort == "" && len(words) > 0 {
		// A search without a chosen order: best name matches first, then bigger objects first (array, pool, ...).
		q := strings.ToLower(get("q"))
		sortCapPtr(rows, "days")
		rank := make(map[*CapRow]int, len(rows))
		for _, r := range rows {
			rank[r] = matchRank(r.Name, q)
		}
		slices.SortStableFunc(rows, func(a, b *CapRow) int {
			return cmp.Or(cmp.Compare(rank[a], rank[b]), cmp.Compare(capKindOrder[a.Kind], capKindOrder[b.Kind]))
		})
	} else {
		sortCapPtr(rows, p.Sort)
	}
	resp.Total = len(rows)
	resp.Rows = []CapRow{}
	for _, r := range cut(rows, p) {
		resp.Rows = append(resp.Rows, *r)
	}
	return resp
}

// dropSolePools: with no kind picked, an array with one pool (a PowerMax
// with only SRP_1) would list twice with the same numbers, as the array and
// as its pool. The pool row goes when its array row is in the list too.
func dropSolePools(rows []*CapRow) []*CapRow {
	type ak struct{ platform, array string }
	sole := map[ak]bool{}
	for _, r := range rows {
		if r.Kind == "array" && r.Count == 1 {
			sole[ak{r.Platform, r.Array}] = true
		}
	}
	if len(sole) == 0 {
		return rows
	}
	return slices.DeleteFunc(rows, func(r *CapRow) bool { return r.Kind == "pool" && sole[ak{r.Platform, r.Array}] })
}

var capKindOrder = map[string]int{"array": 0, "pool": 1, "dscluster": 2, "owner": 3, "group": 4, "datastore": 5}

// sortCap: days (soonest full first, the default), pct, used, free, size, growth, count, vms, holds, name, kind, array.
// "-" before a key reverses it; empty values always go last.
func sortCap(rows []CapRow, sort string) {
	ptrs := make([]*CapRow, len(rows))
	for i := range rows {
		ptrs[i] = &rows[i]
	}
	sortCapPtr(ptrs, sort)
	sorted := make([]CapRow, len(rows))
	for i, r := range ptrs {
		sorted[i] = *r
	}
	copy(rows, sorted)
}

func sortCapPtr(rows []*CapRow, sort string) {
	if sort == "" {
		sort = "days"
	}
	desc := strings.HasPrefix(sort, "-")
	key := strings.TrimLeft(sort, "+-")
	icmp := func(a, b int64) int {
		if desc {
			return cmp.Compare(b, a)
		}
		return cmp.Compare(a, b)
	}
	scmp := func(a, b string) int {
		c := cmp.Compare(strings.ToLower(a), strings.ToLower(b))
		if desc {
			return -c
		}
		return c
	}
	slices.SortStableFunc(rows, func(a, b *CapRow) int {
		var c int
		switch key {
		case "pct":
			c = fcmp(a.Pct, b.Pct, desc)
		case "used":
			c = fcmp(a.Used, b.Used, desc)
		case "free":
			c = fcmp(a.Free, b.Free, desc)
		case "overcommit":
			c = fcmp(a.Overcommit, b.Overcommit, desc)
		case "growth":
			c = fcmp(a.Growth, b.Growth, desc)
		case "size":
			c = icmp(a.Size, b.Size)
		case "count":
			c = icmp(int64(a.Count), int64(b.Count))
		case "vms":
			c = icmp(int64(a.VMs), int64(b.VMs))
		case "holds": // what the list shows under "Holds": VMs on datastores, LUNs in groups
			c = icmp(holds(a), holds(b))
		case "name":
			c = scmp(a.Name, b.Name)
		case "array":
			c = scmp(a.Array+a.VC, b.Array+b.VC)
		case "kind":
			c = icmp(int64(capKindOrder[a.Kind]), int64(capKindOrder[b.Kind]))
		default: // days, then fullest
			c = fcmp(a.DaysLeft, b.DaysLeft, desc)
			if c == 0 {
				c = fcmp(a.Pct, b.Pct, true)
			}
		}
		return cmp.Or(c, cmp.Compare(capKindOrder[a.Kind], capKindOrder[b.Kind]), cmp.Compare(a.Array, b.Array), cmp.Compare(a.Name, b.Name))
	})
}

// matchRank: 0 the name is the search, 1 starts with it, 2 has it, 3 matched elsewhere (array, vCenter, parent).
func matchRank(name, q string) int {
	n := strings.ToLower(name)
	switch {
	case n == q:
		return 0
	case strings.HasPrefix(n, q):
		return 1
	case strings.Contains(n, q):
		return 2
	}
	return 3
}

func holds(r *CapRow) int64 {
	switch r.Kind {
	case "datastore", "dscluster":
		return int64(r.VMs)
	case "group":
		return int64(r.Count)
	case "volume":
		return int64(r.Count)
	}
	return -1
}

func capOverviewOf(ix *capIndex, warn int, sc capScope) capOverview {
	o := capOverview{Warn: warn, Errors: ix.errors, Soon: []CapRow{}, Growers: []CapRow{}}
	var growers []CapRow
	for _, r := range ix.rows {
		if (sc.Platform != "" && r.Platform != sc.Platform) || (sc.Array != "" && r.Array != sc.Array) || (sc.VC != "" && r.VC != sc.VC) {
			continue // the same filters as the list below (findCap)
		}
		switch r.Kind {
		case "pool":
			o.Pools++
			o.Total += float64(r.Size)
			if r.Used != nil {
				o.Used += *r.Used
			}
			if r.Free != nil {
				o.Free += *r.Free
			}
			if r.DaysLeft != nil && *r.DaysLeft < float64(warn) {
				o.Soon = append(o.Soon, r)
				o.SoonN++
			}
			if r.Trend != "" {
				o.NoTrend++
			}
			if r.Pct != nil && *r.Pct >= 0.9 {
				o.Full++
			}
			if r.Growth != nil && *r.Growth <= -(1<<30) {
				o.Shrinkers++
			}
			if r.Growth != nil && *r.Growth >= 1<<30 {
				growers = append(growers, r)
			}
		case "array":
			o.Arrays++
		case "group":
			if r.Growth != nil && *r.Growth >= 1<<30 {
				growers = append(growers, r)
			}
		case "datastore":
			o.Datastores++
			o.DatastoreBytes += r.Size
		}
	}
	sortCap(o.Soon, "days")
	sortCap(growers, "-growth")
	if len(o.Soon) > 8 {
		o.Soon = o.Soon[:8]
	}
	if len(growers) > 8 {
		growers = growers[:8]
	}
	o.Growers = append(o.Growers, growers...)
	return o
}
