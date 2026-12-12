package api

// Capacity graphs (docs/capacity.md, "Capacity graphs"): for one system (a
// PowerMax array, NetApp cluster, PowerFlex system or VAST cluster), or every
// system of a platform, each pool's used, size, subscribed, allocated,
// snapshot space and data reduction over 1 day to 1 year, plus its growth
// over the range. Only series the collectors and Harvest already store: no
// new call to any array. A measure not read for a platform is absent, never 0.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// capRanges: range -> step. Points stay between 96 and 365 per series.
var capRanges = map[string][2]time.Duration{
	"1d":   {24 * time.Hour, 15 * time.Minute},
	"7d":   {7 * 24 * time.Hour, time.Hour},
	"30d":  {30 * 24 * time.Hour, 6 * time.Hour},
	"90d":  {90 * 24 * time.Hour, 24 * time.Hour},
	"180d": {180 * 24 * time.Hour, 24 * time.Hour},
	"1y":   {365 * 24 * time.Hour, 24 * time.Hour},
}

// capMeasure is one stored series per pool. Agg: how series of one pool are
// folded (VictoriaMetrics already folds with the same "by"; the browser demo
// answers per series, so Go folds again: a no-op on folded answers).
type capMeasure struct {
	Key, Metric, Agg string
	PerSystem        bool // labelled by system only (VAST): the platform's one pool per system
}

// capHistPlat: per platform, its pool labels and measures. "logical" and
// "physical" give the ONTAP data reduction (logical / physical).
var capHistPlat = map[string]struct {
	By       [2]string
	Pool     string // the pool name of PerSystem measures
	Measures []capMeasure
}{
	"powermax": {By: [2]string{"array", "srp"}, Measures: []capMeasure{
		{"used", "sanset_powermax_srp_used_bytes", "max", false},
		{"total", "sanset_powermax_srp_capacity_bytes", "max", false},
		{"subscribed", "sanset_powermax_srp_subscribed_bytes", "max", false},
		{"allocated", "sanset_powermax_srp_allocated_bytes", "max", false},
		{"snapshot", "sanset_powermax_srp_snapshot_used_bytes", "max", false},
		{"drr", "sanset_powermax_srp_drr", "max", false},
	}},
	"powerflex": {By: [2]string{"system", "pool"}, Measures: []capMeasure{
		{"used", "sanset_powerflex_pool_used_bytes", "max", false},
		{"total", "sanset_powerflex_pool_capacity_bytes", "max", false},
		{"subscribed", "sanset_powerflex_pool_subscribed_bytes", "max", false},
	}},
	"ontap": {By: [2]string{"cluster", "aggr"}, Measures: []capMeasure{
		{"used", "aggr_space_used", "max", false},
		{"total", "aggr_space_total", "max", false},
		{"subscribed", "volume_size", "sum", false},
		{"snapshot", "volume_snapshots_size_used", "sum", false},
		{"logical", "aggr_logical_used_wo_snapshots", "max", false},
		{"physical", "aggr_physical_used_wo_snapshots", "max", false},
	}},
	"vast": {By: [2]string{"cluster", "pool"}, Pool: "physical", Measures: []capMeasure{
		{"used", "sanset_vast_cluster_physical_used_bytes", "max", false},
		{"total", "sanset_vast_cluster_physical_bytes", "max", false},
		{"subscribed", "sanset_vast_volume_size_bytes", "sum", true},
		{"drr", "sanset_vast_data_reduction_ratio", "max", true},
	}},
}

var capHistOrder = []string{"powermax", "ontap", "powerflex", "vast"}

// nums is a series of numbers with NaN (no sample) written as null.
type nums []float64

func (n nums) MarshalJSON() ([]byte, error) {
	b := make([]byte, 0, 2+len(n)*8)
	b = append(b, '[')
	for i, v := range n {
		if i > 0 {
			b = append(b, ',')
		}
		if math.IsNaN(v) || math.IsInf(v, 0) {
			b = append(b, "null"...)
			continue
		}
		// Bytes to the byte and ratios to 3 decimals are more than a chart can show.
		if math.Abs(v) >= 1000 {
			b = strconv.AppendFloat(b, math.Round(v), 'f', -1, 64)
		} else {
			b = strconv.AppendFloat(b, math.Round(v*1000)/1000, 'f', -1, 64)
		}
	}
	return append(b, ']'), nil
}

// CapHistPool is one pool's series and its growth over the range.
type CapHistPool struct {
	Platform, Array, Name string
	// Series by measure (used, total, subscribed, allocated, snapshot, drr),
	// aligned with the answer's T. A measure not read is not in the map.
	Series map[string]nums
	// Growth over the range from the used series: Grew = last - first,
	// PerDay = least-squares slope. Both 0 with under two points.
	First, Last  float64
	Grew, PerDay float64
	Points       int
}

type capHistResp struct {
	Range    string
	Step     int64   // seconds between points
	T        []int64 // unix seconds, the start of each point's window
	Platform string  `json:",omitempty"`
	Array    string  `json:",omitempty"`
	Pools    []CapHistPool
	Measures []string // measures with at least one number, in display order
	Errors   []string `json:",omitempty"`
}

// capHist answers /api/capacity/history?range=30d&platform=ontap&array=c1.
// Without array: every system of the platform (without platform, every
// platform), used and size only, for the top growers and the systems chart.
func (s *Server) capHist(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	q := r.URL.Query()
	rng := q.Get("range")
	if _, ok := capRanges[rng]; !ok {
		rng = "30d"
	}
	plat, array := q.Get("platform"), q.Get("array")
	if _, ok := capHistPlat[plat]; plat != "" && !ok {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("unknown platform %q", plat))
		return
	}
	if plat == "" {
		array = ""
	}
	key := rng + "\x00" + plat + "\x00" + array
	ttl := cacheTTL
	if capRanges[rng][1] >= 6*time.Hour {
		ttl = 5 * time.Minute // daily and 6-hour points move slowly
	}
	v, err := s.capHistCache.getTTL(key, ttl, func() (*capHistResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		resp := s.loadCapHist(ctx, rng, plat, array, time.Now())
		if len(resp.Pools) == 0 && len(resp.Errors) > 0 {
			return nil, errors.New(strings.Join(resp.Errors, "; "))
		}
		return resp, nil
	})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	if site := q.Get("site"); site != "" && s.Snaps != nil && array == "" {
		if ref, aerr := s.Snaps.Acquire(); aerr == nil {
			defer ref.Release()
			st, serr := siteParam(w, r, ref.Snap)
			if serr != nil {
				writeErr(w, http.StatusBadRequest, serr)
				return
			}
			sm := capSites(r.Context(), ref.Snap)
			c := *v
			c.Pools = onSite(v.Pools, st, func(p CapHistPool) string { return sm.of(p.Platform, p.Array, "") })
			v = &c
		}
	}
	writeJSON(w, v)
}

func (s *Server) loadCapHist(ctx context.Context, rng, plat, array string, now time.Time) *capHistResp {
	span, step := capRanges[rng][0], capRanges[rng][1]
	// The last point holds the window still running (today so far, this hour so far).
	end := now.Truncate(step).Add(step)
	start := end.Add(-span + step)
	resp := &capHistResp{Range: rng, Step: int64(step.Seconds()), Platform: plat, Array: array, Pools: []CapHistPool{}}
	for t := start; !t.After(end); t = t.Add(step) {
		resp.T = append(resp.T, t.Add(-step).Unix())
	}
	// A point stamped t covers (t-step, t]: its index, rounded, so a store that
	// moves the last point to "now" still lands it on the last slot.
	idx := func(t float64) (int, bool) {
		n := int(math.Round((t - float64(start.Unix())) / step.Seconds()))
		return n, n >= 0 && n < len(resp.T)
	}
	plats := capHistOrder
	if plat != "" {
		plats = []string{plat}
	}
	type job struct {
		plat string
		m    capMeasure
	}
	var jobs []job
	for _, p := range plats {
		for _, m := range capHistPlat[p].Measures {
			if array == "" && m.Key != "used" && m.Key != "total" {
				continue // the systems view draws used and size only
			}
			jobs = append(jobs, job{p, m})
		}
	}
	type poolKey struct{ plat, array, pool string }
	got := map[poolKey]map[string]nums{}
	read := map[string]bool{}
	errs := make([]string, len(jobs))
	results := make([][]struct {
		k poolKey
		v nums
	}, len(jobs))
	var fns []func()
	for i, j := range jobs {
		fns = append(fns, func() {
			pc := capHistPlat[j.plat]
			by := pc.By[0]
			if !j.m.PerSystem {
				by += ", " + pc.By[1]
			}
			sel := ""
			if array != "" {
				sel = "{" + pc.By[0] + "=" + promQ(array) + "}"
			}
			q := fmt.Sprintf("%s by (%s) (max_over_time(%s%s[%s]))", j.m.Agg, by, j.m.Metric, sel, fmtRange(step))
			ser, err := s.Metrics.QueryRange(ctx, q, start, end, step)
			if err != nil {
				errs[i] = j.plat + " " + j.m.Key + ": " + shortErr(err)
				return
			}
			fold := map[poolKey]nums{}
			var order []poolKey
			for _, x := range ser {
				k := poolKey{j.plat, x.Labels[pc.By[0]], x.Labels[pc.By[1]]}
				if j.m.PerSystem {
					k.pool = pc.Pool
				}
				if k.array == "" || k.pool == "" || array != "" && k.array != array {
					continue
				}
				v := fold[k]
				if v == nil {
					v = make(nums, len(resp.T))
					for n := range v {
						v[n] = math.NaN()
					}
					fold[k] = v
					order = append(order, k)
				}
				for _, pt := range x.Points {
					n, ok := idx(pt[0])
					if !ok || math.IsNaN(pt[1]) {
						continue
					}
					switch {
					case math.IsNaN(v[n]):
						v[n] = pt[1]
					case j.m.Agg == "sum":
						v[n] += pt[1]
					case pt[1] > v[n]:
						v[n] = pt[1]
					}
				}
			}
			for _, k := range order {
				results[i] = append(results[i], struct {
					k poolKey
					v nums
				}{k, fold[k]})
			}
		})
	}
	parallel(fns...)
	for i, j := range jobs {
		if errs[i] != "" {
			resp.Errors = append(resp.Errors, errs[i])
		}
		for _, r := range results[i] {
			if j.m.Key != "used" && j.m.Key != "total" && got[r.k] == nil {
				continue // a pool is one with used or size; a lone subscribed is not
			}
			if got[r.k] == nil {
				got[r.k] = map[string]nums{}
			}
			got[r.k][j.m.Key] = r.v
		}
	}
	// ONTAP data reduction: logical over physical, where both were read.
	for k, m := range got {
		lg, ph := m["logical"], m["physical"]
		delete(m, "logical")
		delete(m, "physical")
		if lg == nil || ph == nil {
			continue
		}
		d := make(nums, len(lg))
		for i := range d {
			d[i] = math.NaN()
			if ph[i] > 0 && !math.IsNaN(lg[i]) {
				d[i] = lg[i] / ph[i]
			}
		}
		got[k]["drr"] = d
	}
	for k, m := range got {
		p := CapHistPool{Platform: k.plat, Array: k.array, Name: k.pool, Series: map[string]nums{}}
		for mk, v := range m {
			if hasNum(v) {
				p.Series[mk] = v
				read[mk] = true
			}
		}
		if p.Series["used"] == nil && p.Series["total"] == nil {
			continue
		}
		capGrowth(&p, resp.T)
		resp.Pools = append(resp.Pools, p)
	}
	sort.Slice(resp.Pools, func(i, j int) bool {
		a, b := resp.Pools[i], resp.Pools[j]
		if a.Platform != b.Platform {
			return a.Platform < b.Platform
		}
		if a.Array != b.Array {
			return a.Array < b.Array
		}
		return a.Name < b.Name
	})
	for _, m := range []string{"used", "total", "subscribed", "allocated", "snapshot", "drr"} {
		if read[m] {
			resp.Measures = append(resp.Measures, m)
		}
	}
	return resp
}

func hasNum(v nums) bool {
	for _, x := range v {
		if !math.IsNaN(x) {
			return true
		}
	}
	return false
}

// capGrowth sets a pool's growth over the range from its used series.
func capGrowth(p *CapHistPool, ts []int64) {
	u := p.Series["used"]
	var xs, ys []float64
	for i, v := range u {
		if !math.IsNaN(v) {
			xs, ys = append(xs, float64(ts[i])), append(ys, v)
		}
	}
	p.Points = len(xs)
	if len(xs) == 0 {
		return
	}
	p.First, p.Last = ys[0], ys[len(ys)-1]
	if len(xs) < 2 {
		return
	}
	p.Grew = p.Last - p.First
	var mx, my float64
	for i := range xs {
		mx += xs[i]
		my += ys[i]
	}
	mx /= float64(len(xs))
	my /= float64(len(xs))
	var num, den float64
	for i := range xs {
		num += (xs[i] - mx) * (ys[i] - my)
		den += (xs[i] - mx) * (xs[i] - mx)
	}
	if den > 0 {
		p.PerDay = num / den * 86400
	}
}

var _ json.Marshaler = nums(nil)
