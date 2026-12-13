package api

// QoS tier planning (docs/qos.md): which IOPS limit tiers fit the VMs, and
// which VMs go above them. It works like the team's vm_io_analyze.py (same
// steps and numbers), fed from what SANset already stores, one point a day:
//
//   - Day high = the level the VM held that day (2nd highest 5-minute window
//     of Aria's 20-second peaks, read + write): a lone spike does not set it.
//   - Need = the highest NORMAL day high x headroom (1.5). Tukey far-out days
//     are left out; after a lasting level change (x1.8 on working days, 2+
//     days) only the days since then count.
//   - Idle (need < 50 IOPS and < 1 MB/s): left out of the tier maths, tier 1.
//   - Tiers: Jenks on log10 of the active needs; limit = busiest need / 0.8,
//     rounded up; tier 1 at least 1,000. limits= sets them by hand.
//   - Exceptions: substantial peaks, routine jobs (same time most days) over
//     the limit, check tier (one-off days over the limit on 30%+ of days),
//     high latency; plus SANset's: a vCenter disk limit below the need.
//   - Outputs: the script's _tiers, _vms and _exceptions CSVs.
//
// io=32k counts like vSAN and ESXi 8.0 U3+ (mClock): an I/O over 32 KB is
// several, estimated as max(IOPS, KB/s / 32).

import (
	"context"
	"encoding/csv"
	"fmt"
	"github.com/peleg2312/sanset/internal/jsyield"
	"github.com/peleg2312/sanset/internal/logx"
	"math"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// planVM is one VM's daily numbers, oldest first (NaN = no data that day).
type planVM struct {
	VC, Name, Cluster string
	Systems           []string  // platform|system of its storage
	IO, KB            []float64 // the day's high: the level held beyond its busiest 5-minute window
	Max, MaxKB        []float64 // the day's busiest 20-second sample
	TMax              []float64 // when that sample was (unix seconds)
	P95               []float64 // the day's 95th percentile of 5-minute IOPS (the level-change test)
	LatMax            []float64 // the day's worst 5-minute latency, ms
	LatP95            float64   // the VM's usual latency: 95th percentile over 30 days (NaN = none)
	Avg               bool      // day highs from 5-minute averages (no Aria peaks)
}

type planBase struct {
	vms  []planVM
	days int
	end  time.Time
	errs []string
}

const planMaxDays = 30

// QoSTier is one proposed tier.
type QoSTier struct {
	No          int
	Limit       float64 // IOPS
	VMs, Active int
	Idle        int
	NeedMin     float64
	NeedMax     float64
	MBsMax      float64
	Over        int // VMs over this limit on some day (one-off, not a routine job)
	JobsOver    int // VMs whose routine job goes over this limit
}

// QoSPlanVM is one VM's row.
type QoSPlanVM struct {
	VC, Name, Cluster string
	Systems           []string
	Typical           float64 // median day high
	Max               float64 // highest day high in the window
	Need              float64
	NeedMBs           float64
	Tier              int // 0 = above every tier (limits set by hand)
	Limit             float64
	Idle              bool
	DaysOver          int
	Days              int // days with data
	Used              int // days the need is taken from (since a level change)
	OutlierDays       int
	Shift             string   `json:",omitempty"` // "up 2.3x since 4 Dec: 800 to 1,850 IOPS"
	ShiftUp           bool     `json:",omitempty"`
	Peaks             int      // one-off peak days
	Check             string   `json:",omitempty"` // why to check its tier
	Suggest           int      `json:",omitempty"` // a better tier
	VCLimit           float64  `json:",omitempty"` // the tightest vCenter disk IOPS limit now
	ArrayLimit        float64  `json:",omitempty"` // the tightest array limit it sits behind
	ArrayLimitOn      string   `json:",omitempty"`
	Looks             []string // over | routine | shift | peak | latency | tight | notier | thin
	Avg               bool     `json:",omitempty"`
	Why               string
	Href              string
	Days30            []float64  `json:",omitempty"` // the day highs, for the row's sparkline
	Routine           string     `json:",omitempty"` // "every day at 02:10": a job that sets its busiest moment
	RoutineRuns       int        `json:",omitempty"`
	RoutineOver       int        `json:",omitempty"` // runs over the tier limit: for the VM's owner
	PeaksOver         int        `json:",omitempty"` // peaks over the tier limit
	PeakTop           float64    `json:",omitempty"` // the biggest peak, IOPS
	PeakX             float64    `json:",omitempty"` // ... x the usual day high
	PeakDay           string     `json:",omitempty"`
	LatDays           int        `json:",omitempty"` // days with high latency
	LatTop            float64    `json:",omitempty"`
	LatUsual          float64    `json:",omitempty"` // the VM's 95th percentile latency
	Coverage          float64    // share of the window with data
	Events            []QoSEvent `json:"-"` // for exceptions.csv
	OverAt            float64    `json:"-"` // busiest one-off day since the level change (not a routine run): over the limit = Over
}

// QoSEvent is one exception day (the script's _exceptions.csv rows).
type QoSEvent struct {
	Kind         string // peak | routine | latency
	Day          time.Time
	Above        bool // over the tier limit
	Job          string
	Peak, PeakKB float64
	XUsual       float64
	XLimit       float64
	Lat          float64
}

// QoSPlanGroup is a roll-up per vCenter, cluster or storage system.
type QoSPlanGroup struct {
	Key, Label string
	Platform   string `json:",omitempty"`
	VMs, Idle  int
	ByTier     []int   // VMs per tier (index = tier-1); last = above every tier
	Looks      int     // VMs needing a look
	SumLimits  float64 // what the VMs may push together under their limits
	SumTypical float64 // what they use at their usual day high
	Oversub    float64 // SumLimits / SumTypical
}

// QoSPlanResp is GET /api/qos/plan.
type QoSPlanResp struct {
	Tiers     []QoSTier
	Manual    bool
	VMs       []QoSPlanVM
	Total     int // VMs matching the list filter
	InScope   int // VMs analysed
	Idle      int
	LookCount map[string]int
	Dist      []int // VMs per 0.1 decade of need, from 10^0 to 10^6
	ByVC      []QoSPlanGroup
	ByCluster []QoSPlanGroup
	BySystem  []QoSPlanGroup
	Facets    map[string][]string
	Settings  map[string]float64
	Notes     []string
	Days      int
	Since     time.Time
	Errors    []string
	// When the unusual peaks happen (the script's heat map): per day of the
	// window (HeatDays, oldest first) and local hour, the VMs whose peak or
	// one-off day over the limit had its busiest moment then.
	HeatDays []string
	Heat     [][24]int
}

func (s *Server) qosPlanRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/qos/plan", s.snap(s.qosPlan))
	mux.HandleFunc("GET /api/qos/plan.csv", s.qosPlanCSV) // every VM in scope with its tier
	mux.HandleFunc("GET /api/qos/plan/points", s.snap(s.qosPlanPoints))
	mux.HandleFunc("GET /api/qos/plan/run", s.qosRunStatus) // the daily analysis: when, how long, running now
	mux.HandleFunc("POST /api/qos/plan/run", s.qosRunStart) // run it again now (VictoriaMetrics reads only)
}

// QoSPoints is GET /api/qos/plan/points: every VM in scope as one point for
// the tier editor (the script's dot plot), in columns to stay small at 36k.
type QoSPoints struct {
	Limits   []float64
	Fill     float64
	Manual   bool
	VCs      []string
	Clusters []string
	Name     []string
	VC       []int     // index in VCs
	Cluster  []int     // index in Clusters (-1 = none)
	Need     []float64 // IOPS
	Max      []float64 // busiest sample in the window
	Typical  []float64
	Flags    []int // 1 idle, 2 needs a look, 4 routine job over the limit, 8 vCenter limit too low
	// Over is each VM's busiest one-off day since its level changed (routine
	// runs left out): over a tier limit exactly when the tier cards count it
	// as "went over", for any limits the editor's lines are dragged to.
	Over []float64
}

func (s *Server) qosPlanPoints(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	resp, err := s.qosPlanAll(w, r, t)
	if err != nil {
		return nil, err
	}
	o := &QoSPoints{Fill: resp.Settings["fill"], Manual: resp.Manual}
	for _, x := range resp.Tiers {
		o.Limits = append(o.Limits, x.Limit)
	}
	vcI, clI := map[string]int{}, map[string]int{}
	idx := func(m map[string]int, list *[]string, k string) int {
		if k == "" {
			return -1
		}
		i, ok := m[k]
		if !ok {
			i = len(*list)
			m[k] = i
			*list = append(*list, k)
		}
		return i
	}
	n := len(resp.VMs)
	o.Name, o.VC, o.Cluster = make([]string, n), make([]int, n), make([]int, n)
	o.Need, o.Max, o.Typical, o.Flags, o.Over = make([]float64, n), make([]float64, n), make([]float64, n), make([]int, n), make([]float64, n)
	for i, v := range resp.VMs {
		o.Name[i], o.VC[i], o.Cluster[i] = v.Name, idx(vcI, &o.VCs, v.VC), idx(clI, &o.Clusters, v.VC+"/"+v.Cluster)
		// Need and Over rounded up: against whole-number limits they then fall
		// on the same side of each line as the exact numbers the tier cards use.
		o.Need[i], o.Max[i], o.Typical[i], o.Over[i] = math.Ceil(v.Need), math.Round(v.Max), math.Round(v.Typical), math.Ceil(v.OverAt)
		f := 0
		if v.Idle {
			f |= 1
		}
		if len(v.Looks) > 0 {
			f |= 2
		}
		if v.RoutineOver > 0 {
			f |= 4
		}
		if slices.Contains(v.Looks, "tight") {
			f |= 8
		}
		o.Flags[i] = f
	}
	return o, nil
}

func (s *Server) qosPlanCSV(w http.ResponseWriter, r *http.Request) {
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	resp, err := s.qosPlanAll(w, r, ref.Snap)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writePlanCSV(w, resp, r.URL.Query().Get("file"))
}

func fparam(v string, d, lo, hi float64) float64 {
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f < lo || f > hi || math.IsNaN(f) {
		return d
	}
	return f
}

// qosPlan: scope vc, cluster, system, site; settings tiers, headroom, fill, days, io, limits;
// list look, tier, q, sort, desc, offset, limit.
func (s *Server) qosPlan(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	resp, err := s.qosPlanAll(w, r, t)
	if err != nil {
		return nil, err
	}
	q := r.URL.Query()
	resp.listCut(q.Get("look"), q.Get("tier"), strings.ToLower(strings.TrimSpace(q.Get("q"))), q.Get("sort"), q.Get("desc") != "0",
		int(fparam(q.Get("offset"), 0, 0, 1e7)), int(fparam(q.Get("limit"), 50, 1, 500)),
		fparam(q.Get("nmin"), 0, 0, 1e9), fparam(q.Get("nmax"), 0, 0, 1e9))
	return resp, nil
}

// qosPlanAll is the plan for the scope with every VM row.
func (s *Server) qosPlanAll(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (*QoSPlanResp, error) {
	if s.Metrics == nil {
		return nil, httpErr{http.StatusServiceUnavailable, fmt.Errorf("metrics store not configured")}
	}
	site, err := siteParam(w, r, t)
	if err != nil {
		return nil, err
	}
	q := r.URL.Query()
	cfg := planCfg{
		tiers:    int(fparam(q.Get("tiers"), 4, 1, 8)),
		headroom: fparam(q.Get("headroom"), 1.5, 1, 4),
		fill:     fparam(q.Get("fill"), 0.8, 0.3, 1),
		days:     int(fparam(q.Get("days"), 30, 3, planMaxDays)),
		io32k:    q.Get("io") == "32k",
		tier1Min: fparam(q.Get("tier1"), 1000, 0, 1e6),
		tzo:      int(fparam(q.Get("tzo"), 0, -840, 840)),
		weekend:  weekendDays(q.Get("weekend")),
	}
	for _, x := range strings.Split(q.Get("limits"), ",") {
		if f, err := strconv.ParseFloat(strings.TrimSpace(x), 64); err == nil && f > 0 {
			cfg.limits = append(cfg.limits, f)
		}
	}
	sc := planScope{vc: q.Get("vc"), cluster: q.Get("cluster"), system: q.Get("system"), site: site}
	if !warming(r.Context()) {
		s.qosRecent.note(planWarmURL(q, site))
	}
	// The analysis of 36k VMs takes about a second: keep each answer (per
	// settings and scope), refreshed in the background every 5 minutes, so
	// only the first ask of new settings waits. Paging, sorting and search cut a copy.
	key := fmt.Sprintf("%+v/%s|%s|%s|%s", cfg, sc.vc, sc.cluster, sc.system, sc.site)
	s.planAns.setMax(32)
	resp, err := s.planAns.getTTL(key, 5*time.Minute, func() (*QoSPlanResp, error) {
		base, err := s.planBaseNow()
		if err != nil {
			return nil, err
		}
		all, _ := s.qosLimits() // the limits in place (vCenter disks, arrays)
		if sc.site != "" {
			ref, err := s.Snaps.Acquire()
			if err != nil {
				return nil, err
			}
			sc.vcSite = ref.Snap.SiteMap(context.Background(), topology.SiteVCenter)
			ref.Release()
		}
		return planAnswer(base, all, cfg, sc), nil
	})
	if err != nil {
		return nil, err
	}
	cp := *resp
	return &cp, nil
}

// planBaseNow is the 30 days of daily VM numbers. They change only when a
// day ends, so the load (about 10 s at full scale, 16 range reads over every
// VM) runs once a day, and again only if it came back empty.
func (s *Server) planBaseNow() (*planBase, error) {
	s.planC.setThin(func(b *planBase) bool { return b == nil || len(b.vms) == 0 })
	return s.planC.getTTL("all", planBaseTTL(time.Now()), func() (*planBase, error) {
		ref, err := s.Snaps.Acquire()
		if err != nil {
			return nil, err
		}
		defer ref.Release()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		t0 := time.Now()
		b := s.loadPlanBase(ctx, ref.Snap)
		s.qosRun.loaded(b, time.Since(t0))
		return b, nil
	})
}

// planDayLag: the day just ended counts once its last samples are in
// (Aria lands 30 s after each 5 minutes, Unisphere 60 s, refills later).
const planDayLag = 15 * time.Minute

// planBaseTTL is how long a loaded base stays fresh at now: an answer loaded
// since the last day closed (UTC midnight + planDayLag) is fresh, an older one
// is reloaded in the background (and served meanwhile).
func planBaseTTL(now time.Time) time.Duration {
	ready := now.UTC().Truncate(24 * time.Hour).Add(planDayLag)
	if now.Before(ready) {
		ready = ready.Add(-24 * time.Hour)
	}
	return max(now.Sub(ready), 5*time.Minute)
}

// planWarmParams are the query keys that change a plan answer (not the list
// cut: look, tier, q, sort, paging).
var planWarmParams = []string{"vc", "cluster", "system", "tiers", "headroom", "fill", "days", "io", "tier1", "limits", "tzo", "weekend"}

// planWarmURL is the points URL for the answer q asks for: warming it keeps
// that answer ready (the plan list and the CSVs cut the same answer).
func planWarmURL(q url.Values, site string) string {
	w := url.Values{}
	for _, k := range planWarmParams {
		if v := q.Get(k); v != "" {
			w.Set(k, v)
		}
	}
	if site != "" {
		w.Set("site", site)
	}
	return "/api/qos/plan/points?" + w.Encode()
}

type planCfg struct {
	tiers          int
	headroom, fill float64
	days           int
	io32k          bool
	tier1Min       float64
	limits         []float64
	tzo            int // the browser's getTimezoneOffset: minutes west of UTC
	weekend        map[time.Weekday]bool
}

// weekendDays reads "fri,sat" (the script's default and SANset's); "none" = no weekend.
func weekendDays(v string) map[time.Weekday]bool {
	if strings.TrimSpace(v) == "" {
		v = "fri,sat"
	}
	out := map[time.Weekday]bool{}
	for _, d := range strings.Split(strings.ToLower(v), ",") {
		d = strings.TrimSpace(d)
		for wd := time.Sunday; wd <= time.Saturday; wd++ {
			if len(d) >= 3 && strings.HasPrefix(strings.ToLower(wd.String()), d[:3]) {
				out[wd] = true
			}
		}
	}
	return out
}

type planScope struct {
	vc, cluster, system, site string
	vcSite                    map[string]string
}

// loadPlanBase reads 30 days of daily numbers for every VM, one point a day:
// the held day high and the busiest sample (and when) from Aria's 20-second
// peaks, the daily 95th percentile of the 5-minute IOPS, and the latency.
func (s *Server) loadPlanBase(ctx context.Context, t *topology.Snapshot) *planBase {
	// One point at each UTC midnight: point i holds the whole day before it
	// (the script counts whole days; today's part-day waits for midnight).
	end := evalAt(ctx).UTC().Truncate(24 * time.Hour)
	start := end.Add(-time.Duration(planMaxDays-1) * 24 * time.Hour)
	b := &planBase{days: planMaxDays, end: end}
	var mu sync.Mutex
	read := func(q string) map[string][]float64 {
		ser, err := s.Metrics.QueryRange(ctx, q, start, end, 24*time.Hour)
		planStep(ctx)
		out := map[string][]float64{}
		if err != nil {
			mu.Lock()
			b.errs = append(b.errs, q+": "+err.Error())
			mu.Unlock()
			return out
		}
		for _, x := range ser {
			k := x.Labels["vc"] + "/" + x.Labels["vm"]
			if x.Labels["vm"] == "" {
				continue
			}
			row := out[k]
			if row == nil {
				row = make([]float64, planMaxDays)
				for i := range row {
					row[i] = math.NaN()
				}
				out[k] = row
			}
			for _, p := range x.Points {
				i := planMaxDays - 1 - int(math.Round(end.Sub(time.Unix(int64(p[0]), 0)).Hours()/24))
				if i >= 0 && i < planMaxDays && !math.IsNaN(p[1]) && (math.IsNaN(row[i]) || p[1] > row[i]) {
					row[i] = p[1]
				}
			}
		}
		return out
	}
	// held: the level the VM held beyond its busiest 5-minute window. The
	// script's day high is the level held for 60 s in total (its 4th highest
	// 20-second sample), so a lone short spike does not set it; a spike under a
	// minute fills one 5-minute window (two at most), so the day's 2nd highest
	// window peak (of 288) leaves it out the same way.
	held := func(m string) string { return "max by (vc, vm) (quantile_over_time(0.9965, " + m + "[1d]))" }
	top := func(m string) string { return "max by (vc, vm) (max_over_time(" + m + "[1d]))" }
	when := func(m string) string { return "max by (vc, vm) (tmax_over_time(" + m + "[1d]))" }
	var rp, wp, rk, wk, rpx, wpx, rkx, wkx, rt, wt, ra, wa, rka, wka, r95, w95, rl, wl map[string][]float64
	var lp map[string]float64
	parallel(
		func() { rp = read(held("sanset_vm_read_iops_peak")) },
		func() { wp = read(held("sanset_vm_write_iops_peak")) },
		func() { rk = read(held("sanset_vm_read_kbps_peak")) },
		func() { wk = read(held("sanset_vm_write_kbps_peak")) },
		func() { rpx = read(top("sanset_vm_read_iops_peak")) },
		func() { wpx = read(top("sanset_vm_write_iops_peak")) },
		func() { rkx = read(top("sanset_vm_read_kbps_peak")) },
		func() { wkx = read(top("sanset_vm_write_kbps_peak")) },
		func() { rt = read(when("sanset_vm_read_iops_peak")) },
		func() { wt = read(when("sanset_vm_write_iops_peak")) },
		func() { r95 = read("max by (vc, vm) (quantile_over_time(0.95, sanset_vm_read_iops[1d]))") },
		func() { w95 = read("max by (vc, vm) (quantile_over_time(0.95, sanset_vm_write_iops[1d]))") },
		func() { rl = read(top("sanset_vm_read_latency_ms")) },
		func() { wl = read(top("sanset_vm_write_latency_ms")) },
		func() {
			lp = map[string]float64{}
			for _, m := range []string{"sanset_vm_read_latency_ms", "sanset_vm_write_latency_ms"} {
				xs := s.qvec(ctx, "max by (vc, vm) (quantile_over_time(0.95, "+m+"[720h]))")
				planStep(ctx)
				for _, x := range xs {
					k := x.L["vc"] + "/" + x.L["vm"]
					lp[k] = math.Max(lp[k], x.V)
				}
			}
		},
	)
	// 5-minute averages, read only when some VM has no Aria peaks (vCenter
	// direct without peaks, an Aria without the peak metrics).
	nVM := int64(0)
	if rows, err := t.Rows(ctx, `SELECT COUNT(*) AS n FROM vms`); err == nil && len(rows) == 1 {
		nVM = rowInt(rows[0], "n")
	}
	if len(rp) == 0 || len(wp) == 0 || nVM > int64(min(len(rp), len(wp))) {
		parallel(
			func() { ra = read(top("sanset_vm_read_iops")) },
			func() { wa = read(top("sanset_vm_write_iops")) },
			func() { rka = read(top("sanset_vm_read_kbps")) },
			func() { wka = read(top("sanset_vm_write_kbps")) },
		)
	}
	sum := func(a, b []float64) []float64 {
		if a == nil || b == nil {
			return nil
		}
		out := make([]float64, len(a))
		for i := range a {
			out[i] = a[i] + b[i] // NaN on either side stays NaN: never half a VM
		}
		return out
	}
	// worse: the higher of read and write (latency); NaN only when both are.
	worse := func(a, b []float64) []float64 {
		if a == nil {
			return b
		}
		if b == nil {
			return a
		}
		out := make([]float64, len(a))
		for i := range a {
			switch {
			case math.IsNaN(a[i]):
				out[i] = b[i]
			case math.IsNaN(b[i]):
				out[i] = a[i]
			default:
				out[i] = math.Max(a[i], b[i])
			}
		}
		return out
	}
	// at: when the busier side peaked.
	at := func(rx, wx, rt, wt []float64) []float64 {
		if rt == nil && wt == nil {
			return nil
		}
		out := make([]float64, planMaxDays)
		for i := range out {
			out[i] = math.NaN()
			r, w := math.NaN(), math.NaN()
			if rx != nil {
				r = rx[i]
			}
			if wx != nil {
				w = wx[i]
			}
			switch {
			case wt != nil && !math.IsNaN(w) && (math.IsNaN(r) || w >= r):
				out[i] = wt[i]
			case rt != nil && !math.IsNaN(r):
				out[i] = rt[i]
			}
		}
		return out
	}
	// VMs from the topology: cluster and storage systems.
	sys := map[string][]string{}
	if rows, err := t.Rows(ctx, `
WITH lunsys AS (
  SELECT lun_id, 'powermax|' || array AS sys FROM pmax_volumes WHERE lun_id IS NOT NULL
  UNION SELECT lun_id, 'ontap|' || cluster FROM ontap_luns WHERE lun_id IS NOT NULL
  UNION SELECT lun_id, 'powerflex|' || system FROM pflex_volumes WHERE lun_id IS NOT NULL),
 vl AS (
  SELECT vd.vm_id AS vm, l.id AS lun FROM vm_datastores vd JOIN ds_devices dd ON dd.ds_id = vd.ds_id JOIN luns l ON l.naa = dd.naa
  UNION SELECT vm_id, lun_id FROM vm_rdms)
SELECT DISTINCT c.name AS vc, v.name AS vm, ls.sys AS sys FROM vl JOIN lunsys ls ON ls.lun_id = vl.lun
  JOIN vms v ON v.id = vl.vm JOIN vcenters c ON c.id = v.vc_id`); err == nil {
		for _, r := range rows {
			k := rowStr(r, "vc") + "/" + rowStr(r, "vm")
			sys[k] = append(sys[k], rowStr(r, "sys"))
		}
	}
	if t.HasTable(ctx, "vast_volumes") {
		if rows, err := t.Rows(ctx, `
WITH vl AS (
  SELECT vd.vm_id AS vm, l.id AS lun FROM vm_datastores vd JOIN ds_devices dd ON dd.ds_id = vd.ds_id JOIN luns l ON l.naa = dd.naa
  UNION SELECT vm_id, lun_id FROM vm_rdms)
SELECT DISTINCT c.name AS vc, v.name AS vm, 'vast|' || x.cluster AS sys FROM vl JOIN vast_volumes x ON x.lun_id = vl.lun
  JOIN vms v ON v.id = vl.vm JOIN vcenters c ON c.id = v.vc_id`); err == nil {
			for _, r := range rows {
				k := rowStr(r, "vc") + "/" + rowStr(r, "vm")
				sys[k] = append(sys[k], rowStr(r, "sys"))
			}
		}
	}
	rows, err := t.Rows(ctx, `SELECT c.name AS vc, v.name AS vm, v.cluster AS cluster FROM vms v JOIN vcenters c ON c.id = v.vc_id`)
	if err != nil {
		b.errs = append(b.errs, "topology: "+err.Error())
		return b
	}
	for _, r := range rows {
		k := rowStr(r, "vc") + "/" + rowStr(r, "vm")
		v := planVM{VC: rowStr(r, "vc"), Name: rowStr(r, "vm"), Cluster: rowStr(r, "cluster"), Systems: sys[k]}
		sort.Strings(v.Systems)
		if io := sum(rp[k], wp[k]); io != nil {
			v.IO, v.KB = io, sum(rk[k], wk[k])
			v.Max, v.MaxKB = sum(rpx[k], wpx[k]), sum(rkx[k], wkx[k])
			v.TMax = at(rpx[k], wpx[k], rt[k], wt[k])
		} else if io := sum(ra[k], wa[k]); io != nil {
			// 5-minute averages: no short spike to leave out, and no "when".
			v.IO, v.KB, v.Avg = io, sum(rka[k], wka[k]), true
			v.Max, v.MaxKB = v.IO, v.KB
		} else {
			continue // no numbers: not in the plan
		}
		if v.KB == nil {
			v.KB = make([]float64, len(v.IO))
		}
		v.P95, v.LatMax = sum(r95[k], w95[k]), worse(rl[k], wl[k])
		v.LatP95 = math.NaN()
		if x, ok := lp[k]; ok && x > 0 {
			v.LatP95 = x
		}
		b.vms = append(b.vms, v)
	}
	return b
}

// planResult is one VM's analysis.
type planResult struct {
	vm                     *planVM
	vals, kbs              []float64 // the window's held day highs (NaN kept)
	maxs, maxKB            []float64 // the window's busiest samples
	need, needKB, typ, max float64
	typKB                  float64
	from                   int // index in vals the need counts from
	idle                   bool
	outliers, days         int
	used                   int // days the need is taken from
	shift                  string
	shiftUp                bool
	routine                *planRoutine
	runs                   []bool // routine[i]: the day's busiest moment was a run of the routine job
	mod                    []int  // local minute of the day of each day's busiest moment (-1 = not known)
	peakDays               []int  // one-off peaks: over 2x the usual day high (and big), not routine
	latDays                []int
	latThr                 float64
	day                    func(i int) time.Time // local midnight of window day i
}

// planRoutine is a job at the same time every day (or every week) that sets
// the VM's busiest moment: a backup, a batch.
type planRoutine struct {
	Weekly bool
	WD     time.Weekday
	Mod    int // minute of the day, local
	Runs   int
	Of     int // days (weeks) it could have run
}

func (p *planRoutine) when() string {
	at := fmt.Sprintf("%02d:%02d", p.Mod/60, p.Mod%60)
	if p.Weekly {
		return "every " + p.WD.String() + " at " + at
	}
	return "every day at " + at
}

func pctlF(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	x := p / 100 * float64(len(sorted)-1)
	i := int(math.Floor(x))
	if i+1 >= len(sorted) {
		return sorted[len(sorted)-1]
	}
	return sorted[i] + (x-float64(i))*(sorted[i+1]-sorted[i])
}

func medianF(v []float64) float64 {
	s := slices.Clone(v)
	sort.Float64s(s)
	return pctlF(s, 50)
}

// normalTop is the highest day high that is still normal behaviour, and how many days were left out.
func normalTop(peaks []float64) (float64, int) {
	if len(peaks) == 0 {
		return 0, 0
	}
	s := slices.Clone(peaks)
	sort.Float64s(s)
	if len(s) >= 7 {
		lg := make([]float64, len(s))
		for i, x := range s {
			lg[i] = math.Log10(math.Max(x, 1))
		}
		q1, q3 := pctlF(lg, 25), pctlF(lg, 75)
		fence := math.Pow(10, math.Max(q3+3*(q3-q1), q3+math.Log10(2)))
		n := 0
		top := 0.0
		for _, x := range s {
			if x <= fence {
				top = x
			} else {
				n++
			}
		}
		return top, n
	}
	if len(s) >= 3 && s[len(s)-1] > 3*s[len(s)-2] {
		return s[len(s)-2], 1
	}
	return s[len(s)-1], 0
}

// findShift: the day the level changed by >= 1.8x and stayed changed (2+ days).
func findShift(vals []float64) (k int, before, after float64, ok bool) {
	const x, minDays = 1.8, 2
	idx := []int{}
	for i, v := range vals {
		if !math.IsNaN(v) {
			idx = append(idx, i)
		}
	}
	if len(idx) < 2+minDays {
		return 0, 0, 0, false
	}
	// Both medians lie between the lowest and the highest day: when those are
	// less than x apart, or all under the floor, no split can pass (most VMs;
	// this runs for every VM on each new setting).
	lo, hi := math.Inf(1), 0.0
	for _, i := range idx {
		lo, hi = math.Min(lo, vals[i]), math.Max(hi, vals[i])
	}
	if hi < 50 || math.Max(hi, 1) < x*math.Max(lo, 1) {
		return 0, 0, 0, false
	}
	half := 1 + (x-1)/2
	best := -1.0
	bv, av, tmp := make([]float64, 0, len(idx)), make([]float64, 0, len(idx)), make([]float64, len(idx))
	med := func(v []float64) float64 {
		s := tmp[:len(v)]
		copy(s, v)
		sort.Float64s(s)
		return pctlF(s, 50)
	}
	for j := 2; j <= len(idx)-minDays; j++ {
		bv, av = bv[:0], av[:0]
		for _, i := range idx[:j] {
			bv = append(bv, vals[i])
		}
		for _, i := range idx[j:] {
			av = append(av, vals[i])
		}
		b, a := math.Max(med(bv), 1), math.Max(med(av), 1)
		if math.Max(a, b) < 50 { // script: min_iops / 2
			continue
		}
		r := a / b
		var beyond func(float64) bool
		switch {
		case r >= x:
			beyond = func(v float64) bool { return v >= b*half }
		case r <= 1/x:
			beyond = func(v float64) bool { return v <= b/half }
		default:
			continue
		}
		if !beyond(vals[idx[j]]) || beyond(vals[idx[j-1]]) {
			continue
		}
		n := 0
		for _, v := range av {
			if beyond(v) {
				n++
			}
		}
		if float64(n) < 0.8*float64(len(av)) {
			continue
		}
		if sep := math.Abs(math.Log(r)); sep > best {
			best, k, before, after, ok = sep, idx[j], b, a, true
		}
	}
	return
}

func analyzeVM(v *planVM, cfg planCfg, end time.Time) planResult {
	n := len(v.IO)
	from := max(0, n-cfg.days)
	w := n - from
	val := func(a []float64, j int) float64 {
		if a == nil {
			return math.NaN()
		}
		return a[j]
	}
	conv := func(io, kb float64) float64 {
		if cfg.io32k && !math.IsNaN(io) && !math.IsNaN(kb) {
			return math.Max(io, kb/32)
		}
		return io
	}
	r := planResult{vm: v, vals: make([]float64, w), kbs: make([]float64, w), maxs: make([]float64, w), maxKB: make([]float64, w), runs: make([]bool, w)}
	r.day = func(i int) time.Time { return end.Add(-time.Duration(w-i) * 24 * time.Hour) } // the (UTC) day point i covers
	mod := make([]int, w)                                                                  // local minute of the day of the busiest sample; -1 = not known
	p95 := make([]float64, w)
	for i := 0; i < w; i++ {
		j := from + i
		r.vals[i], r.kbs[i] = conv(v.IO[j], v.KB[j]), v.KB[j]
		r.maxs[i], r.maxKB[i] = conv(val(v.Max, j), val(v.MaxKB, j)), val(v.MaxKB, j)
		if math.IsNaN(r.maxs[i]) || r.maxs[i] < r.vals[i] {
			r.maxs[i] = r.vals[i]
		}
		if math.IsNaN(r.maxKB[i]) || r.maxKB[i] < r.kbs[i] {
			r.maxKB[i] = r.kbs[i]
		}
		mod[i] = -1
		if t := val(v.TMax, j); !math.IsNaN(t) && t > 0 {
			lt := time.Unix(int64(t), 0).UTC().Add(-time.Duration(cfg.tzo) * time.Minute)
			mod[i] = lt.Hour()*60 + lt.Minute()
		}
		p95[i] = val(v.P95, j)
	}
	r.mod = mod
	// Level change (script find_shift): the daily 95th percentile on working
	// days only, so a quiet weekend is never a change; the day highs when the
	// percentile is not stored.
	sv := p95
	if !slices.ContainsFunc(p95, func(x float64) bool { return !math.IsNaN(x) }) {
		sv = r.vals
	}
	var work []int
	for i := range sv {
		if !math.IsNaN(sv[i]) && !cfg.weekend[r.day(i).Weekday()] {
			work = append(work, i)
		}
	}
	if len(work) >= 4 {
		ws := make([]float64, len(work))
		for x, i := range work {
			ws[x] = sv[i]
		}
		if k, b, a, ok := findShift(ws); ok {
			k = work[k]
			r.shiftUp = a > b
			word := "down"
			if r.shiftUp {
				word = "up"
			}
			r.shift = fmt.Sprintf("%s %.1fx on %s: %s to %s IOPS", word, math.Max(a/b, b/a), r.day(k).Format("2 Jan"), humanNum(b), humanNum(a))
			after := 0
			for i := k; i < w; i++ {
				if !math.IsNaN(r.vals[i]) {
					after++
				}
			}
			if after >= 2 { // judged by its new level, up or down
				r.from = k
			}
		}
	}
	// Routine job: the day's busiest moment at the same time on most days.
	r.routine = findRoutine(mod, func(i int) time.Weekday { return r.day(i).Weekday() })
	if p := r.routine; p != nil {
		var runMax []float64
		for i := range mod {
			if isRun(p, mod[i], r.day(i).Weekday()) {
				runMax = append(runMax, r.maxs[i])
			}
		}
		med := medianF(runMax)
		for i := range mod {
			// A run much bigger than the job's usual run is not routine (script rec_big 2).
			if isRun(p, mod[i], r.day(i).Weekday()) && !(r.maxs[i] > 2*med && r.maxs[i] >= 100) {
				r.runs[i] = true
			}
		}
	}
	var peaks, kbs []float64
	for i := r.from; i < w; i++ {
		if !math.IsNaN(r.vals[i]) {
			peaks = append(peaks, r.vals[i])
			kbs = append(kbs, nanZero(r.kbs[i]))
		}
	}
	for _, x := range r.vals {
		if !math.IsNaN(x) {
			r.days++
		}
	}
	for _, x := range r.maxs {
		if !math.IsNaN(x) {
			r.max = math.Max(r.max, x)
		}
	}
	r.used = len(peaks)
	top, out := normalTop(peaks)
	topKB, _ := normalTop(kbs)
	r.outliers = out
	r.need, r.needKB = top*cfg.headroom, topKB*cfg.headroom
	r.typ, r.typKB = medianF(peaks), medianF(kbs)
	r.idle = r.need < 50 && r.needKB/1024 < 1
	// Substantial peaks: the day's busiest sample over 2x the usual day high
	// and 500+ IOPS, or over 2x the usual MB/s and 50+ MB/s; routine runs are
	// the job, not a peak.
	thrIO, thrKB := math.Max(2*r.typ, 500), math.Max(2*r.typKB, 50*1024)
	for i := r.from; i < w; i++ {
		if !r.runs[i] && (r.maxs[i] > thrIO || r.maxKB[i] > thrKB) {
			r.peakDays = append(r.peakDays, i)
		}
	}
	// High latency: 20 ms or more and 3x the VM's usual (its 95th percentile).
	if !math.IsNaN(v.LatP95) && v.LatMax != nil {
		r.latThr = math.Max(20, 3*v.LatP95)
		for i := 0; i < w; i++ {
			if x := v.LatMax[from+i]; !math.IsNaN(x) && x >= r.latThr {
				r.latDays = append(r.latDays, i)
			}
		}
	}
	return r
}

// findRoutine finds a daily job (script mark_recurring): the day's busiest
// moment within 30 minutes of the same time on 60% or more of the days
// between its first and last run, 5+ runs. Else a weekly one: the same
// weekday and time on 60% of the weeks, 4+ runs.
func findRoutine(mod []int, wd func(int) time.Weekday) *planRoutine {
	const win, frac = 30, 0.6
	near := func(a, b int) bool { d := (a - b + 1440) % 1440; return d <= win || d >= 1440-win }
	var best *planRoutine
	for i, m := range mod {
		if m < 0 {
			continue
		}
		var hits []int
		for j, x := range mod {
			if x >= 0 && near(x, m) {
				hits = append(hits, j)
			}
		}
		span := hits[len(hits)-1] - hits[0] + 1
		// The script looks at spikes (rare); here every day has a busiest
		// moment, so a few days lining up by chance is common: 5 runs at least.
		if len(hits) >= 5 && float64(len(hits)) >= frac*float64(span) {
			if best == nil || best.Weekly || len(hits) > best.Runs {
				ms := make([]int, len(hits))
				for x, j := range hits {
					ms[x] = mod[j]
				}
				best = &planRoutine{Mod: circMeanMin(ms), Runs: len(hits), Of: span}
			}
			continue
		}
		if best != nil && !best.Weekly {
			continue
		}
		var wk []int
		for _, j := range hits {
			if (j-i)%7 == 0 {
				wk = append(wk, j)
			}
		}
		if len(wk) >= 4 && float64(len(wk)) >= frac*float64((wk[len(wk)-1]-wk[0])/7+1) && (best == nil || len(wk) > best.Runs) {
			ms := make([]int, len(wk))
			for x, j := range wk {
				ms[x] = mod[j]
			}
			best = &planRoutine{Weekly: true, WD: wd(i), Mod: circMeanMin(ms), Runs: len(wk), Of: (wk[len(wk)-1]-wk[0])/7 + 1}
		}
	}
	return best
}

func isRun(p *planRoutine, m int, d time.Weekday) bool {
	if p == nil || m < 0 || p.Weekly && d != p.WD {
		return false
	}
	x := (m - p.Mod + 1440) % 1440
	return x <= 30 || x >= 1410
}

// circMeanMin is the mean time of day of minutes on the 24-hour circle.
func circMeanMin(ms []int) int {
	var sx, sy float64
	for _, m := range ms {
		a := float64(m) / 1440 * 2 * math.Pi
		sx, sy = sx+math.Cos(a), sy+math.Sin(a)
	}
	a := math.Atan2(sy, sx)
	if a < 0 {
		a += 2 * math.Pi
	}
	return int(math.Round(a/(2*math.Pi)*1440)) % 1440
}

func nanZero(x float64) float64 {
	if math.IsNaN(x) {
		return 0
	}
	return x
}

var niceSteps = []float64{1, 1.5, 2, 2.5, 3, 4, 5, 6, 7.5, 8, 10}

// niceUp is the smallest round number >= x: 100, 150, 200, 250, 300, 400, 500, 600, 750, 800, 1000...
func niceUp(x float64) float64 {
	x = math.Max(x, 1)
	e := math.Pow(10, math.Floor(math.Log10(x)))
	for _, m := range niceSteps {
		if m*e >= x-1e-9 {
			return math.Round(m * e)
		}
	}
	return 10 * e
}

// naturalBreaks splits values into k groups (Fisher/Jenks, optimal 1-D) on a
// log scale; it returns each group's upper bound (log10, rounded to 0.01).
func naturalBreaks(values []float64, k int) []float64 {
	xs := make([]float64, len(values))
	for i, v := range values {
		xs[i] = math.Round(math.Log10(math.Max(v, 1))*100) / 100
	}
	sort.Float64s(xs)
	var keys, w []float64
	for _, x := range xs {
		if len(keys) > 0 && keys[len(keys)-1] == x {
			w[len(w)-1]++
		} else {
			keys = append(keys, x)
			w = append(w, 1)
		}
	}
	m := len(keys)
	k = max(1, min(k, m))
	cw, cs, cq := make([]float64, m+1), make([]float64, m+1), make([]float64, m+1)
	for i := range keys {
		cw[i+1] = cw[i] + w[i]
		cs[i+1] = cs[i] + w[i]*keys[i]
		cq[i+1] = cq[i] + w[i]*keys[i]*keys[i]
	}
	sse := func(i, j int) float64 {
		W, S := cw[j]-cw[i], cs[j]-cs[i]
		return (cq[j] - cq[i]) - S*S/W
	}
	inf := math.Inf(1)
	dp := make([][]float64, k+1)
	arg := make([][]int, k+1)
	for c := range dp {
		dp[c] = make([]float64, m+1)
		arg[c] = make([]int, m+1)
		for j := range dp[c] {
			dp[c][j] = inf
		}
	}
	dp[0][0] = 0
	for c := 1; c <= k; c++ {
		for j := c; j <= m; j++ {
			best, bi := inf, c-1
			for i := c - 1; i < j; i++ {
				if v := dp[c-1][i] + sse(i, j); v < best {
					best, bi = v, i
				}
			}
			dp[c][j], arg[c][j] = best, bi
		}
	}
	var bounds []float64
	j := m
	for c := k; c >= 1; c-- {
		bounds = append(bounds, keys[j-1])
		j = arg[c][j]
	}
	sort.Float64s(bounds)
	return bounds
}

// buildTiers returns the tier limits for the analysed VMs.
func buildTiers(res []planResult, cfg planCfg) ([]float64, []string) {
	var notes []string
	if len(cfg.limits) > 0 {
		l := slices.Clone(cfg.limits)
		sort.Float64s(l)
		return slices.Compact(l), []string{"Tier limits set by hand."}
	}
	var active []float64
	idleMax := 0.0
	for _, r := range res {
		if r.idle {
			idleMax = math.Max(idleMax, r.need)
		} else {
			active = append(active, r.need)
		}
	}
	floor := math.Max(niceUp(idleMax/cfg.fill), niceUp(math.Max(cfg.tier1Min, 1)))
	if len(active) == 0 {
		return []float64{floor}, []string{"Every VM is almost idle, so there is one tier."}
	}
	bounds := naturalBreaks(active, cfg.tiers)
	groupMax := make([]float64, len(bounds))
	for _, n := range active {
		x := math.Round(math.Log10(math.Max(n, 1))*100) / 100
		for i, b := range bounds {
			if x <= b+1e-9 {
				groupMax[i] = math.Max(groupMax[i], n)
				break
			}
		}
	}
	set := map[float64]bool{}
	for _, g := range groupMax {
		if g > 0 {
			set[math.Max(niceUp(g/cfg.fill), floor)] = true
		}
	}
	var limits []float64
	for l := range set {
		limits = append(limits, l)
	}
	sort.Float64s(limits)
	if len(limits) < cfg.tiers {
		notes = append(notes, fmt.Sprintf("Only %d tiers came out (you asked for %d): the VMs' needs are not spread enough.", len(limits), cfg.tiers))
	}
	return limits, notes
}

// tierOf: the lowest tier whose limit holds the need at fill (0 = none, when set by hand).
func tierOf(need float64, limits []float64, fill float64, manual bool) int {
	for i, l := range limits {
		if l*fill >= need-1e-9 {
			return i + 1
		}
	}
	if manual {
		return 0
	}
	return len(limits)
}

func planAnswer(b *planBase, all *qosAll, cfg planCfg, sc planScope) *QoSPlanResp {
	out := &QoSPlanResp{Tiers: []QoSTier{}, VMs: []QoSPlanVM{}, LookCount: map[string]int{}, Dist: make([]int, 60),
		ByVC: []QoSPlanGroup{}, ByCluster: []QoSPlanGroup{}, BySystem: []QoSPlanGroup{}, Facets: map[string][]string{},
		Notes: []string{}, Errors: b.errs, Days: cfg.days, Since: b.end.Add(-time.Duration(cfg.days) * 24 * time.Hour),
		Settings: map[string]float64{"tiers": float64(cfg.tiers), "headroom": cfg.headroom, "fill": cfg.fill, "days": float64(cfg.days), "tier1": cfg.tier1Min}}
	if out.Errors == nil {
		out.Errors = []string{}
	}
	out.Heat = make([][24]int, cfg.days)
	for i := range cfg.days {
		out.HeatDays = append(out.HeatDays, out.Since.Add(time.Duration(i)*24*time.Hour).Format("2006-01-02"))
	}
	if cfg.io32k {
		out.Settings["io32k"] = 1
	}
	// Limits in place per VM.
	vcLim, arrLim, arrOn := map[string]float64{}, map[string]float64{}, map[string]string{}
	if all != nil {
		for i := range all.rows {
			r := &all.rows[i]
			if r.MaxIOPS <= 0 {
				continue
			}
			for k := range r.vmKeys {
				if r.Platform == "vmware" {
					if v, ok := vcLim[k]; !ok || r.MaxIOPS < v {
						vcLim[k] = r.MaxIOPS
					}
				} else if v, ok := arrLim[k]; !ok || r.MaxIOPS < v {
					arrLim[k], arrOn[k] = r.MaxIOPS, qosPlatformWord(r.Platform)+" "+r.Kind+" "+r.Object
				}
			}
		}
	}
	// Scope and cascading facets.
	fv, fc, fs := map[string]bool{}, map[string]bool{}, map[string]bool{}
	var res []planResult
	var pick []int
	for i := range b.vms {
		v := &b.vms[i]
		if sc.site != "" && sc.vcSite[v.VC] != sc.site {
			continue
		}
		okV, okC, okS := sc.vc == "" || v.VC == sc.vc, sc.cluster == "" || v.Cluster == sc.cluster, sc.system == "" || slices.Contains(v.Systems, sc.system)
		if okC && okS {
			fv[v.VC] = true
		}
		if okV && okS && v.Cluster != "" {
			fc[v.Cluster] = true
		}
		if okV && okC {
			for _, x := range v.Systems {
				fs[x] = true
			}
		}
		if !okV || !okC || !okS {
			continue
		}
		pick = append(pick, i)
	}
	// Each VM's analysis stands alone: spread them over the cores (0.6 s on
	// one core at 36k VMs, so a new setting answers in a fraction of that).
	res = make([]planResult, len(pick))
	workers := min(runtime.GOMAXPROCS(0), 8, max(1, len(pick)/2000))
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer logx.Recover("qos:analyze")
			defer wg.Done()
			for j := w; j < len(pick); j += workers {
				if j%512 == 511 {
					jsyield.Maybe()
				}
				res[j] = analyzeVM(&b.vms[pick[j]], cfg, b.end)
			}
		}()
	}
	wg.Wait()
	out.Facets["vc"], out.Facets["cluster"], out.Facets["system"] = qosSet(fv), qosSet(fc), qosSet(fs)
	out.InScope = len(res)
	limits, notes := buildTiers(res, cfg)
	out.Notes = append(out.Notes, notes...)
	out.Manual = len(cfg.limits) > 0
	tiers := make([]QoSTier, len(limits))
	for i, l := range limits {
		tiers[i] = QoSTier{No: i + 1, Limit: l}
	}
	nT := len(limits)
	groups := map[string]map[string]*QoSPlanGroup{"vc": {}, "cluster": {}, "system": {}}
	grp := func(kind, key, label, platform string) *QoSPlanGroup {
		g := groups[kind][key]
		if g == nil {
			g = &QoSPlanGroup{Key: key, Label: label, Platform: platform, ByTier: make([]int, nT+1)}
			groups[kind][key] = g
		}
		return g
	}
	avgVMs := 0
	for _, r := range res {
		v := r.vm
		k := v.VC + "/" + v.Name
		tier := 1
		if !r.idle {
			tier = tierOf(r.need, limits, cfg.fill, out.Manual)
		}
		lim := 0.0
		if tier > 0 {
			lim = limits[tier-1]
		}
		row := QoSPlanVM{VC: v.VC, Name: v.Name, Cluster: v.Cluster, Systems: v.Systems, Typical: r.typ, Max: r.max, Need: r.need, NeedMBs: r.needKB / 1024,
			Tier: tier, Limit: lim, Idle: r.idle, Days: r.days, Used: r.used, OutlierDays: r.outliers, Shift: r.shift, ShiftUp: r.shiftUp,
			VCLimit: vcLim[k], ArrayLimit: arrLim[k], ArrayLimitOn: arrOn[k], Avg: v.Avg, Href: objLinkVM(v.VC, v.Name), Looks: []string{}}
		if v.Avg {
			avgVMs++
		}
		for _, x := range r.vals {
			row.Days30 = append(row.Days30, math.Round(nanZero(x)))
		}
		row.Coverage = float64(r.days) / float64(max(len(r.vals), 1))
		// Exceptions (script find_exceptions + classify): days whose busiest
		// sample is over the tier limit, from the level change on. A routine
		// job's run goes to the owner list; the rest are one-off.
		var oneoff []float64
		isOne := map[int]bool{}
		for i := r.from; i < len(r.maxs); i++ {
			if !math.IsNaN(r.maxs[i]) && !r.runs[i] {
				row.OverAt = math.Max(row.OverAt, r.maxs[i])
			}
		}
		for i := r.from; i < len(r.maxs); i++ {
			if lim <= 0 || math.IsNaN(r.maxs[i]) || r.maxs[i] <= lim {
				continue
			}
			if r.runs[i] {
				row.RoutineOver++
				row.Events = append(row.Events, QoSEvent{Kind: "routine", Day: r.day(i), Above: true, Job: r.routine.when(), Peak: r.maxs[i], PeakKB: nanZero(r.maxKB[i]), XLimit: r.maxs[i] / lim})
				continue
			}
			row.DaysOver++
			oneoff = append(oneoff, r.maxs[i])
			isOne[i] = true
		}
		if p := r.routine; p != nil {
			row.Routine, row.RoutineRuns = p.when(), p.Runs
		}
		// Peaks to show: the substantial ones and every one-off day over the limit.
		rows := slices.Clone(r.peakDays)
		for i := range isOne {
			if !slices.Contains(rows, i) {
				rows = append(rows, i)
			}
		}
		sort.Ints(rows)
		for _, i := range rows {
			if h := r.mod[i]; h >= 0 && !r.idle {
				if d := i - (len(r.vals) - cfg.days); d >= 0 && d < cfg.days {
					out.Heat[d][h/60]++
				}
			}
			x := r.maxs[i] / math.Max(r.typ, 1)
			e := QoSEvent{Kind: "peak", Day: r.day(i), Peak: r.maxs[i], PeakKB: nanZero(r.maxKB[i]), XUsual: x}
			if lim > 0 {
				e.XLimit, e.Above = r.maxs[i]/lim, r.maxs[i] > lim
			}
			if e.Above {
				row.PeaksOver++
			}
			if x > row.PeakX {
				row.PeakX, row.PeakTop, row.PeakDay = x, r.maxs[i], r.day(i).Format("2 Jan")
			}
			row.Events = append(row.Events, e)
		}
		row.Peaks = len(rows)
		for _, i := range r.latDays {
			x := v.LatMax[len(v.LatMax)-len(r.vals)+i]
			row.LatDays++
			row.LatTop = math.Max(row.LatTop, x)
			row.Events = append(row.Events, QoSEvent{Kind: "latency", Day: r.day(i), Peak: nanZero(r.maxs[i]), Lat: x})
		}
		if row.LatDays > 0 {
			row.LatUsual = v.LatP95
		}
		used := max(r.used, 1)
		if !r.idle && row.DaysOver >= 2 && float64(row.DaysOver) >= 0.3*float64(used) {
			row.Check = fmt.Sprintf("Over its limit on %d of %d days", row.DaysOver, used)
			sort.Float64s(oneoff)
			want := pctlF(oneoff, 75)
			for i, l := range limits {
				if l >= want || i == len(limits)-1 {
					if i+1 != tier {
						row.Suggest = i + 1
					}
					break
				}
			}
			row.Looks = append(row.Looks, "over")
		}
		if row.RoutineOver > 0 {
			row.Looks = append(row.Looks, "routine")
		}
		if tier == 0 {
			row.Looks = append(row.Looks, "notier")
		}
		if r.shift != "" {
			row.Looks = append(row.Looks, "shift")
		}
		if row.Peaks > 0 && !r.idle {
			row.Looks = append(row.Looks, "peak")
		}
		if row.LatDays > 0 {
			row.Looks = append(row.Looks, "latency")
		}
		if row.VCLimit > 0 && row.VCLimit < r.need/cfg.headroom {
			row.Looks = append(row.Looks, "tight")
		}
		if r.used < 7 {
			row.Looks = append(row.Looks, "thin")
		}
		row.Why = planWhy(&row, r, cfg)
		for _, l := range row.Looks {
			out.LookCount[l]++
		}
		if len(row.Looks) > 0 {
			out.LookCount["any"]++
		}
		if r.idle {
			out.Idle++
		}
		// Tiers.
		if tier > 0 {
			t := &tiers[tier-1]
			t.VMs++
			if r.idle {
				t.Idle++
			} else {
				t.Active++
				if t.NeedMin == 0 || r.need < t.NeedMin {
					t.NeedMin = r.need
				}
				t.NeedMax = math.Max(t.NeedMax, r.need)
				t.MBsMax = math.Max(t.MBsMax, r.needKB/1024)
			}
			if row.DaysOver > 0 {
				t.Over++
			}
			if row.RoutineOver > 0 {
				t.JobsOver++
			}
		}
		if !r.idle {
			b := int(math.Floor(math.Log10(math.Max(r.need, 1)) * 10))
			out.Dist[max(0, min(59, b))]++
		}
		// Roll-ups.
		add := func(g *QoSPlanGroup) {
			g.VMs++
			if r.idle {
				g.Idle++
			}
			if tier > 0 {
				g.ByTier[tier-1]++
			} else {
				g.ByTier[nT]++
			}
			if len(row.Looks) > 0 {
				g.Looks++
			}
			g.SumLimits += lim
			g.SumTypical += r.typ
		}
		add(grp("vc", v.VC, v.VC, ""))
		if v.Cluster != "" {
			add(grp("cluster", v.VC+"/"+v.Cluster, v.Cluster, ""))
		}
		for _, x := range v.Systems {
			p, n, _ := strings.Cut(x, "|")
			add(grp("system", x, n, p))
		}
		out.VMs = append(out.VMs, row)
	}
	out.Tiers = tiers
	if avgVMs > 0 {
		out.Notes = append(out.Notes, fmt.Sprintf("%d VMs have no 20-second peaks from Aria: their day highs are 5-minute averages, so their need may be low.", avgVMs))
	}
	if out.InScope == 0 && len(b.vms) == 0 {
		out.Notes = append(out.Notes, "No VM IOPS history yet: the plan needs the VMs' IOPS from Aria or vCenter.")
	}
	flat := func(kind string) []QoSPlanGroup {
		l := []QoSPlanGroup{}
		for _, g := range groups[kind] {
			if g.SumTypical > 0 {
				g.Oversub = g.SumLimits / g.SumTypical
			}
			l = append(l, *g)
		}
		sort.Slice(l, func(i, j int) bool {
			if l[i].Looks != l[j].Looks {
				return l[i].Looks > l[j].Looks
			}
			if l[i].VMs != l[j].VMs {
				return l[i].VMs > l[j].VMs
			}
			return l[i].Key < l[j].Key
		})
		return l
	}
	out.ByVC, out.ByCluster, out.BySystem = flat("vc"), flat("cluster"), flat("system")
	return out
}

func qosPlatformWord(p string) string {
	switch p {
	case "ontap":
		return "NetApp"
	case "powermax":
		return "PowerMax"
	case "powerflex":
		return "PowerFlex"
	case "vast":
		return "VAST"
	}
	return "vCenter"
}

// planWhy is the VM's verdict in one or two plain sentences.
func planWhy(row *QoSPlanVM, r planResult, cfg planCfg) string {
	// The script's verdict, sentence by sentence, then what SANset adds.
	var p []string
	if r.idle {
		p = append(p, fmt.Sprintf("Almost idle (needs %s IOPS): left out of the tier maths, put in tier 1.", humanNum(r.need)))
	} else {
		s := fmt.Sprintf("Needs %s IOPS (its highest normal day, %s, + %.0f%%).", humanNum(r.need), humanNum(r.need/cfg.headroom), 100*(cfg.headroom-1))
		if r.outliers == 1 {
			s += " One unusual day left out."
		} else if r.outliers > 1 {
			s += fmt.Sprintf(" %d unusual days left out.", r.outliers)
		}
		p = append(p, s)
	}
	if r.shift != "" {
		s := "Its load went " + r.shift
		if r.from > 0 {
			s += ", and the need counts from then"
		}
		if r.shiftUp {
			s += ". Worth checking with the owner"
		}
		p = append(p, s+".")
	}
	if row.Routine != "" {
		p = append(p, fmt.Sprintf("A routine job %s (%d of %d days) makes its busiest moment.", row.Routine, row.RoutineRuns, routineOf(r)))
	}
	if row.Peaks > 0 && !r.idle {
		s := "One unusual peak"
		if row.Peaks > 1 {
			s = fmt.Sprintf("%d unusual peaks", row.Peaks)
		}
		s += fmt.Sprintf(" (usual day high %s IOPS). Highest: %s, %s IOPS, %.1fx the usual", humanNum(r.typ), row.PeakDay, humanNum(row.PeakTop), row.PeakX)
		if row.PeaksOver > 0 {
			s += fmt.Sprintf(". %d over the limit.", row.PeaksOver)
		} else {
			s += ", under the limit."
		}
		p = append(p, s)
	}
	if row.LatDays > 0 {
		p = append(p, fmt.Sprintf("High latency on %d day%s (usual %.1f ms), up to %.0f ms.", row.LatDays, plural(row.LatDays), row.LatUsual, row.LatTop))
	}
	if row.RoutineOver > 0 {
		p = append(p, fmt.Sprintf("The routine job %s goes over the limit on %d of %d runs. Talk to the VM's owner.", row.Routine, row.RoutineOver, row.RoutineRuns))
	}
	if row.Check != "" {
		s := row.Check + ": check its tier"
		if row.Suggest > 0 {
			s += fmt.Sprintf(" (tier %d fits better)", row.Suggest)
		}
		p = append(p, s+".")
	}
	if r.used < 7 {
		p = append(p, fmt.Sprintf("The need is based on %d days only.", r.used))
	}
	if row.Coverage < 0.9 {
		p = append(p, fmt.Sprintf("Data for %.0f%% of the period only.", 100*row.Coverage))
	}
	if row.VCLimit > 0 {
		if row.VCLimit < r.need/cfg.headroom {
			p = append(p, fmt.Sprintf("Its vCenter disk limit of %s IOPS is below its normal day high: ESXi holds it back now.", humanNum(row.VCLimit)))
		} else {
			p = append(p, fmt.Sprintf("Already limited in vCenter to %s IOPS.", humanNum(row.VCLimit)))
		}
	}
	if row.ArrayLimit > 0 {
		p = append(p, fmt.Sprintf("Sits behind %s (%s IOPS).", row.ArrayLimitOn, humanNum(row.ArrayLimit)))
	}
	if row.Avg {
		p = append(p, "From 5-minute averages (no 20-second peaks).")
	}
	return strings.Join(p, " ")
}

func routineOf(r planResult) int {
	if r.routine == nil {
		return 0
	}
	return r.routine.Of
}

// listCut filters, sorts and pages the VM rows.
func (o *QoSPlanResp) listCut(look, tier, text, by string, desc bool, offset, limit int, nmin, nmax float64) {
	var keep []QoSPlanVM
	tn, _ := strconv.Atoi(tier)
	for _, v := range o.VMs {
		if look == "any" && len(v.Looks) == 0 || look != "" && look != "any" && !slices.Contains(v.Looks, look) {
			continue
		}
		if tier != "" && v.Tier != tn {
			continue
		}
		if text != "" && !strings.Contains(strings.ToLower(v.Name+" "+v.VC+" "+v.Cluster), text) {
			continue
		}
		if nmax > 0 && (v.Need < nmin || v.Need > nmax) { // a range picked on the chart
			continue
		}
		keep = append(keep, v)
	}
	val := func(v *QoSPlanVM) float64 {
		switch by {
		case "typical":
			return v.Typical
		case "max":
			return v.Max
		case "tier":
			return float64(v.Tier)*1e9 + v.Need
		case "over":
			return float64(v.DaysOver)
		case "look":
			// Worst first: a limit already too low, over the tier often, no tier, load changed, peaks.
			w := 0.0
			for _, l := range v.Looks {
				w += map[string]float64{"tight": 1e6, "over": 1e5, "routine": 5e4, "notier": 1e4, "shift": 1e3, "peak": 1e2, "latency": 10, "thin": 1}[l]
			}
			return w*1e7 + math.Min(v.Need, 1e7-1)
		case "use":
			if v.Limit > 0 {
				return v.Max / v.Limit
			}
			return 0
		}
		return v.Need
	}
	sort.SliceStable(keep, func(i, j int) bool {
		if by == "name" {
			if desc {
				return keep[i].Name > keep[j].Name
			}
			return keep[i].Name < keep[j].Name
		}
		a, b := val(&keep[i]), val(&keep[j])
		if a != b {
			if desc {
				return a > b
			}
			return a < b
		}
		return keep[i].VC+keep[i].Name < keep[j].VC+keep[j].Name
	})
	o.Total = len(keep)
	if offset > len(keep) {
		offset = len(keep)
	}
	keep = keep[offset:min(len(keep), offset+limit)]
	if keep == nil {
		keep = []QoSPlanVM{}
	}
	o.VMs = keep
}

// writePlanCSV writes one of the script's three outputs: file=tiers
// (_tiers.csv), vms (_vms.csv, the default) or exceptions (_exceptions.csv),
// same columns (blank where SANset keeps only daily numbers), then SANset's own.
func writePlanCSV(w http.ResponseWriter, o *QoSPlanResp, file string) {
	if file != "tiers" && file != "exceptions" {
		file = "vms"
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="sanset-qos_`+file+`.csv"`)
	cw := csv.NewWriter(w)
	f := func(x float64) string { return strconv.FormatFloat(math.Round(x), 'f', -1, 64) }
	f1 := func(x float64) string { return strconv.FormatFloat(math.Round(x*10)/10, 'f', -1, 64) }
	f2 := func(x float64) string { return strconv.FormatFloat(math.Round(x*100)/100, 'f', -1, 64) }
	yes := func(b bool) string {
		if b {
			return "yes"
		}
		return ""
	}
	switch file {
	case "tiers":
		_ = cw.Write([]string{"tier", "limit_iops", "vms", "active_vms", "idle_vms", "need_min_iops", "need_max_iops", "need_max_mbps_info"})
		for _, t := range o.Tiers {
			_ = cw.Write([]string{strconv.Itoa(t.No), f(t.Limit), strconv.Itoa(t.VMs), strconv.Itoa(t.Active), strconv.Itoa(t.Idle), f(t.NeedMin), f(t.NeedMax), f1(t.MBsMax)})
		}
	case "vms":
		_ = cw.Write([]string{"vm", "cluster", "vm_id", "tier", "limit_iops", "need_iops", "need_mbps", "idle",
			"days_used", "p99_1min_iops", "max_1min_iops", "max_20s_iops", "max_1min_mbps",
			"substantial_peaks", "routine_jobs_over_limit", "check_tier", "level_change",
			"abnormal_days_left_out", "provisional", "coverage_pct", "vcenter", "disk", "vmdk_file",
			// SANset's own
			"storage", "usual_day_high_iops", "routine_job", "high_latency_days", "vcenter_disk_limit_iops", "array_limit_iops", "array_limit_on", "verdict"})
		vms := slices.Clone(o.VMs)
		sort.SliceStable(vms, func(i, j int) bool {
			ti, tj := vms[i].Tier, vms[j].Tier
			if ti == 0 {
				ti = 1 << 20
			}
			if tj == 0 {
				tj = 1 << 20
			}
			if ti != tj {
				return ti > tj
			}
			return vms[i].Need > vms[j].Need
		})
		for _, v := range vms {
			check := v.Check
			if check != "" && v.Suggest > 0 {
				check += fmt.Sprintf("; suggest tier %d", v.Suggest)
			}
			routine := ""
			if v.RoutineOver > 0 {
				routine = "1"
			} else {
				routine = "0"
			}
			_ = cw.Write([]string{v.Name, v.Cluster, "", strconv.Itoa(v.Tier), f(v.Limit), f(v.Need), f1(v.NeedMBs), yes(v.Idle),
				strconv.Itoa(usedDays(v)), "", "", f(v.Max), "",
				strconv.Itoa(v.Peaks), routine, check, v.Shift,
				strconv.Itoa(v.OutlierDays), yes(usedDays(v) < 7), f(100 * v.Coverage), v.VC, "", "",
				storageWords(v.Systems), f(v.Typical), v.Routine, strconv.Itoa(v.LatDays), f(v.VCLimit), f(v.ArrayLimit), v.ArrayLimitOn, v.Why})
		}
	case "exceptions":
		_ = cw.Write([]string{"vm", "cluster", "tier", "limit_iops", "category", "above_limit", "routine_job", "start", "end",
			"duration_s", "peak_iops", "peak_mbps", "x_usual_daily_high", "x_limit", "latency_ms", "vcenter", "disk"})
		type ex struct {
			v *QoSPlanVM
			e QoSEvent
		}
		var rows []ex
		for i := range o.VMs {
			for _, e := range o.VMs[i].Events {
				rows = append(rows, ex{&o.VMs[i], e})
			}
		}
		order := map[string]int{"peak": 0, "routine": 1, "latency": 2}
		sort.SliceStable(rows, func(i, j int) bool {
			a, b := rows[i], rows[j]
			if order[a.e.Kind] != order[b.e.Kind] {
				return order[a.e.Kind] < order[b.e.Kind]
			}
			if a.e.Above != b.e.Above {
				return a.e.Above
			}
			return a.e.XUsual > b.e.XUsual
		})
		day := func(t time.Time) string { return t.Format("2006-01-02") }
		for _, x := range rows {
			v, e := x.v, x.e
			xu, xl, lat, mbs := "", "", "", ""
			if e.XUsual > 0 {
				xu = f2(e.XUsual)
			}
			if e.XLimit > 0 {
				xl = f2(e.XLimit)
			}
			if e.Lat > 0 {
				lat = f1(e.Lat)
			}
			if e.Kind != "latency" {
				mbs = f1(e.PeakKB / 1024)
			}
			// SANset keeps daily numbers: start and end are the day (local).
			_ = cw.Write([]string{v.Name, v.Cluster, strconv.Itoa(v.Tier), f(v.Limit), e.Kind, yes(e.Above), e.Job, day(e.Day), day(e.Day.Add(24 * time.Hour)),
				"", f(e.Peak), mbs, xu, xl, lat, v.VC, ""})
		}
	}
	cw.Flush()
}

// storageWords is "PowerMax 000197900449; NetApp ntap-01".
func storageWords(sys []string) string {
	out := make([]string, len(sys))
	for i, x := range sys {
		p, n, _ := strings.Cut(x, "|")
		out[i] = qosPlatformWord(p) + " " + n
	}
	return strings.Join(out, "; ")
}

// usedDays is the days a VM's need is taken from (since a level change).
func usedDays(v QoSPlanVM) int { return v.Used }
