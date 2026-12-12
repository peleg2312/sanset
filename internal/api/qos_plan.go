package api

// QoS tier planning (docs/qos.md): which IOPS limit tiers fit the VMs, and
// which VMs go above them. The method follows the team's vm_io_analyze.py,
// fed from what SANset already stores instead of a separate collector CSV:
//
//   - A VM's day high = the highest of Aria's 20-second peaks that day
//     (sanset_vm_{read,write}_iops_peak; read + write, never a peak added to
//     an average: without peaks both sides are 5-minute averages).
//   - Need = the highest NORMAL day high x headroom (1.5). A day far above the
//     VM's usual range (Tukey far out on a log scale and over 2x the upper
//     quartile) is left out. After a lasting level change (x1.8 for 2+ days)
//     only the days since then count.
//   - Idle (need < 50 IOPS and < 1 MB/s): left out of the tier maths, tier 1.
//   - Tiers: the active needs split into k natural groups on a log scale
//     (Jenks); each tier's limit = its busiest need / fill (0.8), rounded up
//     to a round number; tier 1 at least 1,000. Each VM goes to the lowest
//     tier where its need is under fill x the limit. limits= sets them by hand.
//   - Exceptions: days over the tier's limit (often = 30% of days or more:
//     check the tier), one-off peaks (2x the usual day high and 500+ IOPS),
//     level changes, and a vCenter disk limit already below the VM's need.
//
// io=32k counts like vSAN and ESXi 8.0 U3+ (mClock): an I/O over 32 KB is
// several, estimated as max(IOPS, KB/s / 32).

import (
	"context"
	"encoding/csv"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// planVM is one VM's daily highs, oldest first (NaN = no data that day).
type planVM struct {
	VC, Name, Cluster string
	Systems           []string // platform|system of its storage
	IO, KB            []float64
	Avg               bool // day highs from 5-minute averages (no Aria peaks)
}

type planBase struct {
	vms  []planVM
	days int
	end  time.Time
	errs []string
}

var planCache cache[*planBase]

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
	Over        int // VMs over this limit on some day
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
	OutlierDays       int
	Shift             string   `json:",omitempty"` // "up 2.3x since 4 Dec: 800 to 1,850 IOPS"
	ShiftUp           bool     `json:",omitempty"`
	Peaks             int      // one-off peak days
	Check             string   `json:",omitempty"` // why to check its tier
	Suggest           int      `json:",omitempty"` // a better tier
	VCLimit           float64  `json:",omitempty"` // the tightest vCenter disk IOPS limit now
	ArrayLimit        float64  `json:",omitempty"` // the tightest array limit it sits behind
	ArrayLimitOn      string   `json:",omitempty"`
	Looks             []string // over | shift | peak | tight | notier | thin
	Avg               bool     `json:",omitempty"`
	Why               string
	Href              string
	Days30            []float64 `json:",omitempty"` // the day highs, for the row's sparkline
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
}

func (s *Server) qosPlanRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/qos/plan", s.snap(s.qosPlan))
	mux.HandleFunc("GET /api/qos/plan.csv", s.qosPlanCSV) // every VM in scope with its tier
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
	writePlanCSV(w, resp)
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
		int(fparam(q.Get("offset"), 0, 0, 1e7)), int(fparam(q.Get("limit"), 50, 1, 500)))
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
	base, err := planCache.getTTL(fmt.Sprintf("%p/%p", s, t), 30*time.Minute, func() (*planBase, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 60*time.Second)
		defer cancel()
		return s.loadPlanBase(ctx, t), nil
	})
	if err != nil {
		return nil, err
	}
	// The limits in place (vCenter disks, arrays) from the QoS list.
	all, _ := qosCache.getTTL(fmt.Sprintf("%p/%p", s, t), 5*time.Minute, func() (*qosAll, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 45*time.Second)
		defer cancel()
		return s.loadQoS(ctx, t), nil
	})
	q := r.URL.Query()
	cfg := planCfg{
		tiers:    int(fparam(q.Get("tiers"), 4, 1, 8)),
		headroom: fparam(q.Get("headroom"), 1.5, 1, 4),
		fill:     fparam(q.Get("fill"), 0.8, 0.3, 1),
		days:     int(fparam(q.Get("days"), 30, 3, planMaxDays)),
		io32k:    q.Get("io") == "32k",
		tier1Min: fparam(q.Get("tier1"), 1000, 0, 1e6),
	}
	for _, x := range strings.Split(q.Get("limits"), ",") {
		if f, err := strconv.ParseFloat(strings.TrimSpace(x), 64); err == nil && f > 0 {
			cfg.limits = append(cfg.limits, f)
		}
	}
	var vcSite map[string]string
	if site != "" {
		vcSite = t.SiteMap(r.Context(), topology.SiteVCenter)
	}
	sc := planScope{vc: q.Get("vc"), cluster: q.Get("cluster"), system: q.Get("system"), site: site, vcSite: vcSite}
	// The analysis of 36k VMs takes about a second: keep each answer (per
	// settings and scope) for 5 minutes. Paging, sorting and search cut a copy.
	key := fmt.Sprintf("%p/%p/%p/%p/%+v/%s|%s|%s|%s", s, t, base, all, cfg, sc.vc, sc.cluster, sc.system, sc.site)
	resp, err := planAnswerCache.getTTL(key, 5*time.Minute, func() (*QoSPlanResp, error) {
		return planAnswer(base, all, cfg, sc), nil
	})
	if err != nil {
		return nil, err
	}
	cp := *resp
	return &cp, nil
}

// planAnswerCache holds whole plan answers; callers copy before cutting.
var planAnswerCache = func() *cache[*QoSPlanResp] {
	c := &cache[*QoSPlanResp]{}
	c.setMax(32)
	return c
}()

type planCfg struct {
	tiers          int
	headroom, fill float64
	days           int
	io32k          bool
	tier1Min       float64
	limits         []float64
}

type planScope struct {
	vc, cluster, system, site string
	vcSite                    map[string]string
}

// loadPlanBase reads 30 days of day highs for every VM: two peak reads (or
// two average reads), two throughput reads, one point per day.
func (s *Server) loadPlanBase(ctx context.Context, t *topology.Snapshot) *planBase {
	end := evalAt(ctx).Truncate(time.Hour)
	start := end.Add(-time.Duration(planMaxDays-1) * 24 * time.Hour)
	b := &planBase{days: planMaxDays, end: end}
	read := func(metric string) map[string][]float64 {
		// max_over_time(...[1d]) at one point a day: the highest sample of each day.
		ser, err := s.Metrics.QueryRange(ctx, "max by (vc, vm) (max_over_time("+metric+"[1d]))", start, end, 24*time.Hour)
		out := map[string][]float64{}
		if err != nil {
			b.errs = append(b.errs, metric+": "+err.Error())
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
	var rp, wp, ra, wa, rk, wk, rka, wka map[string][]float64
	parallel(
		func() { rp = read("sanset_vm_read_iops_peak") },
		func() { wp = read("sanset_vm_write_iops_peak") },
		func() { ra = read("sanset_vm_read_iops") },
		func() { wa = read("sanset_vm_write_iops") },
		func() { rk = read("sanset_vm_read_kbps_peak") },
		func() { wk = read("sanset_vm_write_kbps_peak") },
		func() { rka = read("sanset_vm_read_kbps") },
		func() { wka = read("sanset_vm_write_kbps") },
	)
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
		} else if io := sum(ra[k], wa[k]); io != nil {
			v.IO, v.KB, v.Avg = io, sum(rka[k], wka[k]), true
		} else {
			continue // no numbers: not in the plan
		}
		if v.KB == nil {
			v.KB = make([]float64, len(v.IO))
		}
		b.vms = append(b.vms, v)
	}
	return b
}

// planResult is one VM's analysis.
type planResult struct {
	vm                     *planVM
	vals, kbs              []float64 // the window's day highs (NaN kept)
	need, needKB, typ, max float64
	from                   int // index in vals the need counts from
	idle                   bool
	outliers, days         int
	shift                  string
	shiftUp                bool
	peakDays               int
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
	half := 1 + (x-1)/2
	best := -1.0
	for j := 2; j <= len(idx)-minDays; j++ {
		bv, av := []float64{}, []float64{}
		for _, i := range idx[:j] {
			bv = append(bv, vals[i])
		}
		for _, i := range idx[j:] {
			av = append(av, vals[i])
		}
		b, a := math.Max(medianF(bv), 1), math.Max(medianF(av), 1)
		if math.Max(a, b) < 100 {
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
	r := planResult{vm: v, vals: make([]float64, n-from), kbs: make([]float64, n-from)}
	for i := from; i < n; i++ {
		io := v.IO[i]
		kb := v.KB[i]
		if cfg.io32k && !math.IsNaN(io) && !math.IsNaN(kb) {
			io = math.Max(io, kb/32)
		}
		r.vals[i-from], r.kbs[i-from] = io, kb
	}
	if k, b, a, ok := findShift(r.vals); ok {
		r.shiftUp = a > b
		day := end.Add(-time.Duration(len(r.vals)-1-k) * 24 * time.Hour)
		word := "down"
		if r.shiftUp {
			word = "up"
			r.from = k // the need counts from the change on (a drop keeps the old days: they may come back)
		}
		r.shift = fmt.Sprintf("%s %.1fx since %s: %s to %s IOPS", word, math.Max(a/b, b/a), day.Format("2 Jan"), humanNum(b), humanNum(a))
	}
	var peaks, kbs []float64
	for i := r.from; i < len(r.vals); i++ {
		if !math.IsNaN(r.vals[i]) {
			peaks = append(peaks, r.vals[i])
			kbs = append(kbs, nanZero(r.kbs[i]))
		}
	}
	all := []float64{}
	for _, x := range r.vals {
		if !math.IsNaN(x) {
			all = append(all, x)
			r.max = math.Max(r.max, x)
		}
	}
	r.days = len(all)
	top, out := normalTop(peaks)
	topKB, _ := normalTop(kbs)
	r.outliers = out
	r.need, r.needKB = top*cfg.headroom, topKB*cfg.headroom
	r.typ = medianF(peaks)
	r.idle = r.need < 50 && r.needKB/1024 < 1
	for _, x := range all {
		if x >= 2*r.typ && x >= 500 {
			r.peakDays++
		}
	}
	return r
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
		Notes: []string{}, Errors: b.errs, Days: cfg.days, Since: b.end.Add(-time.Duration(cfg.days-1) * 24 * time.Hour),
		Settings: map[string]float64{"tiers": float64(cfg.tiers), "headroom": cfg.headroom, "fill": cfg.fill, "days": float64(cfg.days), "tier1": cfg.tier1Min}}
	if out.Errors == nil {
		out.Errors = []string{}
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
		res = append(res, analyzeVM(v, cfg, b.end))
	}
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
			Tier: tier, Limit: lim, Idle: r.idle, Days: r.days, OutlierDays: r.outliers, Shift: r.shift, ShiftUp: r.shiftUp, Peaks: r.peakDays,
			VCLimit: vcLim[k], ArrayLimit: arrLim[k], ArrayLimitOn: arrOn[k], Avg: v.Avg, Href: objLinkVM(v.VC, v.Name), Looks: []string{}}
		if v.Avg {
			avgVMs++
		}
		for _, x := range r.vals {
			row.Days30 = append(row.Days30, math.Round(nanZero(x)))
		}
		// Days over the limit (from the level change on).
		var overPeaks []float64
		if lim > 0 {
			for i := r.from; i < len(r.vals); i++ {
				if !math.IsNaN(r.vals[i]) && r.vals[i] > lim {
					row.DaysOver++
					overPeaks = append(overPeaks, r.vals[i])
				}
			}
		}
		used := max(len(r.vals)-r.from, 1)
		if !r.idle && row.DaysOver >= 2 && float64(row.DaysOver) >= 0.3*float64(used) {
			row.Check = fmt.Sprintf("Over its limit on %d of %d days", row.DaysOver, used)
			sort.Float64s(overPeaks)
			want := pctlF(overPeaks, 75)
			for i, l := range limits {
				if l >= want {
					if i+1 != tier {
						row.Suggest = i + 1
					}
					break
				}
			}
			row.Looks = append(row.Looks, "over")
		}
		if tier == 0 {
			row.Looks = append(row.Looks, "notier")
		}
		if r.shift != "" {
			row.Looks = append(row.Looks, "shift")
		}
		if r.peakDays > 0 && !r.idle {
			row.Looks = append(row.Looks, "peak")
		}
		if row.VCLimit > 0 && row.VCLimit < r.need/cfg.headroom {
			row.Looks = append(row.Looks, "tight")
		}
		if r.days < 7 {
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
	var p []string
	switch {
	case r.idle:
		p = append(p, fmt.Sprintf("Almost idle (needs %s IOPS): left out of the tier maths, put in tier 1.", humanNum(r.need)))
	default:
		s := fmt.Sprintf("Needs %s IOPS (its highest normal day, %s, + %.0f%%).", humanNum(r.need), humanNum(r.need/cfg.headroom), 100*(cfg.headroom-1))
		if r.outliers == 1 {
			s += " One unusual day left out."
		} else if r.outliers > 1 {
			s += fmt.Sprintf(" %d unusual days left out.", r.outliers)
		}
		p = append(p, s)
	}
	if r.shift != "" {
		s := "Its load went " + r.shift + "."
		if r.shiftUp {
			s += " The need counts from then; worth a word with the owner."
		}
		p = append(p, s)
	}
	if row.Check != "" {
		s := row.Check + ": check its tier"
		if row.Suggest > 0 {
			s += fmt.Sprintf(" (tier %d fits better)", row.Suggest)
		}
		p = append(p, s+".")
	}
	if r.peakDays > 0 && !r.idle {
		p = append(p, fmt.Sprintf("%d day%s with a peak over twice its usual day high (%s IOPS).", r.peakDays, plural(r.peakDays), humanNum(r.typ)))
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
	if r.days < 7 {
		p = append(p, fmt.Sprintf("Based on %d days only.", r.days))
	}
	if row.Avg {
		p = append(p, "From 5-minute averages (no 20-second peaks).")
	}
	return strings.Join(p, " ")
}

// listCut filters, sorts and pages the VM rows.
func (o *QoSPlanResp) listCut(look, tier, text, by string, desc bool, offset, limit int) {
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
				w += map[string]float64{"tight": 1e6, "over": 1e5, "notier": 1e4, "shift": 1e3, "peak": 1e2, "thin": 1}[l]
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

// writePlanCSV writes every VM in scope with its tier (the planner's _vms.csv).
func writePlanCSV(w http.ResponseWriter, o *QoSPlanResp) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="sanset-qos-tiers.csv"`)
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"vcenter", "vm", "cluster", "storage", "typical_day_high_iops", "max_day_high_iops", "need_iops", "need_mbs", "tier", "tier_limit_iops",
		"idle", "days_over_limit", "days_with_data", "level_change", "check", "suggested_tier", "vcenter_disk_limit_iops", "array_limit_iops", "array_limit_on", "verdict"})
	for _, v := range o.VMs {
		f := func(x float64) string { return strconv.FormatFloat(math.Round(x), 'f', -1, 64) }
		sug := ""
		if v.Suggest > 0 {
			sug = strconv.Itoa(v.Suggest)
		}
		_ = cw.Write([]string{v.VC, v.Name, v.Cluster, strings.Join(v.Systems, " "), f(v.Typical), f(v.Max), f(v.Need), strconv.FormatFloat(v.NeedMBs, 'f', 1, 64),
			strconv.Itoa(v.Tier), f(v.Limit), strconv.FormatBool(v.Idle), strconv.Itoa(v.DaysOver), strconv.Itoa(v.Days), v.Shift, v.Check, sug,
			f(v.VCLimit), f(v.ArrayLimit), v.ArrayLimitOn, v.Why})
	}
	cw.Flush()
}
