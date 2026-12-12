package demo

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/jsyield"
	"github.com/peleg2312/sanset/internal/metrics"
)

// Source is one configured source the fake pull metrics report for.
type Source struct{ Type, Name string }

// Metrics is a fake VictoriaMetrics query_range endpoint for the estate. It
// understands only what it needs to: the metric name, label matchers, and a
// [28d] window or a median meaning "the normal". Aggregations are ignored; each
// generated series already carries the labels the API groups by.
type Metrics struct {
	E       *Estate
	Sources []Source
	Now     func() time.Time
	// Incident is when the hot spots started (default: 50 minutes ago).
	Incident time.Time
	// AriaDown, when set, is when Aria stopped answering: VM series have no
	// samples after it and Aria's last success stays there.
	AriaDown time.Time
	// Down: sources (by name) that stopped answering at that time: their
	// series (Aria VMs by vCenter, Unisphere arrays) have no samples after
	// it and their last success stays there.
	Down map[string]time.Time
	// NoBaselines: no stored baselines (sanset_baseline_write_latency_ms),
	// as before the collector's first insights run.
	NoBaselines bool

	ariaOnce sync.Once
	ariaVC   map[string]string // vCenter -> Aria source

	gbOnce sync.Once
	gb     map[string]float64

	pfVolsOnce sync.Once
	pfVolsBy   map[string][]PFVolInfo // system/pool -> its OpenShift volumes (pfVolsOf)

	pcOnce    sync.Once
	pcMembers map[string][]PortInfo // switch/port-channel -> its member ports (pcMembersOf)

	vmLoadOnce sync.Once
	devVMs     map[string][]vmShare // array/device -> the VMs on it (vmLoad.go)
	groupVMs   map[string][]vmShare // array/storage group -> the VMs on its devices
	sumMu      sync.Mutex
	sumMemo    map[sumKey]float64 // groupVMIOPS' sums of VMs that never rise, per group and time (vmload.go)

	hostOnce sync.Once
	hostVMs  map[string][]VMInfo // vc/host -> its VMs on FC (vmload.go)
	flowHBA  map[string]hbaRef   // initiator FCID -> its HBA
}

type gen struct {
	labels  map[string]string
	f       func(t float64) float64
	counter bool // f is a rate per second; increase() over a window multiplies it
}

var (
	reName     = regexp.MustCompile(`\b(sanset_[a-z0-9_]+|volume_[a-z_]+|lun_[a-z_]+|namespace_[a-z_]+|qos_detail_[a-z_]+|qos_policy_[a-z_]+|qos_workload_[a-z_]+|headroom_[a-z_]+|fcp_[a-z_]+|snapmirror_[a-z_]+|aggr_[a-z_]+|node_labels|ems_events)`)
	reUnescape = regexp.MustCompile(`\\(.)`)
	reMatcher  = regexp.MustCompile(`(\w+)\s*(=~|!~|!=|=)\s*"((?:[^"\\]|\\.)*)"`)
	reWindow   = regexp.MustCompile(`\[(\d+)([smhd])`)
	reSumSteps = regexp.MustCompile(`\[(\d+)([hd]):15m\]`)
)

// windowOf is the first range in a query, in seconds ("[15m]" -> 900).
func windowOf(q string) float64 {
	m := reWindow.FindStringSubmatch(q)
	if m == nil {
		return 0
	}
	n, _ := strconv.ParseFloat(m[1], 64)
	return n * map[string]float64{"s": 1, "m": 60, "h": 3600, "d": 86400}[m[2]]
}

func (m *Metrics) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasSuffix(r.URL.Path, "/api/v1/query_range") {
		http.NotFound(w, r)
		return
	}
	q := r.FormValue("query")
	start, _ := strconv.ParseFloat(r.FormValue("start"), 64)
	end, _ := strconv.ParseFloat(r.FormValue("end"), 64)
	step, err := time.ParseDuration(r.FormValue("step"))
	if err != nil || step <= 0 {
		step = time.Minute
	}
	type result struct {
		Metric map[string]string `json:"metric"`
		Values [][2]any          `json:"values"`
	}
	out := []result{}
	for _, x := range m.query(q, start, end, step) {
		res := result{Metric: x.Labels, Values: make([][2]any, len(x.Points))}
		for i, p := range x.Points {
			res.Values[i] = [2]any{p[0], strconv.FormatFloat(p[1], 'f', 4, 64)}
		}
		out = append(out, res)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "matrix", "result": out}})
}

// QueryRange answers a range query in process, the same series ServeHTTP
// sends, without the JSON round trip (metrics.VMClient.Direct): the browser
// demo runs on one thread, where encoding and decoding megabytes of JSON per
// estate-wide query was most of the wait.
func (m *Metrics) QueryRange(_ context.Context, q string, start, end time.Time, step time.Duration) ([]metrics.Series, error) {
	if step <= 0 {
		step = time.Minute
	}
	ser := m.query(q, float64(start.Unix()), float64(end.Unix()), step)
	for _, x := range ser {
		for i := range x.Points {
			// The same 4 decimals the JSON answer carries.
			x.Points[i][1] = round4(x.Points[i][1])
		}
	}
	return ser, nil
}

// round4 is v at the 4 decimals of the JSON answer: the same number as
// strconv.ParseFloat(strconv.FormatFloat(v, 'f', 4, 64)), without the text
// (the browser demo spent a fifth of its QoS plan formatting numbers). The
// product v*1e4 is exact to well under 0.001 below 1e8, so only a value
// within 0.001 of a half step (or a huge one) takes the text way.
func round4(v float64) float64 {
	if x := v * 1e4; math.Abs(v) < 1e8 {
		n := math.Round(x)
		if f := math.Abs(x - math.Trunc(x)); math.Abs(f-0.5) > 1e-3 {
			if n == 0 {
				return math.Copysign(0, v) // "-0.0000" parses to -0
			}
			return n / 1e4
		}
	}
	r, _ := strconv.ParseFloat(strconv.FormatFloat(v, 'f', 4, 64), 64)
	return r
}

var reMinOffset = regexp.MustCompile(` offset (\d+)s\b`)

// query is the answer to one range query. A query wrapped whole in sum(...)
// or max(...) is answered as one series, as VictoriaMetrics answers it: the
// matching series folded per time (each point at the 4 decimals the answer
// carries first, so the fold is what a caller adding up the series got).
// Before, every matching series went out (10 MB of JSON for the sum of an
// aggregate's 1,100 volumes) and the API folded them.
func (m *Metrics) query(q string, start, end float64, step time.Duration) []metrics.Series {
	ser := m.queryRaw(q, start, end, step)
	op := outerAgg(q)
	if op == "" || len(ser) == 0 || (op == "max" && len(ser) == 1) {
		return ser
	}
	by := map[float64]float64{}
	for _, x := range ser {
		for _, p := range x.Points {
			v := round4(p[1])
			if math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			if old, ok := by[p[0]]; !ok {
				by[p[0]] = v
			} else if op == "sum" {
				by[p[0]] = old + v
			} else if v > old {
				by[p[0]] = v
			}
		}
	}
	out := metrics.Series{Labels: map[string]string{}, Points: make([][2]float64, 0, len(by))}
	for t, v := range by {
		out.Points = append(out.Points, [2]float64{t, v})
	}
	sort.Slice(out.Points, func(i, j int) bool { return out.Points[i][0] < out.Points[j][0] })
	return []metrics.Series{out}
}

// outerAgg is "sum" or "max" when q is one sum(...) or max(...) around all of it.
func outerAgg(q string) string {
	var op string
	switch {
	case strings.HasPrefix(q, "sum("):
		op = "sum"
	case strings.HasPrefix(q, "max("):
		op = "max"
	default:
		return ""
	}
	depth := 0
	for i := 3; i < len(q); i++ {
		switch q[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				if i != len(q)-1 {
					return ""
				}
				return op
			}
		case '"': // a quoted label value may hold parentheses
			for i++; i < len(q) && q[i] != '"'; i++ {
				if q[i] == '\\' {
					i++
				}
			}
		}
	}
	return ""
}

func (m *Metrics) queryRaw(q string, start, end float64, step time.Duration) []metrics.Series {
	if lat, rate, ok := weightedParts(q); ok {
		return m.weighted(lat, rate, start, end, step) // a rate-weighted latency (weighted.go)
	}
	// [28d], or any median: the normal (the noisy-neighbour page asks for a 7-day one).
	normal := strings.Contains(q, "[28d]") || strings.Contains(q, "quantile_over_time(0.5")
	// "max_over_time(...[24h])" or a "[24h:15m]" subquery: the worst point of the last day.
	peak := strings.Contains(q, "max_over_time(") && strings.Contains(q, "[24h")
	win := windowOf(q)
	// sum_over_time(...[24h:15m]) of a 15-minute increase: the steps add up.
	steps := 1.0
	if m := reSumSteps.FindStringSubmatch(q); m != nil && strings.Contains(q, "sum_over_time(") {
		n, _ := strconv.ParseFloat(m[1], 64)
		steps = n * map[string]float64{"h": 3600, "d": 86400}[m[2]] / 900
	}
	if ser, ok := m.periodHours(q, start, end, step.Seconds()); ok {
		return ser // the weekly and monthly report's slow hours (reportperiod.go)
	}
	out := []metrics.Series{}
	if rolloutQuery(q) {
		return out
	}
	if ser, ok := m.naHealthSeries(q, start, end, step); ok {
		return ser // NetApp disks, aggregate and RAID state, takeover load, volumes that fill (netapp_health.go)
	}
	if ser, ok := m.takeoverSeries(q, start, end, step); ok {
		return ser // an unplanned ONTAP takeover (defchange.go)
	}
	if ser, ok := m.arraysSeries(q, start, end, step); ok {
		return ser // the diagnosis' HA state read (cases_arrays.go)
	}
	name := reName.FindString(q)
	if name == "" {
		name = naDeepName(q) // node_cpu_*, wafl_* (cases_ontap_deep.go)
	}
	if name == "" {
		name = gdDataName(q) // disk_*, fc_lif_labels (gddata.go)
	}
	if ser, ok := m.slowDrainHistory(name, q, start, end, step); ok {
		return ser // slow-drain protection's 30-day reads (slowdrain.go)
	}
	// "max_over_time(lun_read_ops[5m])": Harvest's samples are finer than 5 minutes, so the
	// highest in a short window sits above its average (loadmax.go); the 5-minute sources stay equal.
	burst := !peak && strings.Contains(q, "max_over_time(") && strings.HasPrefix(name, "lun_") && windowOf(q) <= 2400 &&
		(strings.HasSuffix(name, "_ops") || strings.HasSuffix(name, "_data"))
	ariaGone := !m.AriaDown.IsZero() && strings.HasPrefix(name, "sanset_vm_")
	var ms [][]string
	i := strings.Index(q, name+"{")
	if i >= 0 {
		i += len(name) + 1
	} else if i = strings.Index(q, "{__name__"); i >= 0 { // {__name__=~"a|b",label=...}
		i++
	}
	if i >= 0 {
		sel := q[i:]
		if j := strings.Index(sel, "}"); j >= 0 {
			if k := strings.Index(sel[:j], " or "); k >= 0 { // {a="x" or b="x"}: the first alternative is the demo's label set
				j = k
			}
			for _, m := range reMatcher.FindAllStringSubmatch(sel[:j], -1) {
				if m[1] != "__name__" {
					ms = append(ms, m)
				}
			}
		}
	}
	cms := compile(ms)
	// "offset 29d": what was there a month ago; objects made since have nothing.
	old := strings.Contains(q, " offset ")
	// "offset 86400s": the same hours on an earlier day ("usual at this hour",
	// internal/api/usual.go): the made-up numbers of that time.
	shift := 0.0
	if m := reMinOffset.FindStringSubmatch(q); m != nil {
		n, _ := strconv.ParseFloat(m[1], 64)
		shift = n
		old = false
	}
	wk := weekly(q) && !normal // the decay report's [1w] windows (decay.go)
	// "max_over_time(<latency>[4h])": the highest latency in the window, not the
	// value at its end, so a 4-hour heatmap cell sees the 01:00-04:00 backup
	// window whatever hour the cells end at (heatpatterns.go reads those cells).
	// Latency only, windows of 1 hour to under a day; checked every 30 minutes.
	winMax := !peak && !normal && !burst && strings.Contains(q, "max_over_time(") && win >= 3600 && win < 86400 &&
		(strings.Contains(name, "latency") || strings.Contains(name, "response_time"))
	// The VM chart's CPU "worst 5 min" (api/arrayview.go vmMax5Series): the
	// highest 5-minute average in each step of one VM's chart, not the value
	// at the step's end.
	cpuMax := !peak && !normal && !burst && !winMax && strings.Contains(q, "max_over_time(") && win > 300 && win < 86400 &&
		strings.HasPrefix(name, "sanset_vm_cpu_") && vmNames(q) != nil
	nPts := 1
	if step > 0 {
		nPts = int((end-start)/step.Seconds()) + 1
	}
	for n, g := range m.series(name, q) {
		if n%256 == 255 {
			jsyield.Maybe() // the browser demo's one thread
		}
		if !match(g.labels, cms) || old && m.E.young(g.labels) {
			continue
		}
		cut, gone := m.downAt(name, g.labels)
		res := metrics.Series{Labels: g.labels, Points: make([][2]float64, 0, min(nPts, 4096))}
		val := func(t float64) float64 {
			v := g.f(t)
			v *= m.decayFactor(name, g.labels, t)     // slow decay: the past was better (decay.go)
			v *= m.defchangeFactor(name, g.labels, t) // a definition change at an upgrade (defchange.go)
			if g.counter {
				v *= win * steps
			}
			return v
		}
		for t := start; t <= end+0.5; t += step.Seconds() {
			if ariaGone && !normal && m.directOf(g.labels["vc"]) == "" && t-math.Max(win, 300) >= float64(m.AriaDown.Unix()) {
				continue // nothing in the window since Aria went down
			}
			if gone && !normal && t-math.Max(win, 300) >= float64(cut.Unix()) {
				continue // nothing in the window since its source went down
			}
			v := val(t - shift)
			if wk {
				v = weeklyVal(func(x float64) float64 {
					return g.f(x) * m.decayFactor(name, g.labels, x) * m.defchangeFactor(name, g.labels, x)
				}, t, g.counter)
			}
			switch {
			case normal:
				v = val(-1)
			case burst:
				v *= 1.15 + 3*(wobble(g.labels["lun"]+g.labels["volume"]+name+"b", t)-0.83)
			case cpuMax:
				for x := t - 300; x > t-win; x -= 300 {
					v = math.Max(v, val(x-shift))
				}
			case winMax:
				v = math.NaN()
				for x := t - 1; x > t-win; x -= 1800 {
					if y := val(x - shift); math.IsNaN(v) || y > v {
						v = y
					}
				}
			case peak:
				// Hourly, not every 15 minutes: the made-up waves are hours long,
				// and the daily report asks this for every VM (a quarter of the work).
				for tt := t - 86400; tt <= t; tt += 3600 {
					v = math.Max(v, val(tt))
				}
			}
			if math.IsNaN(v) {
				continue
			}
			res.Points = append(res.Points, [2]float64{t, v})
		}
		if len(res.Points) > 0 {
			out = append(out, res)
		}
	}
	return out
}

type matcher struct {
	label, op, val string
	re             *regexp.Regexp
	set            map[string]bool // plain alternations of literals, the common case
}

func compile(ms [][]string) []matcher {
	var out []matcher
	for _, m := range ms {
		pat, _ := strconv.Unquote(`"` + m[3] + `"`)
		x := matcher{label: m[1], op: m[2], val: pat}
		if m[2] == "=~" || m[2] == "!~" {
			x.set = map[string]bool{}
			for _, alt := range strings.Split(pat, "|") {
				lit := strings.ReplaceAll(alt, `\`, "")
				if regexp.QuoteMeta(lit) != alt {
					x.set = nil
					break
				}
				x.set[lit] = true
			}
			if x.set == nil {
				x.re = regexp.MustCompile("^(?:" + pat + ")$")
			}
		}
		out = append(out, x)
	}
	return out
}

func match(l map[string]string, ms []matcher) bool {
	for _, m := range ms {
		v := l[m.label]
		switch m.op {
		case "=":
			if v != m.val {
				return false
			}
		case "!=":
			if v == m.val {
				return false
			}
		default:
			ok := m.set[v]
			if m.set == nil {
				ok = m.re.MatchString(v)
			}
			if ok != (m.op == "=~") {
				return false
			}
		}
	}
	return true
}

func (m *Metrics) now() float64 {
	if m.Now != nil {
		return float64(m.Now().Unix())
	}
	return wall()
}

// ramp is 0 before the incident and climbs to 1 over 6 minutes after it.
func (m *Metrics) ramp(t float64) float64 {
	inc := m.Incident
	if inc.IsZero() {
		inc = time.Unix(int64(m.now()), 0).Add(-50 * time.Minute)
	}
	d := t - float64(inc.Unix())
	if t < 0 || d <= 0 {
		return 0
	}
	return math.Min(1, d/360)
}

// wobble is a stable slow wave plus noise for a key, around 1.
func wobble(key string, t float64) float64 { return wobbleH(fnvAdd(fnvOffset32, key), t) }

// wobbleH is wobble from the key's hash (h32(key)).
func wobbleH(h uint32, t float64) float64 {
	ph := float64(h%10000) / 10000 * 6.28 // frac(key)
	t = st(t)
	n := float64(fnvAddInt(h, int64(t/300))%10000) / 10000 // frac(key + "<5-minute step>")
	return 1 + 0.12*math.Sin(t/5400+ph) + 0.1*(n-0.5)
}

// weekShape is the routine week of a storage estate: busy on working days,
// quietest at night and on Sunday (local time), between 0.7 and 1.15, so
// the change page has quiet windows to suggest. 1 for the normal (t < 0).
func weekShape(t float64) float64 {
	if t < 0 {
		return 1
	}
	tt := localAt(t)
	h := float64(tt.Hour()) + float64(tt.Minute())/60
	// Piecewise and continuous: a step (0.9 -> 0.78 at 20:00) read as a
	// sudden drop in every group's IOPS, and the contention checks then
	// called the evening incident self-inflicted.
	var v float64
	switch {
	case h >= 7 && h < 20:
		v = 0.9 + 0.25*math.Sin((h-7)/13*math.Pi)
	case h >= 20 && h < 22:
		v = 0.9 - 0.12*(h-20)/2
	case h >= 2 && h < 3:
		v = 0.78 - 0.08*(h-2)
	case h >= 3 && h < 5:
		v = 0.7
	case h >= 5 && h < 7:
		v = 0.7 + 0.2*(h-5)/2
	default:
		v = 0.78
	}
	if wd := tt.Weekday(); wd == time.Saturday || wd == time.Sunday {
		v = 0.7 + (v-0.7)*0.4
	}
	return v
}

// pattern adds the routine daily shapes (local hour of day).
func pattern(p string, t float64) float64 {
	if t < 0 {
		return 0
	}
	tt := localAt(t)
	h := float64(tt.Hour()) + float64(tt.Minute())/60
	switch p {
	case "backup":
		if h >= 1 && h < 4 {
			return 5
		}
		return 0.8
	case "boot":
		if h >= 7.5 && h < 9 {
			return 6
		}
	case "day":
		if h >= 8 && h < 18 {
			return 1.5 * math.Sin((h-8)/10*math.Pi)
		}
	}
	return 0
}

// reVMNames finds a vm="a" or vm=~"a|b|c" matcher of plain names.
var reVMNames = regexp.MustCompile(`\bvm(=|=~)"([A-Za-z0-9_.\-|]+)"`)

// vmNames is the VM names a query is limited to, or nil when it is not.
// Generating all 36,000 VMs' series to keep one cost seconds per VM page
// in the browser demo; the matchers still filter as before.
func vmNames(q string) map[string]bool {
	m := reVMNames.FindStringSubmatch(q)
	if m == nil {
		return nil
	}
	out := map[string]bool{}
	for _, n := range strings.Split(m[2], "|") {
		if n == "" {
			return nil // matches the empty name too: not a plain list
		}
		out[n] = true
	}
	return out
}

func (m *Metrics) series(name, q string) []gen {
	e := m.E
	var out []gen
	only := vmNames(q) // a query about named VMs: make only theirs (the VM page)
	vm := func(f func(v VMInfo, t float64) float64) []gen {
		for _, v := range e.VMs {
			if only != nil && !only[v.Name] {
				continue
			}
			v := v
			f := m.pmaxDeepVM(name, v, f) // a read-miss VM: writes normal, reads slow (cases_pmax_deep.go)
			f = m.migVM(name, v, f)       // slower since its move (migration.go)
			out = append(out, gen{labels: map[string]string{"vm": v.Name, "vc": v.VC, "instance": m.sourceOf(v.VC)}, f: func(t float64) float64 { return f(v, t) }})
		}
		return out
	}
	if g, ok := m.ocpNodeSeries(name); ok { // OpenShift node-side await (cases_ocp.go)
		return g
	}
	if g, ok := m.vmConfSeries(name, q); ok { // VM configuration from vCenter (cases_vmconf.go)
		return g
	}
	if g, ok := m.dellGapSeries(name, q); ok { // alerts, SRP efficiency, PowerFlex provisioned, SL compliance (dellgaps.go)
		return g
	}
	if g, ok := m.ontapDeepSeries(name, q); ok { // inside the ONTAP node (cases_ontap_deep.go)
		return g
	}
	if g, ok := m.securitySeries(name, q); ok {
		return g
	}
	if g, ok := m.ucsSeries(name, q); ok { // UCS fabric interconnects (fi.go)
		return g
	}
	if g, ok := m.gdDataSeries(name, q); ok { // game-day package D: host CPU, peer DQLEN, per-disk busy (gddata.go)
		return g
	}
	if g, ok := m.esxSeries(name, q); ok { // ESXi hosts from Aria (esxhosts.go)
		return g
	}
	if g, ok := m.pmaxDeepSeries(name); ok { // PowerMax inside the array (cases_pmax_deep.go)
		return g
	}
	if g, ok := m.qosSeries(name, q); ok { // QoS page limits (qos.go)
		return g
	}
	if g, ok := m.dellObjSeries(name); ok { // PowerMax object pages (objdell.go)
		return g
	}
	if g, ok := m.fpinSeries(name); ok { // FPIN notices from the arrays (fpin.go)
		return g
	}
	if g, ok := m.telemetrySeries(name); ok { // PowerMax 10.5 telemetry intake (telemetry.go)
		return g
	}
	switch name {
	case "sanset_baseline_write_latency_ms":
		return m.baselines()
	case "sanset_normal_latency_ms", "sanset_normal_latency_std_ms":
		return m.normals(name == "sanset_normal_latency_std_ms", q)
	case "sanset_pvc_used_bytes", "sanset_pvc_capacity_bytes":
		return m.pvcStats(name)
	case "sanset_aria_vcenter_vms":
		m.ariaOnce.Do(m.mapAria)
		n := map[string]float64{}
		for _, v := range e.VMs {
			n[v.VC]++
		}
		for vc, src := range m.ariaVC {
			c := n[vc]
			out = append(out, gen{labels: map[string]string{"instance": src, "vc": vc}, f: func(float64) float64 { return c }})
		}
		return out
	case "sanset_vm_write_latency_ms":
		return vm(func(v VMInfo, t float64) float64 { return v.Base*wobble(v.Name, t) + v.Hot*m.ramp(t) })
	case "sanset_vm_read_latency_ms":
		return vm(func(v VMInfo, t float64) float64 {
			if v.ReadFlat {
				return 0.7 * v.Base * wobble(v.Name+"r", t)
			}
			return 0.7*v.Base*wobble(v.Name+"r", t) + 0.3*v.Hot*m.ramp(t)
		})
	case "sanset_vm_write_latency_peak_ms":
		return vm(func(v VMInfo, t float64) float64 { return 2.4*v.Base*wobble(v.Name+"p", t) + 1.5*v.Hot*m.ramp(t) })
	case "sanset_vm_write_iops":
		return vm(func(v VMInfo, t float64) float64 {
			// A victim of the incident does not do more I/O (it waits): a rise here
			// made a slowed neighbour VM look like the culprit to "who is hurting".
			return v.IOPS * 0.6 * wobble(v.Name+"w", t) * m.vmRise(v, t)
		})
	case "sanset_vm_read_iops":
		return vm(func(v VMInfo, t float64) float64 { return v.IOPS * 0.4 * wobble(v.Name+"i", t) * m.vmRise(v, t) })
	// Aria's peaks: the worst 20 s sample of each 5 minutes (docs/sources.md, "Peaks"), always above the average.
	case "sanset_vm_read_latency_peak_ms":
		return vm(func(v VMInfo, t float64) float64 {
			avg := 0.7 * v.Base * wobble(v.Name+"r", t)
			if !v.ReadFlat {
				avg += 0.3 * v.Hot * m.ramp(t)
			}
			return avg * (1.6 + 0.8*wobble(v.Name+"rp", t))
		})
	case "sanset_vm_write_iops_peak":
		return vm(func(v VMInfo, t float64) float64 {
			return v.IOPS * 0.6 * wobble(v.Name+"w", t) * (1.5 + 0.6*wobble(v.Name+"wq", t))
		})
	case "sanset_vm_read_iops_peak":
		return vm(func(v VMInfo, t float64) float64 {
			return v.IOPS * 0.4 * wobble(v.Name+"i", t) * (1.5 + 0.6*wobble(v.Name+"iq", t))
		})
	case "sanset_vm_write_kbps_peak", "sanset_vm_read_kbps_peak": // the worst 20 s of the throughput, above its average
		return vm(func(v VMInfo, t float64) float64 {
			if name == "sanset_vm_read_kbps_peak" {
				return v.IOPS * 0.4 * wobble(v.Name+"i", t) * (8 + 24*wobble(v.Name+"rk", t)) * (1.5 + 0.6*wobble(v.Name+"rkq", t))
			}
			return v.IOPS * 0.6 * wobble(v.Name+"w", t) * (8 + 24*wobble(v.Name+"wk", t)) * (1.5 + 0.6*wobble(v.Name+"wkq", t))
		})
	case "sanset_vm_write_kbps", "sanset_vm_read_kbps":
		return vm(func(v VMInfo, t float64) float64 {
			if name == "sanset_vm_read_kbps" {
				return v.IOPS * 0.4 * wobble(v.Name+"i", t) * (8 + 24*wobble(v.Name+"rk", t))
			}
			return v.IOPS * 0.6 * wobble(v.Name+"w", t) * (8 + 24*wobble(v.Name+"wk", t))
		})
	case "sanset_powermax_storage_group_write_response_time", "sanset_powermax_storage_group_host_ios",
		"sanset_powermax_storage_group_host_io_limit_percent_time_exceeded", "sanset_powermax_storage_group_read_response_time",
		"sanset_powermax_storage_group_host_mbs", "sanset_powermax_storage_group_host_reads", "sanset_powermax_storage_group_host_writes":
		for _, g := range e.Groups {
			g := g
			out = append(out, gen{labels: map[string]string{"array": g.Array, "id": g.Name, "instance": "unis01"}, f: func(t float64) float64 {
				ios := pmaxGroupIOS(m, g, t)
				if x, ok := m.pmaxDeepGroup(name, g, t); ok { // a read-miss group (cases_pmax_deep.go)
					return x
				}
				switch name {
				case "sanset_powermax_storage_group_host_ios":
					return ios
				case "sanset_powermax_storage_group_host_mbs":
					kb := 8 + 16*wobble(g.Name+"kb", t)
					if g.IOKB > 0 {
						kb = g.IOKB
					}
					return ios * kb / 1024
				case "sanset_powermax_storage_group_host_reads":
					return ios * 0.6
				case "sanset_powermax_storage_group_host_writes":
					return ios * 0.4
				case "sanset_powermax_storage_group_host_io_limit_percent_time_exceeded":
					return g.IOLimit * m.ramp(t) * wobble(g.Name+"lim", t)
				case "sanset_powermax_storage_group_read_response_time":
					// Reads mostly hit cache, so they run below writes; a slow group slows them too
					// (not when only writes wait: write pending, SRDF/S).
					if g.ReadFlat {
						return 0.6 * g.Base * wobble(g.Name+"r", t)
					}
					return 0.6*g.Base*wobble(g.Name+"r", t) + 0.6*g.Hot*m.ramp(t)
				}
				return g.Base*wobble(g.Name, t) + g.Hot*m.ramp(t) + pattern(g.Pattern, t)
			}})
		}
		m.migWrap(name, q, out, nil) // the migration case (migration.go)
	case "sanset_powermax_device_write_response_time", "sanset_powermax_device_read_response_time",
		"sanset_powermax_device_io_rate", "sanset_powermax_device_host_mbs":
		// Per-device numbers (unisphere.device_metrics): each device runs near
		// its first group's latency, some devices of a slow group well above it,
		// and shares the group's I/O.
		return m.migWrap(name, q, m.deviceSeriesRaw(name), m.migDevGroups()) // the migration case (migration.go)
	case "sanset_powerflex_volume_write_latency_ms", "sanset_powerflex_volume_read_latency_ms", "sanset_powerflex_volume_write_iops", "sanset_powerflex_volume_read_iops",
		"sanset_powerflex_volume_write_bytes_per_second", "sanset_powerflex_volume_read_bytes_per_second":
		for _, v := range e.PFVols {
			v := v
			out = append(out, gen{labels: map[string]string{"system": v.System, "volume": v.Name, "pool": v.Pool, "instance": v.System}, f: func(t float64) float64 {
				switch name {
				case "sanset_powerflex_volume_write_latency_ms":
					return v.Base*wobble(v.Name, t) + v.Hot*m.ramp(t)
				case "sanset_powerflex_volume_read_latency_ms":
					return 0.6*v.Base*wobble(v.Name+"r", t) + 0.5*v.Hot*m.ramp(t)
				case "sanset_powerflex_volume_write_iops":
					return 0.4 * v.IOPS * wobble(v.Name+"w", t)
				case "sanset_powerflex_volume_write_bytes_per_second":
					return 0.4 * v.IOPS * wobble(v.Name+"w", t) * 8192
				case "sanset_powerflex_volume_read_bytes_per_second":
					return 0.6 * v.IOPS * wobble(v.Name+"i", t) * 16384
				}
				return 0.6 * v.IOPS * wobble(v.Name+"i", t)
			}})
		}
		out = append(out, m.platformSeries(name, q)...) // the diagnosis cases' volumes
	case "sanset_powermax_fe_port_percent_busy", "sanset_powermax_fe_director_percent_busy", "sanset_powermax_fe_director_queue_depth_utilization":
		dir := !strings.Contains(name, "fe_port")
		seen := map[string]bool{}
		tunArr, tunDir, tunOK := e.TunerDirector() // the rule tuner's planted director (tuner.go)
		var tunSpikes []TunerSpike
		if tunOK && name == "sanset_powermax_fe_director_percent_busy" {
			tunSpikes = TunerSpikes(time.Unix(int64(m.now()), 0))
		}
		for _, p := range e.FE {
			p := p
			id := p.ID
			if dir {
				id = p.Director
			}
			if seen[p.Array+id] {
				continue
			}
			seen[p.Array+id] = true
			out = append(out, gen{labels: map[string]string{"array": p.Array, "id": id, "instance": "unis01"}, f: func(t float64) float64 {
				busy := math.Min(98, p.Busy*wobble(p.Array+id, t)+p.Hot*m.ramp(t))
				if dir && !(p.Array == tunArr && id == tunDir) { // headroom trends (fetrend.go)
					busy = math.Max(2, busy+m.feGrowth(p.Array, id, t))
				}
				if x, ok := m.pmaxDeepFE(name, p.Array, t); ok { // queues full, director not busy (cases_pmax_deep.go)
					return x
				}
				if v, ok := tunerBusy(tunSpikes, t); ok && dir && p.Array == tunArr && id == tunDir {
					busy = math.Max(busy, v)
				}
				if name == "sanset_powermax_fe_director_queue_depth_utilization" {
					return math.Max(2, busy*busy/110)
				}
				return busy
			}})
		}
	case "sanset_powermax_fe_port_response_time", "sanset_powermax_fe_port_host_mbs":
		seen := map[string]bool{}
		for _, p := range e.FE {
			p := p
			if seen[p.Array+p.ID] {
				continue
			}
			seen[p.Array+p.ID] = true
			out = append(out, gen{labels: map[string]string{"array": p.Array, "id": p.ID, "instance": "unis01"}, f: func(t float64) float64 {
				if name == "sanset_powermax_fe_port_host_mbs" {
					mb := (40 + 160*frac(p.Array+p.ID+"mb")) * wobble(p.Array+p.ID+"mb", t)
					if p.MBSurge > 0 { // portnorms.go
						mb *= 1 + (p.MBSurge-1)*m.ramp(t)
					}
					return mb
				}
				return (0.3+0.3*frac(p.Array+p.ID+"rt"))*wobble(p.Array+p.ID+"rt", t) + p.Hot/10*m.ramp(t)
			}})
		}
	case "sanset_powermax_srp_response_time":
		for _, a := range e.Arrays {
			a := a
			out = append(out, gen{labels: map[string]string{"array": a, "id": "SRP_1", "instance": "unis01"}, f: func(t float64) float64 {
				return (0.5+0.4*frac(a+"srp"))*wobble(a+"srp", t) + e.SRPHot[a]*m.ramp(t)
			}})
		}
	case "sanset_powermax_array_percent_cache_wp":
		for _, a := range e.Arrays {
			a := a
			out = append(out, gen{labels: map[string]string{"array": a, "id": a, "instance": "unis01"}, f: func(t float64) float64 {
				wp := (6 + 14*frac(a+"wp")) * wobble(a+"wp", t)
				if h := e.WPHot[a]; h > 0 {
					wp += (h - wp) * m.rampOf("wp/"+a, t)
				}
				return wp
			}})
		}
	case "sanset_powermax_rdfs_response_time":
		seen := map[string]bool{}
		for _, s := range e.SRDF {
			k := s.Array + "/" + fmt.Sprint(s.Group)
			if s.Mode != "Synchronous" || seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, gen{labels: map[string]string{"array": s.Array, "rdf_group": fmt.Sprint(s.Group), "instance": "unis01"}, f: func(t float64) float64 {
				return (0.4+0.3*frac(k))*wobble(k+"rdfs", t) + e.RDFSHot[k]*m.ramp(t)
			}})
		}
	case "sanset_vm_outstanding_io":
		return vm(func(v VMInfo, t float64) float64 {
			return (1+6*frac(v.Name+"q"))*wobble(v.Name+"q", t) + v.OIO*m.rampOf("oio/"+v.VC+"/"+v.Name, t)
		})
	case "sanset_vm_cpu_ready_pct":
		return vm(func(v VMInfo, t float64) float64 {
			return (0.3+1.5*frac(v.Name+"c"))*wobble(v.Name+"c", t) + v.Ready*m.ramp(t)
		})
	case "sanset_vm_cpu_usage_pct":
		// Percent of the VM's vCPUs; a VM waiting for CPU (Ready) is also a busy one.
		return vm(func(v VMInfo, t float64) float64 {
			return min(100, (6+45*frac(v.Name+"u"))*wobble(v.Name+"u", t)+2.5*v.Ready*m.ramp(t))
		})
	default:
		return m.platformSeries(name, q)
	case "sanset_mds_port_utilization_ratio", "sanset_mds_port_crc_errors_total", "sanset_mds_port_up", "sanset_mds_port_txwait_total",
		"sanset_mds_port_rxwait_total", "sanset_mds_port_tx_credit_zero_total", "sanset_mds_port_credit_loss_total", "sanset_mds_port_timeout_discards_total",
		"sanset_mds_port_rx_bytes_per_second", "sanset_mds_port_tx_bytes_per_second":
		members := m.pcMembersOf()
		for _, p := range e.Ports {
			p := p
			ms := members[p.Switch+"/"+p.Port]
			out = append(out, gen{labels: map[string]string{"instance": p.Switch, "fabric": p.Fabric, "port": p.Port}, counter: strings.HasSuffix(name, "_total"), f: func(t float64) float64 {
				// TxWait above 10% is the demo's slow-drain incident; below it, a port near line rate all day.
				tw := p.TxWait
				if tw >= 0.1 {
					tw *= m.ramp(t)
				}
				switch name {
				case "sanset_mds_port_utilization_ratio":
					if len(ms) > 0 { // a port-channel: its members' bytes over their line rate
						tx, _ := pcBytes(ms, t, m)
						if n := pcUp(ms); n > 0 {
							return tx / (float64(n) * 3.2e9)
						}
						return 0
					}
					return portUtil(p, t, m)
				case "sanset_mds_port_tx_bytes_per_second": // busy % is the busier direction of a 32G port (3.2 GB/s)
					if len(ms) > 0 {
						tx, _ := pcBytes(ms, t, m)
						return tx
					}
					return portBytes(p, t, m, false)
				case "sanset_mds_port_rx_bytes_per_second":
					if len(ms) > 0 {
						_, rx := pcBytes(ms, t, m)
						return rx
					}
					return portBytes(p, t, m, true)
				case "sanset_mds_port_crc_errors_total":
					if t < 0 {
						return 0
					}
					if p.CRCRise > 0 { // growing from none 3 weeks ago (docs/optics.md, Forecast)
						f := math.Max(0, 1-(m.now()-t)/(21*86400))
						return p.CRC/3600 + p.CRCRise*f*f/3600
					}
					return p.CRC / 3600
				case "sanset_mds_port_up":
					switch {
					case strings.Contains(q, "changes(sanset_mds_port_up"):
						return p.Flaps + m.rolloutFlaps(p, t)
					case strings.Contains(q, "sum_over_time(sanset_mds_port_up"):
						return p.DownPolls // count_over_time - sum_over_time: polls seen down
					}
					return b(!p.Down)
				case "sanset_mds_port_txwait_total":
					return tw / 2.5e-6 // ticks of 2.5 µs per second
				case "sanset_mds_port_rxwait_total":
					return p.RxWait * m.ramp(t) / 2.5e-6
				case "sanset_mds_port_tx_credit_zero_total":
					return tw * 400 // transitions per second: none where frames never wait
				case "sanset_mds_port_credit_loss_total":
					return p.CreditLoss / 86400
				case "sanset_mds_port_timeout_discards_total":
					if p.Discards > 0 {
						return p.Discards * m.ramp(t) / 3600
					}
					if tw >= 0.1 {
						return 0.004
					}
				}
				return 0
			}})
		}
	case "sanset_mds_port_link_resets_total", "sanset_mds_port_link_failures_total", "sanset_mds_port_fec_corrected_total",
		"sanset_mds_port_fec_uncorrected_total", "sanset_mds_port_dirl_rate_percent":
		out = append(out, m.linkSeries(name)...) // cases_linkfab.go
	case "sanset_mds_sfp_rx_power_dbm", "sanset_mds_sfp_tx_power_dbm", "sanset_mds_sfp_temperature_celsius",
		"sanset_mds_sfp_rx_power_warn_low_dbm", "sanset_mds_sfp_rx_power_alarm_low_dbm",
		"sanset_mds_sfp_tx_power_warn_low_dbm", "sanset_mds_sfp_tx_power_alarm_low_dbm",
		"sanset_mds_sfp_temperature_warn_high_celsius":
		now := m.now()
		for _, p := range e.Ports {
			p := p
			if p.RxDBm == 0 {
				continue
			}
			k := p.Switch + p.Port
			// Slow wear (docs/optics.md, Forecast): days back, at most 45; t < 0 (a median) is mid-week.
			ago := func(t float64) float64 {
				if t < 0 {
					return 3.5
				}
				return math.Max(0, math.Min(45, (now-t)/86400))
			}
			out = append(out, gen{labels: map[string]string{"instance": p.Switch, "fabric": p.Fabric, "port": p.Port}, f: func(t float64) float64 {
				switch name {
				case "sanset_mds_sfp_rx_power_dbm":
					if p.RxSlope > 0 {
						return p.RxDBm + p.RxSlope*ago(t) + 0.08*(frac(k+strconv.FormatInt(int64(st(t)/3600), 10))-0.5)
					}
					// Steady fall over the week; t < 0 asks for the 7-day median.
					gone := 0.5
					if t >= 0 {
						gone = math.Max(0, math.Min(1, 1-(now-t)/(7*86400)))
					}
					return p.RxDBm - p.RxDrop*gone + 0.08*(frac(k+strconv.FormatInt(int64(st(t)/3600), 10))-0.5)
				case "sanset_mds_sfp_tx_power_dbm":
					if p.TxSlope > 0 {
						return -5.6 + p.TxSlope*ago(t)
					}
					return -1.9 - 0.8*frac(k+"tx")
				case "sanset_mds_sfp_temperature_celsius":
					if p.TempSlope > 0 {
						return 62 - p.TempSlope*ago(t) + 2*pattern("day", t)
					}
					return 31 + 12*frac(k+"temp") + 2*pattern("day", t)
				case "sanset_mds_sfp_temperature_warn_high_celsius":
					return 70
				case "sanset_mds_sfp_rx_power_warn_low_dbm":
					return -11
				case "sanset_mds_sfp_rx_power_alarm_low_dbm":
					return -15
				case "sanset_mds_sfp_tx_power_warn_low_dbm":
					return -7.2
				}
				return -11.2
			}})
		}
	case "sanset_mds_health_value", "sanset_mds_health_check", "sanset_mds_health_detail":
		for _, x := range e.switchHealth(time.Unix(int64(m.now()), 0)) {
			if x.Name != name {
				continue
			}
			l := map[string]string{}
			for _, lb := range x.Labels {
				l[lb.Name] = lb.Value
			}
			v := x.Value
			out = append(out, gen{labels: l, f: func(float64) float64 { return v }})
		}
	case "sanset_powermax_storage_group_allocated_capacity":
		// GB written in each group: 35-85% of what it is given, growing up to
		// 6% of its size a month; backup and the OpenShift groups grow fastest.
		now := m.now()
		for k, prov := range m.groupBytes() {
			k, prov := k, prov
			array, sg, _ := strings.Cut(k, "/")
			fill, grow := 0.35+0.5*frac(k+"fill"), 0.06*frac(k+"grow")
			if strings.HasPrefix(sg, "SG_BACKUP") || strings.HasPrefix(sg, "SG_OCP_PROD") {
				grow = 0.15
			}
			sa, sn := m.surgeGroup()
			hit := array == sa && sg == sn
			out = append(out, gen{labels: map[string]string{"array": array, "id": sg, "instance": "unis01"}, f: func(t float64) float64 {
				f := math.Max(0.02, math.Min(0.98, fill-grow*(now-t)/(30*86400)))
				if hit { // the capacity surge (anomaly.go)
					return (f*prov - surgeBytes*(1-m.surge(t))) / (1 << 30)
				}
				return f * prov / (1 << 30)
			}})
		}
		m.migWrap(name, q, out, nil) // the migration case: the spare group was never written (migration.go)
	case "sanset_powermax_srp_used_bytes", "sanset_powermax_srp_capacity_bytes", "sanset_powermax_srp_subscribed_bytes":
		now := m.now()
		for _, s := range e.SRPs {
			s := s
			out = append(out, gen{labels: map[string]string{"array": s.Array, "srp": s.Name}, f: func(t float64) float64 {
				switch name {
				case "sanset_powermax_srp_capacity_bytes":
					return s.Total
				case "sanset_powermax_srp_subscribed_bytes":
					return s.Subscribed
				}
				used := s.Used - s.PerDay*(now-t)/86400
				if sa, _ := m.surgeGroup(); s.Array == sa {
					used -= surgeBytes * (1 - m.surge(t)) // the capacity surge (anomaly.go)
				}
				return used + capWave(s.Array+s.Name, t, s.Total) // the day's saw tooth (capshape.go)
			}})
		}
	case "ems_events":
		out = append(out, m.emsSeries(q)...)
	case "aggr_space_used", "aggr_space_total":
		// ONTAP aggregates (Harvest): the volumes on each, plus headroom. The
		// first aggregate grows 1% of its size a day, so the forecast has a date.
		now := m.now()
		type ag struct{ cluster, node, aggr string }
		used := map[ag]float64{}
		var keys []ag
		for _, v := range e.NAVols {
			k := ag{v.Cluster, v.Node, v.Aggr}
			if _, ok := used[k]; !ok {
				keys = append(keys, k)
			}
			used[k] += float64(v.Size)
		}
		// The OpenShift clusters' Trident FlexVols (100 GiB each): their aggregates
		// too, or Capacity says Harvest gave no numbers for those clusters.
		for _, n := range e.NANamespaces {
			k := ag{n.Cluster, n.Node(), n.Aggr()}
			if _, ok := used[k]; !ok {
				keys = append(keys, k)
			}
			used[k] += float64(cmp.Or(n.Size, 100<<30))
		}
		for i, k := range keys {
			u, total := used[k], used[k]*(1.4+0.4*frac(k.aggr+k.cluster))
			if f := e.arrAggrFullOf(k.cluster, k.aggr); f > 0 { // the full aggregate case (cases_arrays.go)
				total = u / f
			}
			u, total = naAggrSpaceDemo(k.cluster, k.aggr, u, total) // the overcommitted aggregate (netapp_health.go)
			perDay := 0.001 * total
			if i == 0 {
				perDay = 0.01 * total
			}
			out = append(out, gen{labels: map[string]string{"cluster": k.cluster, "node": k.node, "aggr": k.aggr}, f: func(t float64) float64 {
				if name == "aggr_space_total" {
					return total
				}
				return u - perDay*(now-t)/86400 + capWave(k.cluster+k.aggr, t, total) // the day's saw tooth (capshape.go)
			}})
		}
	case "sanset_mds_flow_read_time_us_total", "sanset_mds_flow_write_time_us_total", "sanset_mds_flow_read_ios_total",
		"sanset_mds_flow_write_ios_total", "sanset_mds_flow_read_dal_us_total", "sanset_mds_flow_write_dal_us_total":
		// The API asks for rates (per second) or, for trends and the 7-day
		// normal, ECT in ms directly: answer what the query asks for.
		ect := strings.Contains(q, "/ 1000")
		base := strings.Contains(q, "[7d]")
		for _, f := range e.Flows {
			f := f
			l := map[string]string{"instance": f.Switch, "fabric": f.Fabric, "side": "initiator", "port": f.Port,
				"vsan": strconv.Itoa(f.VSAN), "initiator": f.Init, "target": f.Tgt}
			out = append(out, gen{labels: l, f: func(t float64) float64 {
				if base {
					t = -1
				}
				arr, fabric := m.flowLatency(f, t)
				if ect {
					return arr + fabric
				}
				ios := m.flowIOPS(f, t) // its HBA's share (vmload.go)
				read := strings.Contains(name, "read")
				if read {
					ios *= 0.6
				} else {
					ios *= 0.4
				}
				switch {
				case strings.HasSuffix(name, "ios_total"):
					return ios
				case strings.Contains(name, "dal"):
					return ios * arr * 0.85 * 1000
				}
				return ios * (arr + fabric) * 1000
			}})
		}
	case "sanset_mds_path_ios_total", "sanset_mds_path_timed_ios_total", "sanset_mds_path_ect_us_total", "sanset_mds_path_dal_us_total",
		"sanset_mds_path_bytes_total", "sanset_mds_path_errors_total", "sanset_mds_path_active_ios", "sanset_mds_path_write_seqs_total",
		"sanset_mds_path_write_host_delay_us_total", "sanset_mds_path_write_array_delay_us_total",
		"sanset_mds_itl_ios_total", "sanset_mds_itl_timed_ios_total", "sanset_mds_itl_ect_us_total", "sanset_mds_itl_dal_us_total":
		out = append(out, m.pathSeries(name)...) // pathlatency.go
	case "sanset_source_last_success_timestamp", "sanset_pull_duration_seconds", "sanset_pull_objects", "sanset_pull_calls",
		"sanset_pull_lag_seconds", "sanset_pull_progress_ratio", "sanset_pull_failures_total", "sanset_source_info":
		for _, s := range m.Sources {
			s := s
			l := map[string]string{"source": s.Type, "instance": s.Name}
			if name == "sanset_source_info" {
				l["version"] = SourceVersion(s.Type, s.Name)
			}
			out = append(out, gen{labels: l, f: func(t float64) float64 { return m.pull(s, name, t) }})
		}
		if name != "sanset_source_info" {
			for _, s := range m.E.feedJobs() { // Harvest per ONTAP cluster, the kuparashit folder (sources_feeds.go)
				s := s
				out = append(out, gen{labels: map[string]string{"source": s.Type, "instance": s.Name}, f: func(t float64) float64 { return m.pull(s, name, t) }})
			}
		}
	case "sanset_source_cert_expiry_timestamp":
		// Every source on HTTPS; ucs-central's certificate ends in 20 days (docs/expiry.md).
		for _, s := range m.Sources {
			s := s
			end := m.now() + (200+300*frac(s.Name+"cert"))*86400
			if s.Name == "ucs-central" {
				end = m.now() + 20*86400 + 3600
			}
			out = append(out, gen{labels: map[string]string{"source": s.Type, "instance": s.Name}, f: func(float64) float64 { return end }})
		}
	case "sanset_source_last_error_timestamp":
		// Why a source's last cycle failed (docs/diagnostics.md): unis04
		// stopped answering in time; a source taken down by a scenario is
		// refused; the Aria outage is a 503.
		for _, s := range m.Sources {
			kind := ""
			switch {
			case s.Name == "unis04":
				kind = "header_timeout"
			case s.Type == "aria" && !m.AriaDown.IsZero():
				kind = "busy"
			}
			if _, ok := m.Down[s.Name]; ok && kind == "" {
				kind = "refused"
			}
			if kind == "" {
				continue
			}
			l := map[string]string{"source": s.Type, "instance": s.Name, "kind": "failed",
				"reason": httpx.KindText(kind), "detail": "", "hint": httpx.SourceHint(s.Type, kind)}
			out = append(out, gen{labels: l, f: func(float64) float64 { return m.now() - 90 }})
		}
	case "sanset_source_field_found": // site assumptions (fieldcheck.go)
		out = append(out, m.fieldFound()...)
	case "sanset_source_field_drift":
		// unis03 was upgraded overnight: FEPort answers dropped PercentBusy (docs/drift.md), and gained a new key.
		since := m.now() - 7*3600
		for _, d := range DriftDemo {
			l := map[string]string{"source": "unisphere", "instance": "unis03", "call": d[0], "field": d[1], "change": d[2], "used": d[3], "detail": ""}
			out = append(out, gen{labels: l, f: func(float64) float64 { return since }})
		}
	}
	return out
}

// DriftDemo is the demo's source answer changes: call, field, change, used.
var DriftDemo = [][4]string{
	{"univmax/rest/v1/systems/*/performance-categories/FEPort", "metric_instances.metrics.PercentBusy", "missing", "true"},
	{"univmax/rest/v1/systems/*/performance-categories/FEPort", "metric_instances.metrics.PercentBusyPct", "new", "false"},
}

// groupBytes is the provisioned size of every PowerMax storage group, by "array/group".
func (m *Metrics) groupBytes() map[string]float64 {
	m.gbOnce.Do(func() {
		m.gb = map[string]float64{}
		for _, inv := range m.E.Inputs.PowerMax {
			for _, a := range inv.Arrays {
				for _, v := range a.Volumes {
					for _, g := range v.SGs {
						m.gb[a.Array+"/"+g] += float64(v.SizeBytes)
					}
				}
			}
		}
	})
	return m.gb
}

// pull gives plausible per-source pull numbers for the Sources page.
func (m *Metrics) pull(s Source, name string, t float64) float64 {
	k := s.Type + s.Name
	type st struct{ dur, objs, calls, lag float64 }
	base := map[string]st{
		"aria":       {62, 41000, 42, 410},
		"unisphere":  {38, 11800, 24, 95},
		"mds":        {4.2, 520, 1, 20},
		"ucs":        {11, 1270, 6, 3600},
		"kuparashit": {14, 2600, 1, 600},
		"powerflex":  {6, 1900, 2, 60},
		"openshift":  {3, 3100, 4, 900},
		"harvest":    {9, 2200, 0, 240},
		"vcenter":    {8, 2900, 14, 25}, // docs/vcenter.md: 13-14 calls per vCenter per 5 min
	}[s.Type]
	switch name {
	case "sanset_source_last_success_timestamp":
		if s.Type == "aria" && !m.AriaDown.IsZero() {
			return float64(m.AriaDown.Unix())
		}
		if at, ok := m.Down[s.Name]; ok {
			return float64(at.Unix())
		}
		if s.Name == "unis04" { // the demo's stale source: its numbers are 25 min old (docs/freshness.md)
			return m.now() - 21*60
		}
		at := min(t, m.now())
		if s.Name == "unis02" { // went quiet overnight for 45 minutes, fine since (the morning brief shows it)
			if out := m.now() - 6*3600; at >= out && at < out+45*60 {
				return out
			}
		}
		return at - 60 - 200*frac(k)
	case "sanset_pull_duration_seconds":
		return base.dur * (0.8 + 0.4*frac(k+"d"))
	case "sanset_pull_objects":
		return math.Round(base.objs * (0.8 + 0.4*frac(k+"o")))
	case "sanset_pull_calls":
		return math.Round(base.calls * (0.8 + 0.4*frac(k+"c")))
	case "sanset_pull_lag_seconds":
		if s.Name == "unis04" {
			return 240
		}
		return base.lag * (0.8 + 0.4*frac(k+"l"))
	case "sanset_pull_progress_ratio":
		return 1
	case "sanset_pull_failures_total":
		if s.Name == "unis04" {
			return 4
		}
		return 0
	case "sanset_source_info":
		return 1
	}
	return 0
}

func b(x bool) float64 {
	if x {
		return 1
	}
	return 0
}

// flowLatency is a flow's time in the array (DAL share) and in the fabric at
// t, in ms; t < 0 is the normal. Also used by the on-demand per-LUN rows.
func (m *Metrics) flowLatency(f FlowInfo, t float64) (arr, fabric float64) {
	arr = (0.35 + 0.9*frac(f.Key)) * wobble(f.Key, t)
	fabric = 0.1 * wobble(f.Key+"f", t)
	if t >= 0 {
		arr += 1.1 * f.Hot * m.ramp(t)
		fabric += f.FabricMs * m.ramp(t)
	}
	if t >= 0 {
		fabric += f.PathMs // the degraded path: steady, not in its 7-day normal
	}
	if pf, ok := m.E.PathFault[f.Init+"|"+f.Tgt]; ok && t >= 0 {
		fabric += pf.FabricMs * m.ramp(t) // a fabric path case (cases_hostfab.go)
	}
	return arr, fabric
}

// groupLatency is a storage group's write response time at t (ms).
func (m *Metrics) groupLatency(g GroupInfo, t float64) float64 {
	return g.Base*wobble(g.Name, t) + g.Hot*m.ramp(t) + pattern(g.Pattern, t)
}

// naNodes are the demo ONTAP cluster's nodes.
// portLIFNodes are the home nodes of the two extra LIFs per fabric (lif_fc_x4, x5).
var portLIFNodes = []string{"ntap-01-07", "ntap-01-08"}

var naNodes = []string{"ntap-01-01", "ntap-01-02", "ntap-01-03", "ntap-01-04", "ntap-01-05", "ntap-01-06"}

// platformSeries answers the PowerFlex and ONTAP (Harvest) queries of the
// diagnosis. Like the flows, ratios the API computes in PromQL (latency in
// µs / 1000, headroom current / optimal * 100) are answered already computed.
func (m *Metrics) platformSeries(name, q string) []gen {
	if g, ok := m.totalsSeries(name); ok { // SRP, director and port I/O (totals.go)
		return g
	}
	if g, ok := m.naObjSeries(name); ok { // volume perf and QoS (netapp_obj.go)
		return g
	}
	if g, ok := m.replSeries(name); ok {
		return g
	}
	e := m.E
	var out []gen
	add := func(l map[string]string, f func(t float64) float64) {
		out = append(out, gen{labels: l, f: f})
	}
	switch {
	case strings.HasPrefix(name, "sanset_powerflex_volume_"):
		for _, v := range e.PFCaseVols {
			v := v
			l := map[string]string{"system": v.System, "volume": v.Name, "pool": v.Pool}
			add(l, func(t float64) float64 {
				switch name {
				case "sanset_powerflex_volume_write_latency_ms":
					return v.Base*wobble(v.Name, t) + v.Hot*m.ramp(t)
				case "sanset_powerflex_volume_read_latency_ms":
					if v.ReadFlat {
						return 0.8 * v.Base * wobble(v.Name+"r", t)
					}
					return 0.8*v.Base*wobble(v.Name+"r", t) + 0.5*v.Hot*m.ramp(t)
				case "sanset_powerflex_volume_write_bytes_per_second": // the object pages' MB/s (16 KB I/O)
					return 0.4 * m.pfCaseIOPS(v, t) * 16384
				case "sanset_powerflex_volume_read_bytes_per_second":
					return 0.6 * m.pfCaseIOPS(v, t) * 16384
				case "sanset_powerflex_volume_write_iops":
					return 0.4 * m.pfCaseIOPS(v, t)
				case "sanset_powerflex_volume_read_iops":
					return 0.6 * m.pfCaseIOPS(v, t)
				}
				return m.pfCaseIOPS(v, t) // {__name__=~"..._(read|write)_iops"}: both
			})
		}
	case strings.HasPrefix(name, "sanset_powerflex_pool_"):
		pools := e.PFPools
		if strings.HasSuffix(name, "_capacity_bytes") || strings.HasSuffix(name, "_used_bytes") || strings.HasSuffix(name, "_iops") {
			// The OpenShift PowerFlex systems' pools have capacity too (no other pool metrics).
			seen := map[string]bool{}
			for _, p := range pools {
				seen[p.System+"/"+p.Name] = true
			}
			for _, v := range e.PFVols {
				if k := v.System + "/" + v.Pool; !seen[k] {
					seen[k] = true
					pools = append(slices.Clip(pools), PFPool{System: v.System, Name: v.Pool})
				}
			}
		}
		for _, p := range pools {
			p := p
			add(map[string]string{"system": p.System, "pool": p.Name}, func(t float64) float64 {
				r := m.ramp(t)
				switch name {
				case "sanset_powerflex_pool_rebuild_bytes_per_second":
					return p.RebuildMBs * r * (1 << 20)
				case "sanset_powerflex_pool_rebalance_bytes_per_second":
					return p.RebalanceMBs * r * (1 << 20)
				case "sanset_powerflex_pool_degraded_bytes":
					return p.Deg * r * (1 << 30)
				case "sanset_powerflex_pool_capacity_bytes":
					return PFPoolUsableBytes(p.System, p.Name)
				case "sanset_powerflex_pool_used_bytes":
					usable := PFPoolUsableBytes(p.System, p.Name) // growing, with the day's saw tooth (capshape.go)
					return (0.4+0.4*frac(p.Name+p.System+"u"))*usable - pfGrowPerDay(p.System, p.Name, usable)*math.Max(0, m.now()-t)/86400*float64(btoi(t >= 0)) + capWave(p.System+p.Name, t, usable)
				case "sanset_powerflex_pool_write_iops", "sanset_powerflex_pool_read_iops":
					// The pool's user I/O is its volumes' (primaryRead/WriteBwc):
					// the pool, system and array totals then agree.
					return m.pfPoolIOPS(p.System, p.Name, name == "sanset_powerflex_pool_read_iops", t)
				}
				return math.NaN()
			})
		}
	case name == "sanset_powerflex_sds_disk_write_latency_ms":
		for _, p := range e.PFPools {
			for i := 1; i <= 6; i++ {
				p, sds := p, fmt.Sprintf("sds-%02d", p.SDSBase+i)
				add(map[string]string{"system": p.System, "pool": p.Name, "sds": sds}, func(t float64) float64 {
					v := (0.4 + 0.8*frac(p.Name+sds)) * wobble(p.Name+sds, t)
					if sds == p.SlowSDS {
						v += p.SlowMs * m.ramp(t)
					}
					return v
				})
			}
		}
	case name == "lun_size" || name == "lun_size_used":
		for _, v := range e.NAVols {
			for _, l := range v.LUNs {
				b := float64(l.Size)
				if name == "lun_size_used" {
					b = float64(l.Used)
				}
				add(map[string]string{"cluster": v.Cluster, "svm": v.SVM, "volume": v.Volume, "lun": l.Name, "node": v.Node}, func(float64) float64 { return b })
			}
		}
	case strings.HasPrefix(name, "namespace_"):
		for _, n := range append(slices.Clip(e.NANamespaces), e.esxNS...) {
			if n.Path == "" {
				continue
			}
			n := n
			lb := map[string]string{"cluster": n.Cluster, "svm": n.SVM, "path": n.Path}
			if name == "namespace_labels" {
				lb = map[string]string{"cluster": n.Cluster, "svm": n.SVM, "path": n.Path, "volume": n.Volume, "subsystem": n.Subsystem, "os_type": "linux", "state": "online"}
			}
			add(lb, func(t float64) float64 {
				lat := n.Base*wobble(n.Path, t) + n.Hot*m.ramp(t) // ms: the fake ignores the API's "/ 1000"
				ops := n.IOPS * wobble(n.Path+"i", t)
				switch name {
				case "namespace_labels":
					return 1
				case "namespace_avg_write_latency":
					return lat
				case "namespace_avg_read_latency":
					return 0.7 * lat
				case "namespace_write_ops":
					return 0.45 * ops
				case "namespace_read_ops":
					return 0.55 * ops
				}
				return math.NaN()
			})
		}
	case strings.HasPrefix(name, "lun_"):
		if strings.Contains(q, "namespace_") && strings.Contains(q, "/vol/") {
			// A read over LUNs "or" NVMe namespaces (api naBoth): this fake answers
			// one metric per query, so the ESXi namespaces answer it here with the
			// namespace_* numbers (namespace_ above), keyed like a LUN (WP8 F44).
			for _, n := range e.esxNS {
				n := n
				lun := n.Path[strings.LastIndex(n.Path, "/")+1:]
				add(map[string]string{"cluster": n.Cluster, "svm": n.SVM, "volume": n.Volume, "lun": lun, "path": n.Path}, func(t float64) float64 {
					lat := n.Base * wobble(n.Path, t)
					ops := n.IOPS * wobble(n.Path+"i", t)
					switch {
					case strings.Contains(name, "write_latency"):
						return lat
					case strings.Contains(name, "read_latency"):
						return 0.7 * lat
					case name == "lun_write_ops":
						return 0.45 * ops
					case name == "lun_read_ops":
						return 0.55 * ops
					case name == "lun_total_ops":
						return ops
					case name == "lun_write_data":
						return 0.45 * ops * 32768
					case name == "lun_read_data":
						return 0.55 * ops * 32768
					}
					return math.NaN()
				})
			}
		}
		// The second cluster's LUNs (right-sizing and idle cases): ops and labels only.
		for _, v := range e.NAVols {
			if v.Cluster == naCluster || name != "lun_total_ops" && name != "lun_labels" && name != "lun_avg_write_latency" && name != "lun_avg_read_latency" &&
				name != "lun_read_ops" && name != "lun_write_ops" && name != "lun_read_data" && name != "lun_write_data" {
				continue
			}
			for _, l := range v.LUNs {
				v, l := v, l
				lb := map[string]string{"cluster": v.Cluster, "svm": v.SVM, "volume": v.Volume, "lun": l.Name, "node": v.Node}
				if name == "lun_labels" {
					lb["serial_hex"] = naSerial(l.Name)
				}
				add(lb, func(t float64) float64 {
					switch {
					case name == "lun_labels":
						return 1
					case name == "lun_avg_write_latency": // per-LUN numbers (docs/per-lun.md), ms as the API reads them
						return (0.3 + 1.4*frac(l.Name+"w")) * wobble(l.Name+"w", t)
					case name == "lun_avg_read_latency":
						return (0.2 + 0.9*frac(l.Name+"r")) * wobble(l.Name+"r", t)
					case v.Idle:
						return 0
					}
					ops := (150 + 900*frac(l.Name)) * wobble(l.Name+"i", t)
					switch name {
					case "lun_read_ops":
						return 0.6 * ops
					case "lun_write_ops":
						return 0.4 * ops
					case "lun_read_data": // bytes per second: 16 KB reads, 8 KB writes
						return 0.6 * ops * 16384
					case "lun_write_data":
						return 0.4 * ops * 8192
					}
					return ops
				})
			}
		}
		for _, n := range e.NANamespaces { // Trident iSCSI LUNs (OpenShift)
			if n.LUN == "" || name == "lun_labels" {
				continue
			}
			n := n
			add(map[string]string{"cluster": n.Cluster, "svm": n.SVM, "volume": n.Volume, "lun": n.LUN, "node": n.Cluster + "-02"}, func(t float64) float64 {
				lat := n.Base*wobble(n.Volume, t) + n.Hot*m.ramp(t)
				ops := n.IOPS * wobble(n.Volume+"i", t)
				switch name {
				case "lun_avg_write_latency":
					return lat
				case "lun_avg_read_latency":
					return 0.7 * lat
				case "lun_write_ops":
					return 0.45 * ops
				case "lun_read_ops":
					return 0.55 * ops
				case "lun_total_ops":
					return ops
				}
				return math.NaN()
			})
		}
		for _, l := range e.NALuns {
			l := l
			lb := map[string]string{"cluster": l.Cluster, "svm": l.SVM, "volume": l.Volume, "lun": l.LUN, "node": l.Node}
			if name == "lun_labels" {
				lb = map[string]string{"cluster": l.Cluster, "svm": l.SVM, "volume": l.Volume, "lun": l.LUN, "node": l.Node, "serial_hex": l.Serial}
			}
			add(lb, func(t float64) float64 {
				lat, ops := m.naLunLat(l, t), m.naLunOps(l, t) // netapp_obj.go: the volume pages sum these
				switch name {
				case "lun_labels":
					return 1
				case "lun_avg_write_latency":
					return lat
				case "lun_avg_read_latency":
					return 0.6 * lat
				case "lun_total_ops":
					return ops
				case "lun_read_ops":
					return 0.6 * ops
				case "lun_write_ops":
					return 0.4 * ops
				case "lun_read_data": // bytes per second: 16 KB reads, 8 KB writes
					return 0.6 * ops * 16384
				case "lun_write_data":
					return 0.4 * ops * 8192
				case "lun_remote_ops":
					return ops * (0.01 + l.RemotePct/100*m.ramp(t))
				case "lun_queue_full":
					return 0
				case "lun_write_partial_blocks":
					return 1.5*frac(l.LUN) + l.Partial*m.ramp(t)
				}
				return math.NaN()
			})
		}
	case strings.HasPrefix(name, "qos_detail_"):
		qv := map[string]bool{} // delay centers are per volume: one LUN speaks for a volume of several
		for _, l := range e.NALuns {
			if k := l.Cluster + "/" + l.SVM + "/" + l.Volume; qv[k] {
				continue
			} else {
				qv[k] = true
			}
			for res, share := range l.Delay {
				l, res, share := l, res, share
				add(map[string]string{"cluster": l.Cluster, "svm": l.SVM, "volume": l.Volume, "resource": res}, func(t float64) float64 {
					// The case's center takes its share of the extra latency;
					// the normal latency splits the usual way.
					return naNormalDelay[res]*l.Base*wobble(l.LUN, t) + share*l.Hot*m.ramp(t)
				})
			}
		}
	case name == "volume_labels":
		for _, v := range e.NAVols {
			add(map[string]string{"cluster": v.Cluster, "svm": v.SVM, "volume": v.Volume, "aggr": v.Aggr, "node": v.Node, "type": v.Type,
				"autosize_mode": v.AutosizeMode, "snapshot_policy": v.Policy, "antiRansomwareState": arpRaw(v)}, func(float64) float64 { return 1 })
		}
		for _, n := range e.tridentVols() {
			add(map[string]string{"cluster": n.Cluster, "svm": n.SVM, "volume": n.Volume, "aggr": n.Aggr(), "node": n.Node(), "type": "rw"}, func(float64) float64 { return 1 })
		}
	case name == "volume_total_ops" || name == "volume_size_used":
		for _, v := range e.NAVols {
			v := v
			used := float64(v.Used)
			if used == 0 {
				for _, l := range v.LUNs {
					used += float64(l.Used)
				}
			}
			if used == 0 {
				used = 0.6 * float64(v.Size)
			}
			add(map[string]string{"cluster": v.Cluster, "svm": v.SVM, "volume": v.Volume, "aggr": v.Aggr, "node": v.Node}, func(t float64) float64 {
				switch {
				case name == "volume_size_used":
					return used
				case v.Idle:
					return 0
				}
				if x := m.naDeepVolOps(v.Volume, t); x > 0 { // the noisy neighbour (cases_ontap_deep.go)
					return (200+2000*frac(v.Volume))*wobble(v.Volume+"i", t) + x
				}
				return (200 + 2000*frac(v.Volume)) * wobble(v.Volume+"i", t)
			})
		}
		// Trident FlexVols (OpenShift): their space used.
		for _, n := range e.tridentVols() {
			if name != "volume_size_used" {
				break
			}
			n := n
			add(map[string]string{"cluster": n.Cluster, "svm": n.SVM, "volume": n.Volume, "aggr": n.Aggr(), "node": n.Node()}, func(t float64) float64 {
				return 0.55 * float64(n.Size) // volume_size_used (volume_total_ops: netapp_obj.go)
			})
		}
	case strings.HasPrefix(name, "volume_"):
		if name == "volume_size" { // Trident FlexVols: sized to their PV (WP8 F61)
			for _, n := range e.tridentVols() {
				x := float64(n.Size)
				add(map[string]string{"cluster": n.Cluster, "svm": n.SVM, "volume": n.Volume, "aggr": n.Aggr(), "node": n.Node()}, func(float64) float64 { return x })
			}
		}
		for _, v := range e.NAVols {
			var x float64
			switch name {
			case "volume_size":
				x = float64(v.Size)
			case "volume_snapshot_reserve_percent":
				x = v.ReservePct
			case "volume_snapshots_size_used":
				x = float64(v.SnapUsed)
			case "volume_overwrite_reserve_total":
				x = float64(v.Overwrite)
			case "volume_autosize_maximum_size":
				x = float64(v.AutosizeMax)
			case "volume_snapshot_count":
				x = v.SnapCount
			default:
				return nil
			}
			add(map[string]string{"cluster": v.Cluster, "svm": v.SVM, "volume": v.Volume, "aggr": v.Aggr, "node": v.Node}, func(t float64) float64 {
				if name == "volume_snapshots_size_used" { // snapshots come and go during the day
					return x * (0.8 + 0.2*wobble(v.Volume, t))
				}
				return x
			})
		}
	case strings.HasPrefix(name, "fcp_lif_"):
		// Harvest's FcpLif object (µs, B/s): every LIF the inventory lists; the
		// one-busy-LIF case's lif_fc_b5 is slow and busy, its three siblings are fine.
		hot := false
		for _, l := range e.NALuns {
			hot = hot || l.HotLIF
		}
		type lif struct{ name, node, port string }
		var lifs []lif
		for f := 0; f < 2; f++ {
			port := []string{"0e", "0f"}[f]
			for k := range e.naLIFs[f] {
				lifs = append(lifs, lif{fmt.Sprintf("lif_fc_%c%d", 'a'+f, k+1), naNodes[k%2], port})
			}
			for j := range e.naMoreLIF[f] {
				lifs = append(lifs, lif{fmt.Sprintf("lif_fc_%c%d", 'a'+f, 6+j), naNodes[j%2], port})
			}
			for k := range e.naPortLIF[f] {
				lifs = append(lifs, lif{fmt.Sprintf("lif_fc_%c%d", 'a'+f, 4+k), portLIFNodes[k], port})
			}
			for j := range e.naSmartLIF[f] {
				lifs = append(lifs, lif{fmt.Sprintf("lif_sz_%c%d", 'a'+f, j+1), naNodes[j%4], port})
			}
			for j := range e.naFabMore {
				lifs = append(lifs, lif{fmt.Sprintf("lif_fc_%c%d", 'a'+f, 21+j), naNodes[2], port})
			}
		}
		for _, l := range lifs {
			l := l
			isHot := hot && l.name == "lif_fc_b5"
			add(map[string]string{"cluster": naCluster, "svm": naSVM, "lif": l.name, "node": l.node, "port": l.port}, func(t float64) float64 {
				// ms already: the fake ignores the API's "/ 1000" (Harvest sends µs).
				lat := (0.4 + 0.3*frac(l.name)) * wobble(l.name, t)
				if isHot {
					lat += 9 * m.ramp(t)
				}
				switch name {
				case "fcp_lif_avg_latency", "fcp_lif_avg_write_latency":
					return lat
				case "fcp_lif_avg_read_latency":
					return lat * 0.7
				case "fcp_lif_read_data":
					return 12e6 * (0.5 + frac(l.name+"r")) * wobble(l.name+"r", t)
				case "fcp_lif_write_data":
					return 8e6 * (0.5 + frac(l.name+"w")) * wobble(l.name+"w", t)
				case "fcp_lif_total_ops":
					return 800 * (0.5 + frac(l.name+"o")) * wobble(l.name+"o", t)
				}
				return math.NaN()
			})
		}
	case strings.HasPrefix(name, "fcp_"):
		// Four FC target ports per node; the fcp-port case's node runs out of
		// command slots on 0e.
		full := map[string]float64{}
		hotLIF := false
		for _, l := range e.NALuns {
			hotLIF = hotLIF || l.HotLIF
			if l.FcpFull > 0 {
				full[l.Node] = l.FcpFull
			}
		}
		for _, n := range append(append([]string{}, naNodes...), portLIFNodes...) {
			for _, pt := range []string{"0e", "0f", "0g", "0h"} {
				n, pt := n, pt
				add(map[string]string{"cluster": naCluster, "node": n, "port": pt}, func(t float64) float64 {
					switch name {
					case "fcp_util_percent":
						u := (18 + 30*frac(n+pt)) * wobble(n+pt, t)
						if n == portLIFNodes[1] && pt == "0f" && hotLIF { // lif_fc_b5's node port
							u = math.Min(98, u+70*m.ramp(t))
						}
						return u
					case "fcp_threshold_full":
						if pt == "0e" {
							return full[n] * m.ramp(t)
						}
						return 0
					}
					return math.NaN()
				})
			}
		}
	}
	return out
}

// young: an object created recently (no samples 30 days ago).
func (e *Estate) young(l map[string]string) bool {
	for _, k := range []string{"id", "volume", "lun"} {
		if e.Young[l[k]] {
			return true
		}
	}
	return false
}

// mapAria gives each vCenter an Aria source: the configured Aria sources in
// turn (sorted vCenters), or "aria-01" when none is configured.
func (m *Metrics) mapAria() {
	var arias []string
	for _, s := range m.Sources {
		if s.Type == "aria" {
			arias = append(arias, s.Name)
		}
	}
	sort.Strings(arias)
	if len(arias) == 0 {
		arias = []string{"aria-01"}
	}
	var vcs []string
	seen := map[string]bool{}
	for _, v := range m.E.VMs {
		if !seen[v.VC] && m.directOf(v.VC) == "" { // a vCenter read directly is not in Aria (vcdirect.go)
			seen[v.VC] = true
			vcs = append(vcs, v.VC)
		}
	}
	sort.Strings(vcs)
	m.ariaVC = map[string]string{}
	for i, vc := range vcs {
		m.ariaVC[vc] = arias[i%len(arias)]
	}
}

// AriaOf is the Aria source that reports vCenter vc's VMs.
func (m *Metrics) AriaOf(vc string) string {
	m.ariaOnce.Do(m.mapAria)
	if a := m.ariaVC[vc]; a != "" {
		return a
	}
	return "aria-01"
}

// unisphereOf is the Unisphere source of a PowerMax array (estate.go: array a on unis(a%5+1)).
func (e *Estate) unisphereOf(array string) string {
	for i, a := range e.Arrays {
		if a == array {
			return fmt.Sprintf("unis%02d", i%5+1)
		}
	}
	return ""
}

// downAt is when the source of a series went down (Down), if it did.
func (m *Metrics) downAt(name string, l map[string]string) (time.Time, bool) {
	if len(m.Down) == 0 {
		return time.Time{}, false
	}
	var src string
	switch {
	case strings.HasPrefix(name, "sanset_vm_"):
		src = l["instance"]
	case strings.HasPrefix(name, "sanset_powermax_") && l["array"] != "":
		src = m.E.unisphereOf(l["array"])
	}
	at, ok := m.Down[src]
	return at, ok
}

// baselines are the collector's stored 4-week medians (BaselineSamples):
// every family's normal, without objects too young to have one.
func (m *Metrics) baselines() []gen {
	if m.NoBaselines {
		return nil
	}
	var out []gen
	add := func(kind, sys, id string, v float64) {
		out = append(out, gen{labels: map[string]string{"kind": kind, "system": sys, "id": id}, f: func(float64) float64 { return v }})
	}
	for _, k := range []struct{ kind, metric string }{{"vm", "sanset_vm_write_latency_ms"}, {"vm_read", "sanset_vm_read_latency_ms"}} {
		for _, g := range m.series(k.metric, "") {
			if !m.E.young(g.labels) {
				add(k.kind, g.labels["vc"], g.labels["vc"]+"/"+g.labels["vm"], g.f(-1))
			}
		}
	}
	for _, g := range m.series("sanset_powermax_storage_group_write_response_time", "") {
		if !m.E.young(g.labels) {
			add("sg", g.labels["array"], g.labels["id"], g.f(-1))
		}
	}
	seen := map[string]bool{}
	for _, g := range m.series("sanset_powerflex_volume_write_latency_ms", "") {
		k := g.labels["system"] + "/" + g.labels["volume"]
		if !m.E.young(g.labels) && !seen[k] {
			seen[k] = true
			add("pflex", g.labels["system"], g.labels["volume"], g.f(-1))
		}
	}
	na := map[[2]string]float64{}
	for _, g := range m.series("lun_avg_write_latency", "") {
		if m.E.young(g.labels) {
			continue
		}
		if v := g.f(-1); !math.IsNaN(v) {
			k := [2]string{g.labels["cluster"], g.labels["svm"] + "/" + g.labels["volume"]}
			na[k] = math.Max(na[k], v) // ms already: the fake ignores the API's "/ 1000"
		}
	}
	for k, v := range na {
		add("ontap", k[0], k[1], v)
	}
	return out
}

// pmaxGroupIOS is a storage group's host IOPS at t; its devices share it.
func pmaxGroupIOS(m *Metrics, g GroupInfo, t float64) float64 {
	return pmaxGroupBase(m, g, t) + m.groupVMIOPS(g, t)
}

// pmaxGroupBase is the group's I/O from what the demo does not model as
// VMs (other hosts, replication, copies): the devices share it by weight.
func pmaxGroupBase(m *Metrics, g GroupInfo, t float64) float64 {
	ios := g.IOPS * wobble(g.Name+"io", t)
	if g.IOPSx > 0 {
		ios *= groupRise(m, g, t)
	}
	if g.IOPSx == 0 {
		// The routine week, for groups without a planted case: a case's
		// own rise must read the same at 11:00 and at 23:00.
		ios *= weekShape(t)
	}
	return ios
}

// groupRise is a group's own I/O rise at t (IOPSx, 1 when none).
func groupRise(m *Metrics, g GroupInfo, t float64) float64 {
	if g.IOPSx <= 0 {
		return 1
	}
	return 1 + (g.IOPSx-1)*m.ramp(t+g.Lead)
}

// deviceSeries is the per-device PowerMax pull (docs/per-lun.md) for every
// device in a storage group.
// deviceSeries is the device series with the migration case applied (migration.go),
// so a moved wave's devices are idle like their group.
func (m *Metrics) deviceSeries(name string) []gen {
	return m.migWrap(name, "", m.deviceSeriesRaw(name), m.migDevGroups())
}

func (m *Metrics) deviceSeriesRaw(name string) []gen {
	e := m.E
	groups := make(map[string]GroupInfo, len(e.Groups))
	for _, g := range e.Groups {
		groups[g.Array+"/"+g.Name] = g
	}
	n := map[string]int{}
	wsum := map[string]float64{} // the devices' I/O weights per group: their shares add up to the group
	for _, inv := range e.Inputs.PowerMax {
		for _, a := range inv.Arrays {
			for _, v := range a.Volumes {
				if len(v.SGs) > 0 {
					n[a.Array+"/"+v.SGs[0]]++
					wsum[a.Array+"/"+v.SGs[0]] += 0.4 + 1.2*frac(v.ID+a.Array+"io")
				}
			}
		}
	}
	var out []gen
	for _, inv := range e.Inputs.PowerMax {
		for _, a := range inv.Arrays {
			for _, v := range a.Volumes {
				if len(v.SGs) == 0 {
					continue
				}
				g, ok := groups[a.Array+"/"+v.SGs[0]]
				if !ok {
					continue
				}
				k := v.ID + a.Array
				// A device's share of its group's I/O: the weights add up to 1, so
				// no device runs more IOPS than its group (the SG page showed a
				// device above the group's total).
				share := (0.4 + 1.2*frac(k+"io")) / max(wsum[a.Array+"/"+v.SGs[0]], 1e-9)
				spread := 0.6 + 0.9*frac(k) // some devices of a group run well above its average
				out = append(out, gen{labels: map[string]string{"array": a.Array, "device": v.ID, "naa": v.NAA, "instance": inv.Source}, f: func(t float64) float64 {
					if x, ok := m.pmaxDeepDev(name, a.Array, v.ID, g, t); ok { // the hot device (cases_pmax_deep.go)
						return x
					}
					switch name {
					case "sanset_powermax_device_io_rate":
						// Its share of the rest of the group's I/O, plus its own VMs'
						// (never less than what the VMs on it do, vmload.go).
						return pmaxGroupBase(m, g, t)*share + m.devVMIOPS(a.Array, v.ID, g, t)
					case "sanset_powermax_device_host_mbs":
						kb := 8 + 16*wobble(g.Name+"kb", t) // the group's I/O size: devices add up to its MB/s
						if g.IOKB > 0 {
							kb = g.IOKB
						}
						return (pmaxGroupBase(m, g, t)*share + m.devVMIOPS(a.Array, v.ID, g, t)) * kb / 1024
					case "sanset_powermax_device_read_response_time":
						return 0.6 * spread * (g.Base*wobble(k+"r", t) + g.Hot*m.ramp(t))
					}
					return spread*(g.Base*wobble(k, t)+g.Hot*m.ramp(t)) + pattern(g.Pattern, t)
				}})
			}
		}
	}
	return out
}

// pfPoolX is a PowerFlex pool's workload multiplier at t (its IOPSx ramp,
// "PowerFlex pool busier than usual"): every volume in it grows with it.
func (m *Metrics) pfPoolX(system, pool string, t float64) float64 {
	for _, p := range m.E.PFPools {
		if p.System == system && p.Name == pool && p.IOPSx > 0 {
			return 1 + (p.IOPSx-1)*m.ramp(t)
		}
	}
	return 1
}

// pfCaseIOPS is a diagnosis-case PowerFlex volume's read + write IOPS at t.
func (m *Metrics) pfCaseIOPS(v PFVolume, t float64) float64 {
	return v.IOPS * wobble(v.Name+"i", t) * m.pfPoolX(v.System, v.Pool, t)
}

// pfPoolIOPS is a pool's read or write IOPS at t: its volumes' added up.
func (m *Metrics) pfPoolIOPS(system, pool string, read bool, t float64) float64 {
	sum := 0.0
	for _, v := range m.E.PFCaseVols {
		if v.System == system && v.Pool == pool {
			if read {
				sum += 0.6 * m.pfCaseIOPS(v, t)
			} else {
				sum += 0.4 * m.pfCaseIOPS(v, t)
			}
		}
	}
	for _, v := range m.pfVolsOf(system, pool) {
		if read {
			sum += 0.6 * v.IOPS * wobble(v.Name+"i", t)
		} else {
			sum += 0.4 * v.IOPS * wobble(v.Name+"w", t)
		}
	}
	return sum
}

// pfVolsOf is the OpenShift PowerFlex volumes of one pool, grouped once.
func (m *Metrics) pfVolsOf(system, pool string) []PFVolInfo {
	m.pfVolsOnce.Do(func() {
		m.pfVolsBy = map[string][]PFVolInfo{}
		for _, v := range m.E.PFVols {
			m.pfVolsBy[v.System+"/"+v.Pool] = append(m.pfVolsBy[v.System+"/"+v.Pool], v)
		}
	})
	return m.pfVolsBy[system+"/"+pool]
}
