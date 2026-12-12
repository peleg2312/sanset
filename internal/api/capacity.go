package api

import (
	"context"
	"errors"
	"fmt"
	"github.com/peleg2312/sanset/internal/topology"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"
)

// poolSource says where one platform's pool capacity lives in VictoriaMetrics.
type poolSource struct {
	Platform, Used, Total, Subscribed string
	By                                [2]string // array label, pool label
	From                              string    // who writes the metrics, for "no data from ..."
}

// capacitySources: PowerMax SRPs from the Unisphere collector, PowerFlex
// storage pools from the PowerFlex collector, ONTAP aggregates from Harvest.
var capacitySources = []poolSource{
	{"powermax", "sanset_powermax_srp_used_bytes", "sanset_powermax_srp_capacity_bytes", "sanset_powermax_srp_subscribed_bytes", [2]string{"array", "srp"}, "the Unisphere collector"},
	{"powerflex", "sanset_powerflex_pool_used_bytes", "sanset_powerflex_pool_capacity_bytes", "", [2]string{"system", "pool"}, "the PowerFlex collector"},
	{"ontap", "aggr_space_used", "aggr_space_total", "", [2]string{"cluster", "aggr"}, "Harvest"},
	// VAST: the cluster's physical space after data reduction, one "pool" per cluster.
	{"vast", "sanset_vast_cluster_physical_used_bytes", "sanset_vast_cluster_physical_bytes", "", [2]string{"cluster", "pool"}, "the VAST collector"},
}

// Pool is one row of the Capacity page.
type Pool struct {
	Platform, Array, Name string
	Used, Total           float64
	Subscribed            float64 // 0 = unknown
	GrowthPerDay          float64 // bytes/day, least squares over the window
	DaysLeft              *float64
	DaysLow, DaysHigh     *float64     // 95% band of the slope
	History               [][2]float64 // [unix day start, that day's highest used bytes], one point per day
	// New: fewer than minTrendDays days of history, so no trend yet (not "not
	// growing"): a fresh install or a new pool.
	New bool `json:",omitempty"`
	// Stale: no number since before yesterday (source down, array gone):
	// Used and Total are the last known, from the History's last day.
	Stale bool `json:",omitempty"`
	// AgeHours: the last number is this many hours old (3 or more; 0 = fresh or
	// not known). The pool shows "last known, N h old" and raises no new alert.
	AgeHours int `json:",omitempty"`
	// DefChange: a used-space step from a new definition at an upgrade
	// (docs/definition-changes.md): the trend is fitted from it on.
	DefChange *DefChangeMark `json:",omitempty"`
	// Thin: ONTAP and VAST subscribed, overcommit, data reduction and thick volumes (capacity_netapp.go); nil = not read.
	Thin *PoolThin `json:",omitempty"`
}

// poolOldHours: a pool whose newest number is this old (the collectors
// re-emit every 5 minutes) is a last known value, not a reading.
const poolOldHours = 3

// oldNote is the one-line caveat for a pool read from old numbers, "" when fresh.
func (p Pool) oldNote() string {
	switch {
	case p.AgeHours > 0:
		return fmt.Sprintf("last known, %d h old", p.AgeHours)
	case p.Stale:
		return "last known, over a day old"
	}
	return ""
}

// minTrendDays: daily points needed before a pool gets a growth rate and a date.
const minTrendDays = 7

// capacityCaveats: what a "no pool fills soon" line leaves out, for the
// report and the morning brief: pools too new for a trend, pools with old
// numbers, and systems with no pool numbers at all. Without them the first
// week on site reads "No pool fills within 90 days" with no trend behind it.
func capacityCaveats(c *capacityResp) []string {
	var out []string
	var fresh, stale, old int
	for _, p := range c.Pools {
		switch {
		case p.Stale:
			stale++
		case p.AgeHours > 0:
			old++
		case p.New:
			fresh++
		}
	}
	plural := func(n int) string {
		if n == 1 {
			return "1 pool has"
		}
		return fmt.Sprintf("%d pools have", n)
	}
	if fresh > 0 {
		out = append(out, fmt.Sprintf("%s under %d days of history: no forecast for them yet.", plural(fresh), minTrendDays))
	}
	if stale > 0 {
		out = append(out, fmt.Sprintf("%s no numbers since before yesterday: no forecast.", plural(stale)))
	}
	if old > 0 {
		out = append(out, fmt.Sprintf("%s numbers hours old (last known): full and runway are not confirmed.", plural(old)))
	}
	return append(out, c.NoData...)
}

type capacityResp struct {
	Window string
	Pools  []Pool
	Errors []string // platforms whose query failed; the rest still answer
	// NoData: platforms the topology knows (arrays, systems or clusters) whose
	// pool metrics are absent, so the page says so instead of hiding them.
	NoData []string `json:",omitempty"`
}

// capacity answers /api/capacity?window=90d. Identical requests are
// coalesced and the answer kept 60 s: the numbers move hourly at most.
func (s *Server) capacity(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	days := map[string]int{"30d": 30, "90d": 90, "180d": 180}
	win := r.URL.Query().Get("window")
	if days[win] == 0 {
		win = "90d"
	}
	v, err := s.capCache.get(win, func() (*capacityResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		resp := s.loadCapacity(ctx, win, days[win], time.Now())
		if len(resp.Errors) == len(capacitySources) {
			return nil, errors.New(strings.Join(resp.Errors, "; "))
		}
		return resp, nil
	})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	if r.URL.Query().Get("site") != "" && s.Snaps != nil {
		// The site picker: only that site's pools (a copy: the cached answer is shared).
		ref, aerr := s.Snaps.Acquire()
		if aerr == nil {
			defer ref.Release()
			site, serr := siteParam(w, r, ref.Snap)
			if serr != nil {
				writeErr(w, http.StatusBadRequest, serr)
				return
			}
			sm := capSites(r.Context(), ref.Snap)
			c := *v
			c.Pools = onSite(v.Pools, site, func(p Pool) string { return sm.of(p.Platform, p.Array, "") })
			v = &c
		}
	}
	writeJSON(w, v)
}

func (s *Server) loadCapacity(ctx context.Context, win string, days int, now time.Time) *capacityResp {
	resp := &capacityResp{Window: win, Pools: []Pool{}}
	end := now.Truncate(24 * time.Hour).Add(24 * time.Hour)
	start := end.Add(-time.Duration(days) * 24 * time.Hour)
	known := s.knownSystems()
	for _, src := range capacitySources {
		pools, err := s.platformPools(ctx, src, start, end)
		if err != nil {
			resp.Errors = append(resp.Errors, fmt.Sprintf("%s: %v", src.Platform, err))
			continue
		}
		resp.Pools = append(resp.Pools, pools...)
		if msg := missingPools(src, pools, known[src.Platform]); msg != "" {
			resp.NoData = append(resp.NoData, msg)
		}
	}
	s.naPoolExtras(ctx, resp) // ONTAP and VAST subscribed space (capacity_netapp.go)
	if msg := s.unreadNote(ctx); msg != "" {
		resp.NoData = append(resp.NoData, msg)
	}
	sort.SliceStable(resp.Pools, func(i, j int) bool {
		a, b := resp.Pools[i].DaysLeft, resp.Pools[j].DaysLeft
		switch {
		case a != nil && b != nil:
			return *a < *b
		case a != nil || b != nil:
			return a != nil
		}
		return resp.Pools[i].Used/max(resp.Pools[i].Total, 1) > resp.Pools[j].Used/max(resp.Pools[j].Total, 1)
	})
	return resp
}

var platformLabel = map[string]string{"powermax": "PowerMax", "powerflex": "PowerFlex", "ontap": "NetApp"}

// systemWord names a platform's systems in the "no data" line.
var systemWord = map[string][2]string{"powermax": {"array", "arrays"}, "powerflex": {"system", "systems"}, "ontap": {"cluster", "clusters"}}

// knownSystems: per platform, the arrays, PowerFlex systems and ONTAP clusters
// the served topology has; a platform it lacks is not in the map. With no
// snapshot loaded yet (or one that cannot be read) every platform is in it,
// with an empty list. Without snapshots at all (the collector's runway job)
// the map is empty.
func (s *Server) knownSystems() map[string]map[string]string {
	out := map[string]map[string]string{}
	if s.Snaps == nil {
		return out
	}
	all := map[string]map[string]string{"powermax": {}, "powerflex": {}, "ontap": {}}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return all
	}
	defer ref.Release()
	so, err := ref.Snap.SourceObjects(context.Background())
	if err != nil {
		return all
	}
	for k, m := range map[string]map[string]string{"powermax": so.Arrays, "powerflex": so.PowerFlex, "ontap": so.ONTAP} {
		if len(m) > 0 {
			out[k] = m
		}
	}
	return out
}

// missingPools says which known systems of a platform have no pool numbers at
// all, so the page does not quietly show 19 of 24 arrays (one Unisphere down,
// or its SRP read refused) and the totals look complete. "" when none is
// missing. known nil: the platform is not on site; empty: not known which systems.
func missingPools(src poolSource, pools []Pool, known map[string]string) string {
	label := platformLabel[src.Platform]
	if known == nil {
		return ""
	}
	if len(pools) == 0 {
		return fmt.Sprintf("%s: no data from %s (%s). Totals and forecasts leave %s out.", label, src.From, src.Used, label)
	}
	have := map[string]bool{}
	for _, p := range pools {
		have[p.Array] = true
	}
	var miss []string
	for k := range known {
		if !have[k] {
			miss = append(miss, k)
		}
	}
	if len(miss) == 0 {
		return ""
	}
	sort.Strings(miss)
	w := systemWord[src.Platform]
	names := strings.Join(miss[:min(len(miss), 6)], ", ")
	if len(miss) > 6 {
		names += fmt.Sprintf(" and %d more", len(miss)-6)
	}
	return fmt.Sprintf("%s: no pool numbers from %s for %d of %d %s (%s). Totals leave them out.", label, src.From, len(miss), len(known), w[1], names)
}

// platformPools reads one platform: daily max of used, total and subscribed.
func (s *Server) platformPools(ctx context.Context, src poolSource, start, end time.Time) ([]Pool, error) {
	by := src.By[0] + ", " + src.By[1]
	q := func(m string) string { return fmt.Sprintf("max by (%s) (max_over_time(%s[1d]))", by, m) }
	day := 24 * time.Hour
	key := func(l map[string]string) string { return l[src.By[0]] + "\x00" + l[src.By[1]] }
	used, err := s.Metrics.QueryRange(ctx, q(src.Used), start, end, day)
	if err != nil {
		return nil, err
	}
	last := func(m string) (map[string]float64, error) {
		out := map[string]float64{}
		if m == "" {
			return out, nil
		}
		// Over the whole window, so a pool whose source stopped keeps its last
		// known size instead of "used 40 TB of nothing".
		ser, err := s.Metrics.QueryRange(ctx, q(m), start, end, day)
		if err != nil {
			return nil, err
		}
		for _, x := range ser {
			if n := len(x.Points); n > 0 {
				out[key(x.Labels)] = x.Points[n-1][1]
			}
		}
		return out, nil
	}
	total, err := last(src.Total)
	if err != nil {
		return nil, err
	}
	sub, err := last(src.Subscribed)
	if err != nil {
		return nil, err
	}
	// Newest sample per pool (VictoriaMetrics tlast_over_time): the daily points
	// cannot say a source stopped 6 hours ago. Absent (older store, no answer): fresh.
	age := map[string]float64{}
	if t, err := s.Metrics.QueryRange(ctx, fmt.Sprintf("max by (%s) (tlast_over_time(%s[2d]))", by, src.Used), end, end, time.Minute); err == nil {
		for _, x := range t {
			if n := len(x.Points); n > 0 && x.Points[n-1][1] > 0 {
				age[key(x.Labels)] = x.Points[n-1][1]
			}
		}
	}
	defs := DefChanges(ctx, s.Metrics, end) // definition changes at upgrades (defchange.go)
	var out []Pool
	for _, x := range used {
		n := len(x.Points)
		if n == 0 {
			continue
		}
		// A point at midnight is the high of the day before it (max_over_time
		// looks back 1d): stamp it with that day, or today's high is dated
		// tomorrow and the chart and its "full on" date run a day late.
		hist := make([][2]float64, n)
		for i, pt := range x.Points {
			hist[i] = [2]float64{pt[0] - day.Seconds(), pt[1]}
		}
		p := Pool{Platform: src.Platform, Array: x.Labels[src.By[0]], Name: x.Labels[src.By[1]],
			Used: x.Points[n-1][1], Total: total[key(x.Labels)], Subscribed: sub[key(x.Labels)], History: hist}
		// No point for today or yesterday: the numbers are old, and a trend
		// from them would date "full" from a day long past.
		if x.Points[n-1][0] < float64(end.Add(-day).Unix()) {
			p.Stale = true
		} else {
			defForecast(defs, &p)
			if t := age[key(x.Labels)]; t > 0 {
				if h := int(time.Since(time.Unix(int64(t), 0)).Hours()); h >= poolOldHours {
					p.AgeHours = h
				}
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// forecast fits a straight line to the daily used points and says when the
// pool is full. With fewer than minTrendDays of history (New), or no growth,
// there is no date. The band uses the slope's 95% interval.
func forecast(p *Pool) {
	n := float64(len(p.History))
	if n < minTrendDays {
		p.New = true
		return
	}
	if p.Total <= 0 {
		return
	}
	var sx, sy, sxx, sxy float64
	for _, pt := range p.History {
		x := pt[0] / 86400
		sx, sy, sxx, sxy = sx+x, sy+pt[1], sxx+x*x, sxy+x*pt[1]
	}
	den := n*sxx - sx*sx
	if den == 0 {
		return
	}
	slope := (n*sxy - sx*sy) / den // bytes per day
	icept := (sy - slope*sx) / n
	var sse float64
	for _, pt := range p.History {
		e := pt[1] - (icept + slope*pt[0]/86400)
		sse += e * e
	}
	se := math.Sqrt(sse/(n-2)) / math.Sqrt(sxx-sx*sx/n)
	p.GrowthPerDay = slope
	free := p.Total - p.Used
	daysAt := func(s float64) *float64 {
		if s <= 0 {
			return nil
		}
		d := math.Max(free/s, 0)
		return &d
	}
	if slope <= 0 {
		return
	}
	p.DaysLeft = daysAt(slope)
	p.DaysLow = daysAt(slope + 1.96*se)  // faster growth, sooner
	p.DaysHigh = daysAt(slope - 1.96*se) // slower growth; nil = may never fill
	// A nearly flat trend is "not growing", not 36 trillion days (dell_cap.go).
	capDays(p)
}

// unreadNote says how many arrays and clusters are not read ("2 arrays not
// read: ..."), since they have no pools and the totals leave them out.
func (s *Server) unreadNote(ctx context.Context) string {
	if s.Snaps == nil {
		return ""
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return ""
	}
	defer ref.Release()
	un, _ := ref.Snap.UnreadArrays(ctx)
	return unreadWords(un)
}

// unreadWords: "2 arrays not read (PowerMax 000120000001, NetApp na-02). Totals leave them out." "" for none.
func unreadWords(un []topology.ArrayUnread) string {
	var live []topology.ArrayUnread
	for _, u := range un {
		if u.State != "pending" { // pending: a read still going, not a fault yet
			live = append(live, u)
		}
	}
	if len(live) == 0 {
		return ""
	}
	var names []string
	for _, u := range live[:min(len(live), 6)] {
		names = append(names, arrayPlatLabel[u.Platform]+" "+u.Array)
	}
	n := strings.Join(names, ", ")
	if len(live) > 6 {
		n += fmt.Sprintf(" and %d more", len(live)-6)
	}
	w := "arrays"
	if len(live) == 1 {
		w = "array"
	}
	return fmt.Sprintf("%d %s not read (%s). Totals and forecasts leave them out, they are not zero.", len(live), w, n)
}

// unreadCount counts the unread arrays and clusters of a platform (""
// all), or of one array.
func unreadCount(ctx context.Context, t *topology.Snapshot, plat, array string) int {
	un, _ := t.UnreadArrays(ctx)
	n := 0
	for _, u := range un {
		if u.State != "pending" && (plat == "" || u.Platform == plat) && (array == "" || u.Array == array) {
			n++
		}
	}
	return n
}
