package api

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

// Capacity by storage group and owner: /api/capacity/summary,
// /api/capacity/owners and /api/capacity/groups (paged, sorted, filtered on
// the server). Provisioned space comes from the topology (device sizes);
// used space and its 30-day growth from the Unisphere StorageGroup metric
// AllocatedCapacity (GB). Without metrics the provisioned breakdown still answers.

const allocMetric = "sanset_powermax_storage_group_allocated_capacity"

// GroupCap is one storage group (PowerMax) or pool (PowerFlex) row.
type GroupCap struct {
	Platform, Array, Group string
	Devices                int
	Bytes                  int64    // provisioned: the sum of its device sizes
	Used                   *float64 // allocated bytes, PowerMax only
	Growth                 *float64 // allocated bytes over the last 30 days
	Owner                  string
	OwnerBy                string // name (a rule matched) | use (who uses it) | none
	Owners                 int    // distinct owners of its devices (more than 1: shared)
	// Shared names a shared group's owners as one: "ocp-prod-02 (358
	// namespaces)" when they are namespaces of one OpenShift cluster, not
	// one namespace picked from them (WP8 F119).
	Shared string `json:",omitempty"`
}

// OwnerCap is one owner with everything it holds; a device in several
// (cascaded) groups is counted once.
type OwnerCap struct {
	Owner, By       string
	Bytes           int64
	Used, Growth    *float64
	UsedOf          int64 // the provisioned bytes Used covers (PowerFlex volumes have no used number)
	Groups, Devices int
}

type capSummary struct {
	Bytes          int64
	Used, Growth   *float64
	UsedOf         int64
	Owners, Groups int
	Top            []OwnerCap // biggest owners
	Growers        []GroupCap // fastest growing groups over 30 days
	NotInUse       OwnerCap
	Rules          int    // owner rules configured
	MetricsErr     string `json:",omitempty"` // used space unavailable
}

type breakdown struct {
	alloc   map[string][2]*float64 // used and 30-day-old used per array/group, for the app showback
	groups  []GroupCap
	owners  []OwnerCap
	summary capSummary
	// volOwner: each PowerFlex volume's owner and how it was named, by
	// system and volume name (for off normal by owner, anomaly_owner.go).
	volOwner map[string][2]string
}

type ownerRule struct {
	re       *regexp.Regexp
	on, tmpl string
}

func compileOwners(rules []config.OwnerRule) []ownerRule {
	var out []ownerRule
	for _, r := range rules {
		re, err := regexp.Compile(r.Match)
		if err != nil {
			continue // config validation already refused it
		}
		on := cmp.Or(r.On, "group")
		tmpl := r.Owner
		if tmpl == "" {
			tmpl = "$0"
			if re.NumSubexp() > 0 {
				tmpl = "$1"
			}
		}
		out = append(out, ownerRule{re, on, tmpl})
	}
	return out
}

const notInUse = "Not in use"

// defaultOwners is an example rule (tests, docs), not applied by itself: with
// api.owners empty the owner is who uses the group. It takes the group name without
// its SG_ / _SG marks and _RDM (SG_ORA_PROD_RDM -> ORA_PROD). Numbers stay:
// they often name a cluster (SG_CL-001).
var defaultOwners = []config.OwnerRule{{Match: `^(?i:sg[_-])?(.+?)(?i:[_-](?:rdm|sg))*$`, Owner: "$1"}}

// ownerOf names the owner of one holding: the first rule that matches, else who uses it.
func ownerOf(rules []ownerRule, h *topology.Holding) (owner, by string) {
	for _, r := range rules {
		var subjects []string
		switch r.on {
		case "group":
			if h.Platform == "powermax" {
				subjects = h.Groups
			}
		case "cluster":
			subjects = []string{h.Cluster, h.OCP}
		case "namespace":
			subjects = []string{h.Namespace}
		}
		for _, s := range subjects {
			if s == "" {
				continue
			}
			if m := r.re.FindStringSubmatchIndex(s); m != nil {
				if o := strings.TrimSpace(string(r.re.ExpandString(nil, r.tmpl, s, m))); o != "" {
					return o, "name"
				}
			}
		}
	}
	switch {
	case h.OCP != "" && h.Namespace != "":
		return h.OCP + " / " + h.Namespace, "use"
	case h.OCP != "":
		return h.OCP, "use"
	case h.Cluster != "":
		return h.Cluster, "use"
	case h.OtherHost:
		return "Other hosts", "use"
	}
	return notInUse, "none"
}

func (s *Server) capRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/capacity/summary", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		b, err := s.breakdown(t)
		if err != nil {
			return nil, err
		}
		return b.summary, nil
	}))
	mux.HandleFunc("GET /api/capacity/owners", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		b, err := s.breakdown(t)
		if err != nil {
			return nil, err
		}
		q := strings.ToLower(r.URL.Query().Get("q"))
		rows := make([]OwnerCap, 0, len(b.owners))
		for _, o := range b.owners {
			if q == "" || strings.Contains(strings.ToLower(o.Owner), q) {
				rows = append(rows, o)
			}
		}
		p := page(r)
		sortOwners(rows, p.Sort)
		return list(cut(rows, p), len(rows)), nil
	}))
	mux.HandleFunc("GET /api/capacity/groups", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		b, err := s.breakdown(t)
		if err != nil {
			return nil, err
		}
		qv := r.URL.Query()
		q, array, owner, platform := strings.ToLower(qv.Get("q")), qv.Get("array"), qv.Get("owner"), qv.Get("platform")
		rows := make([]GroupCap, 0, len(b.groups))
		for _, g := range b.groups {
			// Storage groups only: PowerFlex pools are pools (the Pools tab),
			// unless asked for by platform (WP8 F119).
			if platform == "" && g.Platform == "powerflex" {
				continue
			}
			if (q == "" || strings.Contains(strings.ToLower(g.Group), q)) && (array == "" || g.Array == array) &&
				(owner == "" || g.Owner == owner) && (platform == "" || g.Platform == platform) {
				g.Shared = sharedOwner(g)
				rows = append(rows, g)
			}
		}
		p := page(r)
		sortGroups(rows, p.Sort)
		return list(cut(rows, p), len(rows)), nil
	}))
}

func cut[T any](rows []T, p topology.Page) []T {
	if p.Limit <= 0 || p.Limit > 500 {
		p.Limit = 50
	}
	if p.Offset >= len(rows) {
		return nil
	}
	return rows[p.Offset:min(len(rows), p.Offset+p.Limit)]
}

// fptr orders nil last whatever the direction.
func fcmp(a, b *float64, desc bool) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return 1
	case b == nil:
		return -1
	}
	if desc {
		return cmp.Compare(*b, *a)
	}
	return cmp.Compare(*a, *b)
}

func pct(used *float64, of int64) *float64 {
	if used == nil || of <= 0 {
		return nil
	}
	v := *used / float64(of)
	return &v
}

func sortOwners(rows []OwnerCap, sort string) {
	desc := !strings.HasPrefix(sort, "+") && (sort == "" || strings.HasPrefix(sort, "-"))
	key := strings.TrimLeft(sort, "+-")
	slices.SortStableFunc(rows, func(a, b OwnerCap) int {
		var c int
		switch key {
		case "owner":
			c = cmp.Compare(strings.ToLower(a.Owner), strings.ToLower(b.Owner))
			if desc {
				c = -c
			}
		case "used":
			c = fcmp(a.Used, b.Used, desc)
		case "pct":
			c = fcmp(pct(a.Used, a.UsedOf), pct(b.Used, b.UsedOf), desc)
		case "growth":
			c = fcmp(a.Growth, b.Growth, desc)
		case "groups":
			c = cmp.Compare(a.Groups, b.Groups)
			if desc {
				c = -c
			}
		default: // size
			c = cmp.Compare(a.Bytes, b.Bytes)
			if desc {
				c = -c
			}
		}
		return cmp.Or(c, cmp.Compare(a.Owner, b.Owner))
	})
}

func sortGroups(rows []GroupCap, sort string) {
	desc := sort == "" || strings.HasPrefix(sort, "-")
	key := strings.TrimLeft(sort, "+-")
	slices.SortStableFunc(rows, func(a, b GroupCap) int {
		var c int
		switch key {
		case "group", "owner", "array":
			x, y := a.Group, b.Group
			if key == "owner" {
				x, y = a.Owner, b.Owner
			} else if key == "array" {
				x, y = a.Array, b.Array
			}
			c = cmp.Compare(strings.ToLower(x), strings.ToLower(y))
			if desc {
				c = -c
			}
		case "used":
			c = fcmp(a.Used, b.Used, desc)
		case "pct":
			c = fcmp(pct(a.Used, a.Bytes), pct(b.Used, b.Bytes), desc)
		case "growth":
			c = fcmp(a.Growth, b.Growth, desc)
		case "devices":
			c = cmp.Compare(a.Devices, b.Devices)
			if desc {
				c = -c
			}
		default: // size
			c = cmp.Compare(a.Bytes, b.Bytes)
			if desc {
				c = -c
			}
		}
		return cmp.Or(c, cmp.Compare(a.Array, b.Array), cmp.Compare(a.Group, b.Group))
	})
}

// breakdown builds (and caches for a minute per snapshot) every group and owner row.
// The load does not use a request's context: other requests (and background
// refreshes) wait on it.
func (s *Server) breakdown(t *topology.Snapshot) (*breakdown, error) {
	sha, _ := s.Snaps.Info()
	return s.breakCache.get(sha, held(s.Snaps, t, func() (*breakdown, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		hs, err := t.Holdings(ctx)
		if err != nil {
			return nil, err
		}
		var alloc map[string][2]*float64
		var merr error
		if s.Metrics == nil {
			merr = errMetricsOff
		} else {
			c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			alloc, merr = s.groupAlloc(c, time.Now())
			cancel()
		}
		// No rules (the site has no naming pattern, Gilad 2026-12-09): the
		// owner is who uses the group, never a guess from its name.
		own := s.owners()
		b := buildBreakdown(hs, compileOwners(own), alloc)
		b.alloc = alloc
		b.summary.Rules = len(own)
		if merr != nil {
			slog.Warn("capacity breakdown: no used space", "err", merr)
			b.summary.MetricsErr = merr.Error()
		}
		return b, nil
	}))
}

type errString string

func (e errString) Error() string { return string(e) }

const errMetricsOff = errString("metrics store not configured")

// groupAlloc reads every storage group's allocated bytes now and 30 days ago
// (one range query, two points). Key: array + "/" + group.
func (s *Server) groupAlloc(ctx context.Context, now time.Time) (map[string][2]*float64, error) {
	const span = 30 * 24 * time.Hour
	end := now.Truncate(time.Minute)
	ser, err := s.Metrics.QueryRange(ctx, "max by (array, id) (last_over_time("+allocMetric+"[2h]))", end.Add(-span), end, span)
	if err != nil {
		return nil, err
	}
	out := map[string][2]*float64{}
	for _, x := range ser {
		var then, nowV *float64
		for _, p := range x.Points {
			v := p[1] * (1 << 30) // GB
			if math.IsNaN(v) {
				continue
			}
			switch int64(p[0]) {
			case end.Unix():
				nowV = &v
			case end.Add(-span).Unix():
				then = &v
			}
		}
		if nowV != nil {
			out[x.Labels["array"]+"/"+x.Labels["id"]] = [2]*float64{nowV, then}
		}
	}
	return out, nil
}

func buildBreakdown(hs []topology.Holding, rules []ownerRule, alloc map[string][2]*float64) *breakdown {
	return buildBreakdownBy(hs, func(h *topology.Holding) (string, string) { return ownerOf(rules, h) }, alloc)
}

// buildBreakdownBy is buildBreakdown with any way of naming a holding's
// owner (an owner rule, or its app).
func buildBreakdownBy(hs []topology.Holding, ownerOf func(*topology.Holding) (string, string), alloc map[string][2]*float64) *breakdown {
	type gkey struct{ platform, array, group string }
	type gacc struct {
		GroupCap
		byOwner map[string]int64
		by      map[string]string
	}
	groups := map[gkey]*gacc{}
	owners := map[string]*OwnerCap{}
	ownerGroups := map[string]map[gkey]bool{}
	owned := make([]string, len(hs))
	volOwner := map[string][2]string{}
	// First pass: provisioned bytes per group, and each holding's owner.
	for i := range hs {
		h := &hs[i]
		o, by := ownerOf(h)
		owned[i] = o
		if h.Platform == "powerflex" && h.Volume != "" {
			volOwner[h.Array+"\x00"+h.Volume] = [2]string{o, by}
		}
		oc := owners[o]
		if oc == nil {
			oc = &OwnerCap{Owner: o, By: by}
			owners[o], ownerGroups[o] = oc, map[gkey]bool{}
		}
		oc.Bytes += h.Bytes
		oc.Devices++
		for _, g := range h.Groups {
			k := gkey{h.Platform, h.Array, g}
			ga := groups[k]
			if ga == nil {
				ga = &gacc{GroupCap: GroupCap{Platform: h.Platform, Array: h.Array, Group: g}, byOwner: map[string]int64{}, by: map[string]string{}}
				groups[k] = ga
			}
			ga.Devices++
			ga.Bytes += h.Bytes
			ga.byOwner[o] += h.Bytes
			ga.by[o] = by
			ownerGroups[o][k] = true
		}
	}
	// Group used and growth from the metric.
	for k, ga := range groups {
		if k.platform != "powermax" {
			continue
		}
		if a, ok := alloc[k.array+"/"+k.group]; ok {
			ga.Used = a[0]
			if a[1] != nil {
				g := *a[0] - *a[1]
				ga.Growth = &g
			}
		}
	}
	// Second pass: each device's share of used and growth, from the smallest
	// group it is in that has a number (the child of a cascaded group).
	sum := capSummary{}
	add := func(p **float64, v float64) {
		if *p == nil {
			*p = new(float64)
		}
		**p += v
	}
	for i := range hs {
		h := &hs[i]
		sum.Bytes += h.Bytes
		var best *gacc
		for _, g := range h.Groups {
			ga := groups[gkey{h.Platform, h.Array, g}]
			if ga.Used != nil && ga.Bytes > 0 && (best == nil || ga.Devices < best.Devices) {
				best = ga
			}
		}
		if best == nil {
			continue
		}
		share := float64(h.Bytes) / float64(best.Bytes)
		oc := owners[owned[i]]
		add(&oc.Used, *best.Used*share)
		add(&sum.Used, *best.Used*share)
		oc.UsedOf += h.Bytes
		sum.UsedOf += h.Bytes
		if best.Growth != nil {
			add(&oc.Growth, *best.Growth*share)
			add(&sum.Growth, *best.Growth*share)
		}
	}
	b := &breakdown{volOwner: volOwner}
	for _, ga := range groups {
		g := ga.GroupCap
		var top int64 = -1
		for o, n := range ga.byOwner {
			if n > top || (n == top && o < g.Owner) {
				g.Owner, g.OwnerBy, top = o, ga.by[o], n
			}
		}
		g.Owners = len(ga.byOwner)
		b.groups = append(b.groups, g)
	}
	for o, oc := range owners {
		oc.Groups = len(ownerGroups[o])
		b.owners = append(b.owners, *oc)
	}
	sortGroups(b.groups, "")
	sortOwners(b.owners, "")
	sum.Owners, sum.Groups = len(b.owners), len(b.groups)
	for _, o := range b.owners {
		if o.Owner == notInUse {
			sum.NotInUse = o
			continue
		}
		if len(sum.Top) < 8 {
			sum.Top = append(sum.Top, o)
		}
	}
	gr := slices.Clone(b.groups)
	sortGroups(gr, "-growth")
	for _, g := range gr {
		if len(sum.Growers) == 5 || g.Growth == nil || *g.Growth <= 0 {
			break
		}
		sum.Growers = append(sum.Growers, g)
	}
	b.summary = sum
	return b
}

// sharedOwner: "ocp-prod-02 (358 namespaces)" for a group shared by the
// namespaces of one cluster (owner "cluster / namespace"); "" otherwise.
func sharedOwner(g GroupCap) string {
	if g.Owners <= 1 {
		return ""
	}
	if cl, _, ok := strings.Cut(g.Owner, " / "); ok && cl != "" {
		return fmt.Sprintf("%s (%d namespaces)", cl, g.Owners)
	}
	return ""
}
