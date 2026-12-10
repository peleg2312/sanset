package api

// Graph-walk root cause (docs/graph-rca.md): when many VMs are slow at once,
// rank the shared SAN elements on their paths by how likely each is the
// cause, with a random walk with restart over the slow VMs' subgraph
// (internal/analysis/walk.go). A second opinion next to BubbleUp (what the
// slow VMs share), incidents and contention.
//
// Bounded: the slow VMs (at most walkMaxVMs) and the elements on their
// paths from the incidents' element index (built once per snapshot); one
// range read per metric family (VM latency, storage groups, FE directors and
// ports, cache write pending, switch ports, PowerFlex volumes and pools,
// NetApp volumes), every family read in parallel; the answer cached a
// minute per window.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/analysis"
	"github.com/peleg2312/sanset/internal/incidents"
	"github.com/peleg2312/sanset/internal/topology"
)

// walkMaxVMs caps the slow VMs walked from (the slowest first).
const walkMaxVMs = 8000

// WalkCause is one ranked element.
type WalkCause struct {
	Rank    int
	Element string // "director:000197900123/FA-1D"
	// Members: siblings folded into this cause (all off on their own metric),
	// Element first; empty for one element.
	Members []string `json:",omitempty"`
	Kind    string   // director
	Label   string   // "FE director"
	Name    string   // "FA-1D on PowerMax 000197900123"
	Link    string   `json:",omitempty"`
	Score   float64
	// The slow VMs behind it: count and share of all slow VMs walked.
	SlowVMs int
	SlowPct float64
	// AllVMs on it (topology), and the share of them that are slow.
	AllVMs   int `json:",omitempty"`
	OfItPct  float64
	Measured bool     // SANset has a metric for it
	Metric   string   `json:",omitempty"` // "busy %", "write latency ms"
	Now      *float64 `json:",omitempty"` // the metric at the worst moment
	Normal   *float64 `json:",omitempty"` // what it was compared with
	Z        *float64 `json:",omitempty"`
	Anomaly  float64  // 0..1
	Corr     *float64 `json:",omitempty"` // how much its metric moves with the latency below it, 0..1
	Text     string   // one line for people
	why      string   // the evidence part of Text
}

// walkResp is GET /api/rootcause/walk.
type walkResp struct {
	Window     string
	Start, End time.Time
	Focus      time.Time // the moment the anomalies were read at
	StepSec    int
	Site       string `json:",omitempty"`
	Incident   string `json:",omitempty"`
	// SlowVMs walked from; Capped: more were slow than walkMaxVMs.
	SlowVMs   int
	Capped    bool `json:",omitempty"`
	Elements  int  // elements in the graph
	Edges     int
	Iter      int
	Converged bool
	Causes    []WalkCause
	// Clear: the first cause stands out (off on its own metric, or most of
	// its VMs slow when it has none). False: nothing on the paths is
	// clearly off; the cause may be in the VMs or hosts themselves.
	Clear bool
	// BubbleUp's top element on the same slow VMs, and how the two compare:
	// agree (same element), near (one is on the other's path), differ.
	Bubble     *WalkCause `json:",omitempty"`
	Agreement  string     `json:",omitempty"`
	Verdict    string
	Queries    int
	Errors     []string `json:",omitempty"`
	NotCovered []string
	TookMs     int64
	// Where the time went: reading VictoriaMetrics, building the graph, the walk.
	ReadMs, GraphMs, WalkMs int64
	At                      time.Time
}

// walkReq is what was asked.
type walkReq struct {
	window   time.Duration
	end      time.Time // zero: now
	site     string
	incident string
}

func (q walkReq) key() string {
	end := ""
	if !q.end.IsZero() {
		end = strconv.FormatInt(q.end.Truncate(5*time.Minute).Unix(), 10)
	}
	return strings.Join([]string{q.window.String(), end, q.site, q.incident}, "|")
}

func (s *Server) rootcauseWalk(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	q := walkReq{window: 3 * time.Hour, incident: r.URL.Query().Get("incident")}
	if v := r.URL.Query().Get("window"); v != "" {
		d, ok := contWindows[v]
		if !ok {
			writeErr(w, http.StatusBadRequest, errors.New("window: one of 1h, 3h, 6h, 12h"))
			return
		}
		q.window = d
	}
	if e := r.URL.Query().Get("end"); e != "" {
		t, err := parseEnd(e)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		if time.Since(t) > 5*time.Minute {
			q.end = t
		}
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	if q.site, err = siteParam(w, r, ref.Snap); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	var vcAt map[string]string
	if q.site != "" {
		vcAt = nameSitesOf(r, ref.Snap)
	}
	out, err := s.walkFor(ref.Snap, ref.SHA, q, vcAt)
	if err != nil {
		code := http.StatusBadGateway
		if errors.Is(err, errNoIncident) {
			code = http.StatusNotFound
		}
		writeErr(w, code, err)
		return
	}
	writeJSON(w, out)
}

var errNoIncident = errors.New("no such incident")

func (s *Server) walkFor(t *topology.Snapshot, sha string, q walkReq, vcAt map[string]string) (*walkResp, error) {
	return s.walkCache.get("walk|"+sha+"|"+s.freshSig()+"|"+q.key(), held(s.Snaps, t, func() (*walkResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		return s.loadWalk(ctx, t, q, vcAt)
	}))
}

// walkLabel names element kinds for people.
var walkLabel = map[string]string{
	"host": "ESXi host", "cluster": "ESXi cluster", "ds": "datastore", "lun": "device", "fi": "fabric interconnect",
	"port": "switch port", "switch": "MDS switch", "fabric": "fabric", "sg": "storage group", "feport": "front-end port",
	"director": "FE director", "array": "array", "srp": "array pool (SRP)", "pfvol": "PowerFlex volume", "pfpool": "PowerFlex pool",
	"pfsystem": "PowerFlex system", "navol": "NetApp volume", "aggr": "NetApp aggregate", "ontap": "ONTAP cluster",
}

// walkSkip: elements that are not on the I/O path.
var walkSkip = map[string]bool{"vcenter": true, "pv": true, "ocp": true}

// walkName is an element's name and page.
func walkName(el string) (label, name, link string) {
	k, v := incidents.Kind(el), incidents.Value(el)
	label = cmpStr(walkLabel[k], k)
	a, r, _ := strings.Cut(v, "/")
	switch k {
	case "host":
		return label, r, "/hosts/" + a + "/" + r
	case "cluster", "ds":
		return label, r, ""
	case "lun":
		return label, v, "/luns/" + v
	case "sg":
		return label, r + " on " + arrayName(a), "/luns?group=" + v
	case "director", "feport":
		return label, r + " on " + arrayName(a), ""
	case "array", "srp":
		return label, arrayName(v), "/luns?array=" + v
	case "port":
		return label, a + " " + r, "/fabric/" + a + "?port=" + r
	case "switch":
		return label, v, "/fabric/" + v
	case "pfvol", "pfpool", "aggr":
		return label, r + " on " + a, ""
	case "navol":
		parts := strings.Split(v, "/")
		return label, parts[len(parts)-1] + " on " + parts[0], ""
	}
	return label, v, ""
}

// walkMetric is how one family is read: the query (selector filled in), the
// element key of a series, and how the walk reads its values.
type walkMetric struct {
	name      string // for people: "busy %"
	unit      string
	query     string
	key       func(l map[string]string) string
	scale     float64
	minSpread float64
	level     func(v float64) float64
	// part: one part of a composite (switch port, PowerFlex pool), its
	// value divided by warn; parts: the composite's parts.
	part      string
	warn, bad float64
	parts     []string
}

// sevSeries puts a value on one scale: 0.4 x value/warn under its warning
// level, then straight to 1 at its bad level (capped at 1). Monotone, so
// correlations keep their meaning; the worst part of a switch port or a
// PowerFlex pool is the max of its parts on this scale.
func sevSeries(x analysis.Series, warn, bad float64) analysis.Series {
	out := make(analysis.Series, len(x))
	for i, v := range x {
		switch {
		case math.IsNaN(v):
			out[i] = v
		case v < warn:
			out[i] = 0.4 * math.Max(0, v) / warn
		default:
			out[i] = math.Min(1, 0.4+0.6*(v-warn)/math.Max(bad-warn, 1e-9))
		}
	}
	return out
}

// Warning levels of the composite parts with no setting of their own.
const (
	walkCRCWarn        = 10 // CRC errors in 15 minutes
	walkDiskWarnMs     = 5  // PowerFlex SDS disk write latency
	walkRebuildWarnMBs = 50 // rebuild or rebalance MB/s
	walkDegradedWarnGB = 1  // degraded data
)

// maxSeries is the point-by-point max of a and b (NaN where both are).
func maxSeries(a, b analysis.Series) analysis.Series {
	if a == nil {
		return b
	}
	out := make(analysis.Series, len(a))
	for i := range a {
		switch {
		case i >= len(b) || math.IsNaN(b[i]):
			out[i] = a[i]
		case math.IsNaN(a[i]):
			out[i] = b[i]
		default:
			out[i] = math.Max(a[i], b[i])
		}
	}
	return out
}

// levelOf maps a metric's warning and bad levels to an anomaly: 0 under
// warn, 0.4 at warn, 1 at bad.
func levelOf(warn, bad float64) func(float64) float64 {
	return func(v float64) float64 {
		if v < warn || bad <= warn {
			return 0
		}
		return 0.4 + 0.6*(v-warn)/(bad-warn)
	}
}

func (s *Server) loadWalk(ctx context.Context, t *topology.Snapshot, q walkReq, vcAt map[string]string) (*walkResp, error) {
	t0 := time.Now()
	idx, err := s.elemIndex(t)
	if err != nil {
		return nil, err
	}
	end, start := q.end, time.Time{}
	var inc *incidents.Incident
	if q.incident != "" {
		d, err := s.Incident(ctx, q.incident)
		if err != nil {
			return nil, err
		}
		if d == nil {
			return nil, fmt.Errorf("%w %q", errNoIncident, q.incident)
		}
		inc = d.Incident
		if inc.End != nil && time.Since(*inc.End) > 5*time.Minute {
			end = inc.End.Add(10 * time.Minute)
		}
		start = inc.Start.Add(-time.Hour)
	}
	now := end.IsZero()
	if now {
		end = time.Now()
	}
	if start.IsZero() || end.Sub(start) < time.Hour {
		start = end.Add(-q.window)
	}
	if end.Sub(start) > 12*time.Hour {
		start = end.Add(-12 * time.Hour)
	}
	win := end.Sub(start)
	step := max(5*time.Minute, (win / 36).Truncate(time.Minute))
	end = end.Truncate(step)
	start = end.Add(-win).Truncate(step)
	n := int(end.Sub(start)/step) + 1
	g := &grid{s: s, ctx: ctx, start: start, end: end, step: step, n: n}
	out := &walkResp{Window: shortDur(win.Round(time.Minute)), Start: start, End: end, StepSec: int(step.Seconds()), Site: q.site, Incident: q.incident,
		Causes: []WalkCause{}, At: time.Now()}
	out.NotCovered = []string{
		"ISLs, FI uplinks, NetApp LIFs and nodes: no per-element series the walk can read; they show in BubbleUp and on the fabric pages.",
		"Datastores, devices, hosts, switches, clusters and NetApp aggregates have no metric of their own here: they are judged only by how many of their VMs are slow.",
	}
	vi := s.vmNameIndex(t)
	here := func(k string) bool {
		if q.site == "" {
			return true
		}
		vc, _ := splitVMKey(k)
		return vcAt[vc] == q.site
	}
	// The incident's VMs (its blast radius).
	var blastSet map[string]bool
	if inc != nil {
		vms, _, _ := idx.Blast(blastOf(inc, idx))
		blastSet = make(map[string]bool, len(vms))
		for _, v := range vms {
			blastSet[v.VC+"/"+v.Name] = true
		}
	}
	// The slow VMs: now, the cached slow set; for a past window, the VMs
	// whose latency peaked over the limit in it, confirmed on their series.
	var slow []string
	usedNow := false
	if now {
		ss, err := s.slowFor(t, false)
		if err != nil {
			return nil, err
		}
		for _, k := range ss.slow {
			if here(k) && (blastSet == nil || blastSet[k]) {
				slow = append(slow, k)
			}
		}
		usedNow = len(slow) > 0
	}
	vNorm := map[string]float64{}
	if st, err := s.stored(); err == nil {
		vNorm = vi.canon(st.vmW)
	}
	if !usedNow && (!now || blastSet != nil) {
		peak, err := s.instantAt(ctx, "max by (vc, vm) (max_over_time(sanset_vm_write_latency_ms["+strconv.Itoa(int(win.Seconds()))+"s]))", end, vmKeyOf)
		g.calls++
		if err != nil {
			return nil, err
		}
		peak = vi.canon(peak)
		for k, v := range peak {
			if v < lim().SlowMs || !here(k) || (blastSet != nil && !blastSet[k]) {
				continue
			}
			if b, ok := vNorm[k]; ok && v < lim().SlowRatio*b {
				continue
			}
			slow = append(slow, k)
		}
		sort.Slice(slow, func(i, j int) bool {
			return peak[slow[i]] > peak[slow[j]] || peak[slow[i]] == peak[slow[j]] && slow[i] < slow[j]
		})
	}
	if len(slow) > walkMaxVMs {
		slow, out.Capped = slow[:walkMaxVMs], true
	}
	if len(slow) == 0 {
		out.Verdict = "No slow VM in the window: nothing to walk from."
		out.TookMs = time.Since(t0).Milliseconds()
		return out, nil
	}
	from := -1 // now: the last point
	if !usedNow {
		from = 0
		if inc != nil {
			from = max(0, int(inc.Start.Sub(start)/step))
		}
	}
	return s.walkGraph(ctx, t, idx, out, g, slow, from, vNorm, here, q.site, t0)
}

// walkGraph builds the graph of the slow VMs (keys vc/name) and walks it.
// from: where the worst moment is searched from (-1: the last point).
func (s *Server) walkGraph(ctx context.Context, t *topology.Snapshot, idx *topology.Elements, out *walkResp, g *grid, slow []string, from int,
	vNorm map[string]float64, here func(string) bool, site string, t0 time.Time) (*walkResp, error) {
	vi := s.vmNameIndex(t)
	start, end, step, n := g.start, g.end, g.step, g.n
	tRead := time.Now()
	var readDur time.Duration
	// The VMs' latency over the window.
	stepW := "[" + strconv.Itoa(int(step.Seconds())) + "s]"
	vmSer := g.run("max by (vc, vm) (avg_over_time(sanset_vm_write_latency_ms"+vi.sel(slow)+stepW+"))", func(l map[string]string) string {
		return vi.resolve(vmKeyOf(l))
	})
	// Past window: keep the VMs slow at the worst moment.
	focus := n - 1
	if from >= 0 {
		var ss []analysis.Series
		for _, k := range slow {
			if x := vmSer[k]; x != nil {
				ss = append(ss, x)
			}
		}
		focus = analysis.WorstPoint(ss, from)
	}
	readDur += time.Since(tRead)
	tGraph := time.Now()
	// The graph: VMs and the elements on their paths.
	nodeID := map[string]int32{}
	var nodes []analysis.WalkNode
	addNode := func(key string) int32 {
		if id, ok := nodeID[key]; ok {
			return id
		}
		id := int32(len(nodes))
		nodeID[key] = id
		nodes = append(nodes, analysis.WalkNode{Key: key})
		return id
	}
	parents := map[int32]map[int32]bool{}
	link := func(c, p string) {
		if c == p || walkSkip[incidents.Kind(p)] {
			return
		}
		ci, pi := addNode(c), addNode(p)
		if parents[ci] == nil {
			parents[ci] = map[int32]bool{}
		}
		parents[ci][pi] = true
	}
	gp, err := t.GroupPorts(ctx)
	if err != nil {
		return nil, err
	}
	feAll := map[string]int{} // feport -> VMs on the groups zoned to it
	lunOn := map[string][]string{}
	hostDone := map[string]bool{}
	elDone := map[string]bool{}
	fabricOf := func(port string) string {
		for _, sw := range idx.Parents(port) {
			for _, f := range idx.Parents(sw) {
				if strings.HasPrefix(f, "fabric:") {
					return strings.TrimPrefix(f, "fabric:")
				}
			}
		}
		return ""
	}
	var upLinks func(el string)
	upLinks = func(el string) {
		if elDone[el] {
			return
		}
		elDone[el] = true
		k := incidents.Kind(el)
		if k == "sg" {
			arr, grp, _ := strings.Cut(incidents.Value(el), "/")
			ports := gp[topology.GroupKey{Array: arr, Group: grp}]
			for _, p := range ports {
				fe := "feport:" + arr + "/" + p
				link(el, fe)
				link(fe, "director:"+arr+"/"+topology.Director(p))
				feAll[fe] += idx.VMCount(el)
				upLinks("director:" + arr + "/" + topology.Director(p))
			}
			for _, p := range idx.Parents(el) {
				switch incidents.Kind(p) {
				case "director":
					if len(ports) > 0 {
						continue // through its FE ports
					}
				case "array":
					// Through the array's pool (SRP): the back end.
					link(el, "srp:"+arr)
					link("srp:"+arr, p)
					feAll["srp:"+arr] += idx.VMCount(el)
					upLinks(p)
					continue
				}
				link(el, p)
				upLinks(p)
			}
			return
		}
		for _, p := range idx.Parents(el) {
			link(el, p)
			upLinks(p)
		}
	}
	vmKeys := make([]string, 0, len(slow))
	for _, k := range slow {
		vc, name := splitVMKey(k)
		els := idx.OfVM(vc, name)
		if els == nil {
			continue
		}
		vk := "vm:" + k
		vmKeys = append(vmKeys, k)
		addNode(vk)
		var hostEl string
		for _, el := range els {
			switch incidents.Kind(el) {
			case "host":
				hostEl = el
				link(vk, el)
			case "ds":
				link(vk, el)
			case "lun":
				// Devices have no series here: the VM goes straight to what
				// each sits on (storage group, PowerFlex or NetApp volume),
				// which keeps the graph to a few thousand elements.
				ons, ok := lunOn[el]
				if !ok {
					for _, x := range idx.OfLUN(incidents.Value(el)) {
						switch incidents.Kind(x) {
						case "sg", "pfvol", "navol":
							ons = append(ons, x)
							upLinks(x)
						}
					}
					lunOn[el] = ons
				}
				for _, x := range ons {
					link(vk, x)
				}
			}
		}
		if hostEl != "" && !hostDone[hostEl] {
			hostDone[hostEl] = true
			upLinks(hostEl) // cluster
			hels := idx.OfHost(incidents.Value(hostEl))
			var fis, ports []string
			for _, x := range hels {
				switch incidents.Kind(x) {
				case "fi":
					fis = append(fis, x)
				case "port":
					ports = append(ports, x)
				}
			}
			for _, fi := range fis {
				link(hostEl, fi)
			}
			for _, p := range ports {
				// NPV: the host's login is on the FI's uplink port; the FI
				// of the same side stands between.
				via := hostEl
				f := fabricOf(p)
				for _, fi := range fis {
					if strings.HasSuffix(fi, "/"+f) {
						via = fi
					}
				}
				link(via, p)
				upLinks(p)
			}
		}
	}
	for c, ps := range parents {
		for p := range ps {
			nodes[c].Parents = append(nodes[c].Parents, p)
		}
		slices.Sort(nodes[c].Parents)
	}
	// Slow VMs under each element, and all VMs on it.
	mark := make([]int32, len(nodes))
	for i := range mark {
		mark[i] = -1
	}
	slowUnder := make([]int, len(nodes))
	vmAnc := make([][]int32, len(vmKeys)) // each slow VM's elements in the graph
	var stack []int32
	for i, k := range vmKeys {
		v := nodeID["vm:"+k]
		stack = append(stack[:0], nodes[v].Parents...)
		for len(stack) > 0 {
			x := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if mark[x] == v {
				continue
			}
			mark[x] = v
			slowUnder[x]++
			vmAnc[i] = append(vmAnc[i], x)
			stack = append(stack, nodes[x].Parents...)
		}
	}
	// The families, restricted to what the graph holds.
	arrays, systems, switches, naClusters := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	for key := range nodeID {
		v := incidents.Value(key)
		a, _, _ := strings.Cut(v, "/")
		switch incidents.Kind(key) {
		case "sg", "director", "feport", "array", "srp":
			arrays[a] = true
		case "pfvol", "pfpool":
			systems[a] = true
		case "port":
			switches[a] = true
		case "navol":
			naClusters[a] = true
		}
	}
	keysOf := func(m map[string]bool) []string {
		out := make([]string, 0, len(m))
		for k := range m {
			out = append(out, k)
		}
		slices.Sort(out)
		return out
	}
	avg := func(metric, sel string) string { return "avg_over_time(" + metric + sel + stepW + ")" }
	th := lim()
	var fams []walkMetric
	// A part of a composite: its value over its warning level, the
	// element's series the worst of its parts ("times its warning level").
	portKey := func(l map[string]string) string { return "port:" + l["instance"] + "/" + l["port"] }
	poolKey := func(l map[string]string) string { return "pfpool:" + l["system"] + "/" + l["pool"] }
	if len(arrays) > 0 {
		sel := "{array=~" + metricRE(keysOf(arrays)) + "}"
		fams = append(fams,
			walkMetric{name: "write latency", unit: "ms", query: "max by (array, id) (" + avg("sanset_powermax_storage_group_write_response_time", sel) + ")",
				key: func(l map[string]string) string { return "sg:" + l["array"] + "/" + l["id"] }, minSpread: 0.05},
			walkMetric{name: "busy", unit: "%", query: "max by (array, id) (" + avg("sanset_powermax_fe_director_percent_busy", sel) + ")",
				key: func(l map[string]string) string { return "director:" + l["array"] + "/" + l["id"] }, minSpread: 5, level: levelOf(th.DirBusyWarn, th.DirBusyBad)},
			walkMetric{name: "busy", unit: "%", query: "max by (array, id) (" + avg("sanset_powermax_fe_port_percent_busy", sel) + ")",
				key: func(l map[string]string) string { return "feport:" + l["array"] + "/" + l["id"] }, minSpread: 5, level: levelOf(th.FEBusyWarn, th.FEBusyBad)},
			walkMetric{name: "cache write pending", unit: "%", query: "max by (array) (" + avg("sanset_powermax_array_percent_cache_wp", sel) + ")",
				key: func(l map[string]string) string { return "array:" + l["array"] }, minSpread: 5, level: levelOf(wpWarn, wpBad)},
			walkMetric{name: "pool response time", unit: "ms", query: "max by (array) (" + avg("sanset_powermax_srp_response_time", sel) + ")",
				key: func(l map[string]string) string { return "srp:" + l["array"] }, minSpread: 0.1},
		)
	}
	if len(switches) > 0 {
		sel := "{instance=~" + metricRE(keysOf(switches)) + "}"
		// TxWait (slow drain, congestion), utilization (overload), CRC
		// errors (optics, cables) and credit loss: each over its warning level.
		fams = append(fams,
			walkMetric{part: "TxWait", query: "max by (instance, port) (" + counterStep("sanset_mds_port_txwait_total", sel) + ")", key: portKey,
				scale: 2.5e-6 / 900 * 100, warn: th.TxWaitWarn, bad: th.TxWaitBad},
			walkMetric{part: "utilization", query: "max by (instance, port) (" + avg("sanset_mds_port_utilization_ratio", sel) + ")", key: portKey,
				scale: 100, warn: th.PortWarn, bad: th.PortBad},
			walkMetric{part: "CRC errors", query: "max by (instance, port) (" + counterStep("sanset_mds_port_crc_errors_total", sel) + ")", key: portKey,
				scale: 1, warn: walkCRCWarn, bad: 10 * walkCRCWarn},
			walkMetric{part: "credit loss", query: "max by (instance, port) (" + counterStep("sanset_mds_port_credit_loss_total", sel) + ")", key: portKey,
				scale: 1, warn: 1, bad: 10},
		)
	}
	if len(systems) > 0 {
		sel := "{system=~" + metricRE(keysOf(systems)) + "}"
		fams = append(fams,
			walkMetric{name: "write latency", unit: "ms", query: "max by (system, volume) (" + avg("sanset_powerflex_volume_write_latency_ms", sel) + ")",
				key: func(l map[string]string) string { return "pfvol:" + l["system"] + "/" + l["volume"] }, minSpread: 0.05},
			// A pool: its slowest disk, rebuild, rebalance and degraded data.
			walkMetric{part: "slowest disk", query: "max by (system, pool) (" + avg("sanset_powerflex_sds_disk_write_latency_ms", sel) + ")", key: poolKey,
				scale: 1, warn: walkDiskWarnMs, bad: 4 * walkDiskWarnMs},
			walkMetric{part: "rebuild", query: "max by (system, pool) (" + avg("sanset_powerflex_pool_rebuild_bytes_per_second", sel) + ")", key: poolKey,
				scale: 1.0 / (1 << 20), warn: walkRebuildWarnMBs, bad: 4 * walkRebuildWarnMBs},
			walkMetric{part: "rebalance", query: "max by (system, pool) (" + avg("sanset_powerflex_pool_rebalance_bytes_per_second", sel) + ")", key: poolKey,
				scale: 1.0 / (1 << 20), warn: walkRebuildWarnMBs, bad: 4 * walkRebuildWarnMBs},
			walkMetric{part: "degraded data", query: "max by (system, pool) (" + avg("sanset_powerflex_pool_degraded_bytes", sel) + ")", key: poolKey,
				scale: 1.0 / (1 << 30), warn: walkDegradedWarnGB, bad: 100 * walkDegradedWarnGB},
		)
	}
	if len(naClusters) > 0 {
		sel := "{cluster=~" + metricRE(keysOf(naClusters)) + "}"
		fams = append(fams, walkMetric{name: "write latency", unit: "ms", query: "max by (cluster, svm, volume) (" + avg("lun_avg_write_latency", sel) + ")",
			key: func(l map[string]string) string { return "navol:" + l["cluster"] + "/" + l["svm"] + "/" + l["volume"] }, scale: 1.0 / 1000, minSpread: 0.05})
	}
	type famRes struct {
		f   walkMetric
		ser map[string]analysis.Series
	}
	graphDur := time.Since(tGraph)
	tRead = time.Now()
	res := make([]famRes, len(fams))
	var fns []func()
	gs := make([]grid, len(fams))
	for i, f := range fams {
		gs[i] = grid{s: s, ctx: ctx, start: start, end: end, step: step, n: n}
		fns = append(fns, func() {
			res[i] = famRes{f: f, ser: gs[i].run(f.query, f.key)}
		})
	}
	parallel(fns...)
	for i := range gs {
		g.calls += gs[i].calls
		g.errs = append(g.errs, gs[i].errs...)
	}
	out.Queries, out.Errors = g.calls, g.errs
	readDur += time.Since(tRead)
	tGraph = time.Now()
	st, _ := s.stored()
	metricOf := map[int32]walkMetric{}
	for _, fr := range res {
		for key, x := range fr.ser {
			id, ok := nodeID[key]
			if !ok {
				continue
			}
			if fr.f.scale != 0 {
				x = scaleSeries(x, fr.f.scale)
			}
			if fr.f.part != "" {
				// Composite: the worst part, each on one severity scale.
				x = sevSeries(x, fr.f.warn, fr.f.bad)
				m := metricOf[id]
				m.name, m.unit, m.minSpread, m.level = "severity", "", 0.05, func(v float64) float64 { return v }
				m.parts = append(m.parts, fr.f.part)
				metricOf[id] = m
				nodes[id].Series = maxSeries(nodes[id].Series, x)
				nodes[id].MinSpread, nodes[id].Level = m.minSpread, m.level
				continue
			}
			nodes[id].Series, nodes[id].MinSpread, nodes[id].Level = x, fr.f.minSpread, fr.f.level
			metricOf[id] = fr.f
			if st != nil {
				v := incidents.Value(key)
				a, r, _ := strings.Cut(v, "/")
				switch incidents.Kind(key) {
				case "sg":
					nodes[id].Normal = st.obj["sg\x00"+a+"\x00"+r]
				case "pfvol":
					nodes[id].Normal = st.obj["pflex\x00"+a+"\x00"+r]
				case "navol":
					nodes[id].Normal = st.obj["ontap\x00"+a+"\x00"+r]
				}
			}
		}
	}
	for _, k := range vmKeys {
		id := nodeID["vm:"+k]
		nodes[id].VM, nodes[id].Series, nodes[id].Normal, nodes[id].MinSpread = true, vmSer[k], vNorm[k], 0.05
	}
	for i := range nodes {
		if nodes[i].VM {
			continue
		}
		nodes[i].Slow = slowUnder[i]
		if k := incidents.Kind(nodes[i].Key); k == "feport" || k == "srp" {
			nodes[i].All = feAll[nodes[i].Key]
		} else {
			nodes[i].All = idx.VMCount(nodes[i].Key)
		}
		nodes[i].All = max(nodes[i].All, nodes[i].Slow)
	}
	graphDur += time.Since(tGraph)
	tWalk := time.Now()
	wr := analysis.Walk(nodes, analysis.WalkOpts{Focus: focus, Fold: []string{"director", "feport"}})
	out.ReadMs, out.GraphMs, out.WalkMs = readDur.Milliseconds(), graphDur.Milliseconds(), time.Since(tWalk).Milliseconds()
	out.SlowVMs, out.Elements, out.Edges, out.Iter, out.Converged = len(vmKeys), len(nodes)-len(vmKeys), wr.Edges, wr.Iter, wr.Converged
	out.Focus = start.Add(time.Duration(wr.Focus) * step)
	for i, it := range wr.Items[:min(5, len(wr.Items))] {
		c := walkCause(i+1, nodes[it.Members[0]], wr.Nodes[it.Members[0]], metricOf[it.Members[0]], len(vmKeys))
		if len(it.Members) > 1 {
			walkFold(&c, it, nodes, vmAnc, len(vmKeys))
		}
		out.Causes = append(out.Causes, c)
	}
	// BubbleUp on the same VMs.
	if ix, err := t.PathAttrs(ctx); err == nil {
		if site != "" {
			ix = ix.Restrict(here)
		}
		if b := ix.BubbleUp(vmKeys, analysis.BubbleOpts{}); len(b.Lifts) > 0 {
			l := b.Lifts[0]
			el := attrElement(l.Kind, l.Value)
			label, name, lk := walkName(el)
			if el == "" {
				label, name = cmpStr(attrLabel[l.Kind], l.Kind), l.Value
			}
			out.Bubble = &WalkCause{Element: el, Kind: incidents.Kind(el), Label: label, Name: name, Link: lk, SlowVMs: l.Slow, SlowPct: wround1(l.SlowPct), AllVMs: l.All}
			if len(out.Causes) > 0 {
				out.Agreement = walkAgree(out.Causes[0].Element, el, l.Same, nodes, nodeID)
			}
		}
	}
	if len(out.Causes) > 0 {
		c := out.Causes[0]
		out.Clear = c.Measured && c.Anomaly >= 0.5 || !c.Measured && c.OfItPct >= 80 && c.SlowVMs >= 3
	}
	out.Verdict = walkVerdict(out)
	out.TookMs = time.Since(t0).Milliseconds()
	return out, nil
}

func wround1(v float64) float64 { return math.Round(v*10) / 10 }

func fptr(v float64, digits float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	v = math.Round(v*digits) / digits
	return &v
}

func walkCause(rank int, n analysis.WalkNode, sc analysis.WalkScore, m walkMetric, slowN int) WalkCause {
	label, name, lk := walkName(n.Key)
	c := WalkCause{Rank: rank, Element: n.Key, Kind: incidents.Kind(n.Key), Label: label, Name: name, Link: lk,
		Score: math.Round(sc.Score*1000) / 1000, SlowVMs: n.Slow, AllVMs: n.All, Measured: sc.Measured, Anomaly: math.Round(sc.Anomaly*100) / 100}
	if slowN > 0 {
		c.SlowPct = wround1(100 * float64(n.Slow) / float64(slowN))
	}
	if n.All > 0 {
		c.OfItPct = wround1(100 * float64(n.Slow) / float64(n.All))
	}
	var why []string
	if len(m.parts) > 0 { // composite: "worst of TxWait, utilization ... (0.4 warning, 1 bad)"
		m.name, m.unit = "worst of "+strings.Join(m.parts, ", ")+" on a 0 to 1 scale (0.4 warning, 1 bad)", ""
	}
	if sc.Measured {
		c.Metric = strings.TrimSpace(m.name + " " + m.unit)
		c.Now, c.Z = fptr(sc.Hot, 100), fptr(sc.Z, 10)
		c.Normal = fptr(sc.Base, 100)
		c.Corr = fptr(sc.Corr, 100)
		switch {
		case c.Normal != nil && c.Now != nil:
			why = append(why, fmt.Sprintf("%s %s%s against %s normally", m.name, num2(*c.Now), unitSp(m.unit), num2(*c.Normal)))
		case c.Now != nil:
			why = append(why, fmt.Sprintf("%s %s%s", m.name, num2(*c.Now), unitSp(m.unit)))
		}
		if c.Corr != nil {
			why = append(why, fmt.Sprintf("moves with the latency below it (%.2f)", *c.Corr))
		}
	} else {
		why = append(why, "no metric of its own: judged by its slow VMs")
	}
	c.why = strings.Join(why, ", ")
	c.Text = fmt.Sprintf("%s %s: %d of the slow VMs (%.0f%%) run through it, %.0f%% of its VMs are slow; %s.", label, name, n.Slow, c.SlowPct, c.OfItPct, strings.Join(why, ", "))
	return c
}

// unitSp writes "81%" and "7.3 ms" the usual way.
func unitSp(u string) string {
	if u == "%" || u == "" {
		return u
	}
	return " " + u
}

func num2(v float64) string {
	if math.Abs(v) >= 10 {
		return strconv.FormatFloat(math.Round(v), 'f', -1, 64)
	}
	return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64)
}

// walkFold makes one cause of folded siblings: "FE directors FA-1D,
// FA-2D on PowerMax 0412", the score their sum, the slow VMs behind any of them.
func walkFold(c *WalkCause, it analysis.WalkItem, nodes []analysis.WalkNode, vmAnc [][]int32, slowN int) {
	in := map[int32]bool{}
	var names []string
	on := ""
	for _, id := range it.Members {
		in[id] = true
		c.Members = append(c.Members, nodes[id].Key)
		_, name, _ := walkName(nodes[id].Key)
		n, o, ok := strings.Cut(name, " on ")
		if ok {
			on = o
		}
		names = append(names, n)
	}
	c.Score = math.Round(it.Score*1000) / 1000
	c.Label += "s"
	c.Name = strings.Join(names, ", ")
	if on != "" {
		c.Name += " on " + on
	}
	slow := 0
	for _, anc := range vmAnc {
		for _, x := range anc {
			if in[x] {
				slow++
				break
			}
		}
	}
	c.SlowVMs = slow
	if slowN > 0 {
		c.SlowPct = wround1(100 * float64(slow) / float64(slowN))
	}
	c.AllVMs, c.OfItPct = 0, 0
	c.Text = fmt.Sprintf("%s %s, each off on its own: %d of the slow VMs (%.0f%%) run through one of them; %s: %s.", c.Label, c.Name, slow, c.SlowPct, names[0], c.why)
}

// attrElement turns a BubbleUp attribute into an element key ("" when the
// walk has no such element: HBA driver, firmware, ISLs, ONTAP node).
func attrElement(kind, v string) string {
	switch kind {
	case topology.AttrHost:
		return "host:" + v
	case topology.AttrCluster:
		return "cluster:" + v
	case topology.AttrDatastore:
		return "ds:" + v
	case topology.AttrSwitch:
		return "switch:" + v
	case topology.AttrArray:
		return "array:" + v
	case topology.AttrDirector, topology.AttrFEPort:
		a, p, _ := strings.Cut(v, " ")
		if kind == topology.AttrDirector {
			return "director:" + a + "/" + p
		}
		return "feport:" + a + "/" + p
	case topology.AttrSG:
		return "sg:" + v
	case topology.AttrPFSystem:
		return "pfsystem:" + v
	case topology.AttrPFPool:
		return "pfpool:" + v
	case topology.AttrONTAP:
		return "ontap:" + v
	case topology.AttrONTAPAggr:
		return "aggr:" + v
	case topology.AttrFI:
		// "domain FI-A" -> "fi:domain/A"
		if i := strings.LastIndex(v, " FI-"); i > 0 {
			return "fi:" + v[:i] + "/" + v[i+4:]
		}
	}
	return ""
}

// walkAgree compares the walk's first element with BubbleUp's: agree
// (the same, or one of the values with exactly its VMs), near (one is
// above the other on the path), differ.
func walkAgree(top, bubble string, same []string, nodes []analysis.WalkNode, id map[string]int32) string {
	if bubble == "" {
		return "differ"
	}
	if top == bubble {
		return "agree"
	}
	for _, x := range same {
		k, v, _ := strings.Cut(x, " ")
		if attrElement(k, v) == top {
			return "agree"
		}
	}
	above := func(a, b string) bool { // b is above a
		ia, ok := id[a]
		ib, ok2 := id[b]
		if !ok || !ok2 {
			return false
		}
		seen := map[int32]bool{}
		st := slices.Clone(nodes[ia].Parents)
		for len(st) > 0 {
			x := st[len(st)-1]
			st = st[:len(st)-1]
			if x == ib {
				return true
			}
			if !seen[x] {
				seen[x] = true
				st = append(st, nodes[x].Parents...)
			}
		}
		return false
	}
	if above(top, bubble) || above(bubble, top) {
		return "near"
	}
	return "differ"
}

func walkVerdict(o *walkResp) string {
	if len(o.Causes) == 0 {
		return "No element stands out on the slow VMs' paths."
	}
	c := o.Causes[0]
	if !o.Clear {
		return fmt.Sprintf("Nothing on the slow VMs' SAN paths is clearly off (the walk leans to %s %s, which is near normal): look at the VMs and hosts themselves, or at what the walk cannot see (ISLs, FI uplinks, NetApp LIFs).", c.Label, c.Name)
	}
	v := fmt.Sprintf("Most likely: %s %s (%.0f%% of the walk; %d of %d slow VMs behind it).", c.Label, c.Name, 100*c.Score, c.SlowVMs, o.SlowVMs)
	if len(o.Causes) > 1 && o.Causes[1].Score > 0.8*c.Score {
		v += fmt.Sprintf(" Close second: %s %s.", o.Causes[1].Label, o.Causes[1].Name)
	}
	if o.Bubble != nil {
		switch o.Agreement {
		case "agree":
			v += " BubbleUp points at the same element."
		case "near":
			v += fmt.Sprintf(" BubbleUp points at %s %s, on the same path.", o.Bubble.Label, o.Bubble.Name)
		default:
			v += fmt.Sprintf(" BubbleUp points elsewhere (%s %s): check both.", o.Bubble.Label, o.Bubble.Name)
		}
	}
	return v + " A ranking, not proof: open the element to confirm."
}
