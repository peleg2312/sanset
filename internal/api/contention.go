package api

// Who is hurting it (docs/contention.md): for one slow object over a window,
// self-inflicted (its own IOPS, MB/s or I/O size rose with its latency) or
// contention (its load flat, latency up). For contention, up to 5 objects
// that share a path element with it (front-end director, array pool,
// PowerFlex pool, ONTAP aggregate, the host's HBAs) whose load rose in the
// same window, ranked by which changed first and by correlation with its
// latency.
//
// Bounded: 4 to 8 query_range calls at a 5-minute step, candidates picked
// from the topology before any query (the groups on the same array, the
// volumes of the same pool or aggregate, the VMs on the same host), cached
// one minute per object and window.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/analysis"
	"github.com/peleg2312/sanset/internal/topology"
)

// ContSuspect is a neighbour whose load rose with the victim's latency.
type ContSuspect struct {
	Name, Kind, Shared string
	Link               string     `json:",omitempty"`
	Corr               float64    // correlation of its IOPS with the victim's latency
	Rise               float64    // its IOPS after / before its change
	Before, After      float64    // its IOPS before and after
	ChangedAt          *time.Time `json:",omitempty"`
	First              bool       // it changed before (or with) the victim's latency
	LeadMin            float64    // minutes before the victim's latency rose (negative: after)
	// The busiest VM on a suspect volume or group (obj_netapp.go): who drives its load.
	TopVM, TopVMLink string  `json:",omitempty"`
	TopVMIOPS        float64 `json:",omitempty"`
	// Unit of Before and After: IOPS, or MB/s when its MB/s rose more than its
	// IOPS (a writer of large blocks, a backup). Key is the object as the
	// metrics name it (svm/volume/lun, svm/volume, array/sg, system/volume).
	Unit string `json:",omitempty"`
	Key  string `json:",omitempty"`
}

// contentionResp is GET /api/contention.
type contentionResp struct {
	Kind, Object string // what was asked about, for people
	Window       string
	Start, End   time.Time
	StepSec      int
	// Verdict: self | contention | unclear | steady | nodata.
	Verdict, Title, Detail      string
	LatencyBefore, LatencyAfter *float64   `json:",omitempty"`
	ChangedAt                   *time.Time `json:",omitempty"`
	SelfRise, SelfCorr          *float64   `json:",omitempty"`
	SelfSizeRise                *float64   `json:",omitempty"` // average I/O size after / before
	Suspects                    []ContSuspect
	Candidates                  int      // neighbours compared
	Queries                     int      // query_range calls made
	Errors                      []string `json:",omitempty"`
	NotCovered                  []string
	// Where the object lives, for the culprit lookup (diagnose_culprit.go).
	Cluster, Array, System string `json:",omitempty"`
}

// contReq names the victim.
type contReq struct {
	kind              string // vm | sg | pf-volume | na-lun
	vc, name          string // vm
	array, sg         string // sg
	system, volume    string // pf-volume (volume), na-lun (volume)
	cluster, svm, lun string // na-lun
	window            time.Duration
	end               time.Time // zero: now
}

func (c contReq) key() string {
	end := ""
	if !c.end.IsZero() {
		end = strconv.FormatInt(c.end.Truncate(5*time.Minute).Unix(), 10)
	}
	return strings.Join([]string{c.kind, c.vc, c.name, c.array, c.sg, c.system, c.volume, c.cluster, c.svm, c.lun, c.window.String(), end}, "|")
}

var contWindows = map[string]time.Duration{"1h": time.Hour, "3h": 3 * time.Hour, "6h": 6 * time.Hour, "12h": 12 * time.Hour}

func contReqOf(r *http.Request) (contReq, error) {
	q := r.URL.Query()
	c := contReq{kind: q.Get("kind"), vc: q.Get("vc"), name: q.Get("name"), array: q.Get("array"), sg: q.Get("sg"),
		system: q.Get("system"), volume: q.Get("volume"), cluster: q.Get("cluster"), svm: q.Get("svm"), lun: q.Get("lun"), window: 3 * time.Hour}
	if w := q.Get("window"); w != "" {
		d, ok := contWindows[w]
		if !ok {
			return c, errors.New("window: one of 1h, 3h, 6h, 12h")
		}
		c.window = d
	}
	if e := q.Get("end"); e != "" {
		t, err := parseEnd(e)
		if err != nil {
			return c, err
		}
		if time.Since(t) > 5*time.Minute { // a past window (incident, ticket); else now
			c.end = t
		}
	}
	switch c.kind {
	case "vm":
		if c.name == "" {
			return c, errors.New("vm: name (and vc) needed")
		}
	case "sg":
		if c.array == "" || c.sg == "" {
			return c, errors.New("sg: array and sg needed")
		}
	case "pf-volume":
		if c.system == "" || c.volume == "" {
			return c, errors.New("pf-volume: system and volume needed")
		}
	case "na-lun":
		if c.cluster == "" || c.volume == "" || c.lun == "" {
			return c, errors.New("na-lun: cluster, svm, volume and lun needed")
		}
	default:
		return c, errors.New("kind: one of vm, sg, pf-volume, na-lun")
	}
	return c, nil
}

// parseEnd reads a window end: RFC 3339 or Unix seconds, within the last 30 days.
func parseEnd(v string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		n, nerr := strconv.ParseInt(v, 10, 64)
		if nerr != nil {
			return t, errors.New("end: RFC 3339 time or Unix seconds")
		}
		t = time.Unix(n, 0)
	}
	if t.After(time.Now()) || time.Since(t) > 30*24*time.Hour {
		return t, errors.New("end: within the last 30 days")
	}
	return t, nil
}

func (s *Server) contention(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	c, err := contReqOf(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	if s.gameBlind { // a detective game day: "who is hurting it" would name the answer
		writeJSON(w, contentionResp{Verdict: "nodata", Suspects: []ContSuspect{}, NotCovered: []string{}})
		return
	}
	out, err := s.contentionFor(ref.Snap, c)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, out)
}

// grid runs a range query and lays each series on the window's grid (NaN where missing).
type grid struct {
	s          *Server
	ctx        context.Context
	start, end time.Time
	step       time.Duration
	n          int
	calls      int
	errs       []string
}

func (g *grid) run(q string, key func(map[string]string) string) map[string]analysis.Series {
	g.calls++
	ser, err := g.s.Metrics.QueryRange(g.ctx, q, g.start, g.end, g.step)
	if err != nil {
		g.errs = append(g.errs, err.Error())
		return nil
	}
	out := map[string]analysis.Series{}
	for _, x := range ser {
		k := key(x.Labels)
		row, ok := out[k]
		if !ok {
			row = make(analysis.Series, g.n)
			for i := range row {
				row[i] = math.NaN()
			}
			out[k] = row
		}
		for _, p := range x.Points {
			i := int(math.Round((p[0] - float64(g.start.Unix())) / g.step.Seconds()))
			if i >= 0 && i < g.n && !math.IsNaN(p[1]) {
				if math.IsNaN(row[i]) {
					row[i] = p[1]
				} else {
					row[i] = math.Max(row[i], p[1]) // two series on one key (max by)
				}
			}
		}
	}
	return out
}

func one(map[string]string) string { return "" }

// sumSeries adds b into a point by point (NaN + x = x).
func sumSeries(a, b analysis.Series) analysis.Series {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	out := make(analysis.Series, len(a))
	for i := range a {
		switch {
		case math.IsNaN(a[i]):
			out[i] = b[i]
		case math.IsNaN(b[i]):
			out[i] = a[i]
		default:
			out[i] = a[i] + b[i]
		}
	}
	return out
}

func scaleSeries(a analysis.Series, f float64) analysis.Series {
	out := make(analysis.Series, len(a))
	for i, v := range a {
		out[i] = v * f
	}
	return out
}

func (s *Server) loadContention(ctx context.Context, t *topology.Snapshot, c contReq) (*contentionResp, error) {
	end := c.end
	if end.IsZero() {
		end = time.Now()
	}
	step := max(5*time.Minute, c.window/36)
	end = end.Truncate(step)
	start := end.Add(-c.window)
	g := &grid{s: s, ctx: ctx, start: start, end: end, step: step, n: int(c.window/step) + 1}
	out := &contentionResp{Kind: c.kind, Window: shortDur(c.window), Start: start, End: end, StepSec: int(step.Seconds()), Suspects: []ContSuspect{}}
	out.Cluster, out.Array, out.System = c.cluster, c.array, c.system
	win := "[" + strconv.Itoa(int(step.Seconds())) + "s]"
	avg := func(metric, sel string) string { return "avg_over_time(" + metric + sel + win + ")" }
	var lat analysis.Series
	var self analysis.Load
	var cands []analysis.Candidate
	switch c.kind {
	case "sg":
		out.Object = c.sg + " on " + arrayName(c.array)
		lat, self, cands = s.sgContention(ctx, t, g, avg, c.array, []string{c.sg})
	case "vm":
		vi := s.vmNameIndex(t)
		vc := c.vc
		if vc == "" {
			vc = vi[c.name]
		}
		out.Object = c.name
		sel := vi.sel1(vc, c.name)
		lat = g.run("max("+avg("sanset_vm_write_latency_ms", sel)+")", one)[""]
		self.IOPS = sumSeries(g.run("max("+avg("sanset_vm_write_iops", sel)+")", one)[""], g.run("max("+avg("sanset_vm_read_iops", sel)+")", one)[""])
		kb := sumSeries(g.run("max("+avg("sanset_vm_write_kbps", sel)+")", one)[""], g.run("max("+avg("sanset_vm_read_kbps", sel)+")", one)[""])
		if kb != nil {
			self.MBs = scaleSeries(kb, 1.0/1024)
		}
		cands = s.vmCandidates(ctx, t, g, avg, vi, vc, c.name)
	case "pf-volume":
		out.Object = c.volume + " on " + c.system
		sel := fmt.Sprintf("{system=%q,volume=%q}", c.system, c.volume)
		ser, poolErr := g.s.Metrics.QueryRange(ctx, "max by (pool) ("+avg("sanset_powerflex_volume_write_latency_ms", sel)+")", start, end, step)
		g.calls++
		pool := ""
		for _, x := range ser {
			pool = x.Labels["pool"]
		}
		lat = maxSeries(g.run("max("+avg("sanset_powerflex_volume_write_latency_ms", sel)+")", one)[""],
			g.run("max("+avg("sanset_powerflex_volume_read_latency_ms", sel)+")", one)[""])
		self.IOPS = sumSeries(g.run("sum("+avg("sanset_powerflex_volume_write_iops", sel)+")", one)[""], g.run("sum("+avg("sanset_powerflex_volume_read_iops", sel)+")", one)[""])
		if b := sumSeries(g.run("sum("+avg("sanset_powerflex_volume_write_bytes_per_second", sel)+")", one)[""], g.run("sum("+avg("sanset_powerflex_volume_read_bytes_per_second", sel)+")", one)[""]); b != nil {
			self.MBs = scaleSeries(b, 1.0/(1<<20))
		}
		if pool != "" {
			ps := fmt.Sprintf("{system=%q,pool=%q}", c.system, pool)
			byVol := func(l map[string]string) string { return l["volume"] }
			// Reads + writes, as the volume page's IOPS (write IOPS alone read as "IOPS" disagreed with it).
			rio := g.run("max by (volume) ("+avg("sanset_powerflex_volume_read_iops", ps)+")", byVol)
			for v, io := range g.run("max by (volume) ("+avg("sanset_powerflex_volume_write_iops", ps)+")", byVol) {
				io = sumSeries(io, rio[v])
				if v != c.volume {
					cands = append(cands, analysis.Candidate{Name: v, Kind: "pf-volume", Shared: "PowerFlex pool " + pool, Load: analysis.Load{IOPS: io}})
				}
			}
			// MB/s too: a volume writing large blocks fills the pool without many IOPS.
			wb, rb := g.run("max by (volume) ("+avg("sanset_powerflex_volume_write_bytes_per_second", ps)+")", byVol), g.run("max by (volume) ("+avg("sanset_powerflex_volume_read_bytes_per_second", ps)+")", byVol)
			for v, b := range wb {
				if v != c.volume {
					cands = append(cands, analysis.Candidate{Name: v, Kind: "pf-volume", Shared: "PowerFlex pool " + pool, Load: analysis.Load{MBs: scaleSeries(sumSeries(b, rb[v]), 1.0/(1<<20))}, Unit: "MB/s"})
				}
			}
		} else if poolErr != nil {
			out.Errors = append(out.Errors, "the volume's pool is not readable now ("+poolErr.Error()+"): no neighbours compared")
		} else {
			out.Errors = append(out.Errors, "the volume's pool is not in its metrics: no neighbours compared")
		}
	case "na-lun":
		out.Object = c.lun + " in " + c.cluster + "/" + c.svm + "/" + c.volume
		sel := naExactSel(c.cluster, c.svm, "volume="+strconv.Quote(c.volume), "lun="+strconv.Quote(c.lun))
		// Harvest gives µs: divide in the query, as every other NetApp latency read does (the demo's
		// fake metrics answer in ms and ignore the arithmetic, so a Go-side divide showed 0.0 ms there).
		lat = maxSeries(g.run("max"+latAlt("lun_avg_write_latency", func(m string) string { return avg(m, sel) })+" / 1000", one)[""],
			g.run("max"+latAlt("lun_avg_read_latency", func(m string) string { return avg(m, sel) })+" / 1000", one)[""]) // a read storm slows reads first
		self.IOPS = g.run("sum(max by ("+naLUNBy+") "+naOps(func(m string) string { return avg(m, sel) })+")", one)[""] // each LUN once (two pollers)
		if b := sumSeries(g.run("max("+avg("lun_write_data", sel)+")", one)[""], g.run("max("+avg("lun_read_data", sel)+")", one)[""]); b != nil {
			self.MBs = scaleSeries(b, 1.0/(1<<20))
		}
		cands = s.naCandidates(ctx, g, avg, c)
	}
	out.Candidates = len(cands)
	// Top 10: a neighbour can come twice (its IOPS and its MB/s); describeContention keeps each once.
	a := analysis.Attribute(lat, self, cands, analysis.AttribOpts{Top: 10})
	out.Queries, out.Errors = g.calls, append(out.Errors, g.errs...)
	describeContention(out, a, g)
	if c.kind == "na-lun" {
		s.naSuspectVMs(ctx, t, c.cluster, out) // volume pages and the VM behind each (obj_netapp.go)
		s.naQoSContention(ctx, c, out)         // a QoS cap explains a rise no neighbour does (obj_netapp.go)
	}
	if out.Verdict == "nodata" {
		out.Title, out.Detail = nodataText(lat, g.step)
	}
	out.NotCovered = []string{
		"ISLs, FI uplinks and per-path I/O: SANset has no per-object load on them, so neighbours there are not compared (the noisy neighbours page shows busy ISLs).",
	}
	return out, nil
}

// sgContention: the groups' write response time and load on one array.
// Every other group on the array is a candidate: it shares the pool (SRP),
// and those whose hosts reach the same director share the front end too.
func (s *Server) sgContention(ctx context.Context, t *topology.Snapshot, g *grid, avg func(string, string) string, array string, own []string) (lat analysis.Series, self analysis.Load, cands []analysis.Candidate) {
	gsel := fmt.Sprintf("{array=%q,id=~%s}", array, metricRE(own))
	lat = maxSeries(g.run("max("+avg("sanset_powermax_storage_group_write_response_time", gsel)+")", one)[""],
		g.run("max("+avg("sanset_powermax_storage_group_read_response_time", gsel)+")", one)[""]) // reads that miss the cache slow it too
	self.IOPS = g.run("max("+avg("sanset_powermax_storage_group_host_ios", gsel)+")", one)[""]
	self.MBs = g.run("max("+avg("sanset_powermax_storage_group_host_mbs", gsel)+")", one)[""]
	return lat, self, s.sgCandidates(ctx, t, g, avg, array, own)
}

// sgCandidates: one query for the IOPS of every group on the array.
func (s *Server) sgCandidates(ctx context.Context, t *topology.Snapshot, g *grid, avg func(string, string) string, array string, own []string) (cands []analysis.Candidate) {
	ownSet := map[string]bool{}
	for _, x := range own {
		ownSet[x] = true
	}
	byID := func(l map[string]string) string { return l["id"] }
	ios := g.run("max by (id) ("+avg("sanset_powermax_storage_group_host_ios", fmt.Sprintf("{array=%q}", array))+")", byID)
	mbs := g.run("max by (id) ("+avg("sanset_powermax_storage_group_host_mbs", fmt.Sprintf("{array=%q}", array))+")", byID)
	dirs := map[string]map[string]bool{}
	if t != nil {
		if gp, err := t.GroupPorts(ctx); err == nil {
			for k, ports := range gp {
				if k.Array != array {
					continue
				}
				dirs[k.Group] = map[string]bool{}
				for _, p := range ports {
					dirs[k.Group][topology.Director(p)] = true
				}
			}
		}
	}
	mine := map[string]bool{}
	for x := range ownSet {
		for d := range dirs[x] {
			mine[d] = true
		}
	}
	for id, io := range ios {
		if ownSet[id] {
			continue
		}
		shared := "pool (SRP) on " + array
		var common []string
		for d := range dirs[id] {
			if mine[d] {
				common = append(common, d)
			}
		}
		if len(common) > 0 {
			sort.Strings(common)
			shared = "director " + strings.Join(common, ", ")
		}
		cands = append(cands, analysis.Candidate{Name: id + " on " + array, Kind: "sg", Shared: shared, Load: analysis.Load{IOPS: io}})
		if mb := mbs[id]; mb != nil { // a group writing 2 GB/s of large blocks fills the cache with few IOPS
			cands = append(cands, analysis.Candidate{Name: id + " on " + array, Kind: "sg", Shared: shared, Load: analysis.Load{MBs: mb}, Unit: "MB/s"})
		}
	}
	return cands
}

// vmCandidates: the groups on the VM's arrays (pool, director) and the
// other VMs on its host (its HBAs).
func (s *Server) vmCandidates(ctx context.Context, t *topology.Snapshot, g *grid, avg func(string, string) string, vi vmIndex, vc, name string) []analysis.Candidate {
	var cands []analysis.Candidate
	if t == nil {
		return nil
	}
	ix, err := t.PathAttrs(ctx)
	if err != nil {
		return nil
	}
	id := ix.ItemID(vmKey(vc, name))
	if id < 0 {
		return nil
	}
	groups := map[string][]string{}
	host := ""
	for _, a := range ix.Attrs[id] {
		switch ix.Kinds[ix.KindOf[a]] {
		case topology.AttrSG:
			arr, sg, _ := strings.Cut(ix.Values[a], "/")
			groups[arr] = append(groups[arr], sg)
		case topology.AttrHost:
			host = ix.Values[a]
		}
	}
	arrays := make([]string, 0, len(groups))
	for a := range groups {
		arrays = append(arrays, a)
	}
	sort.Strings(arrays)
	for _, arr := range arrays[:min(2, len(arrays))] { // at most two arrays: bounded queries
		// sgCandidates names each "group on serial" already: Suspects below shows the
		// array as every page names one and keeps the serial for the link.
		cands = append(cands, s.sgCandidates(ctx, t, g, avg, arr, groups[arr])...)
	}
	if host != "" {
		hvc, hn := splitVMKey(host)
		if h, err := t.Host(ctx, hvc, hn); err == nil {
			var keys []string
			for _, n := range h.VMNames {
				if n != name {
					keys = append(keys, vmKey(hvc, n))
				}
			}
			if len(keys) > 0 && len(keys) <= 200 {
				io := g.run("max by (vc, vm) ("+avg("sanset_vm_write_iops", vi.sel(keys))+")", vmKeyOf)
				want := map[string]bool{}
				for _, k := range keys {
					want[k] = true
				}
				for k, v := range io {
					if k = vi.resolve(k); want[k] {
						cands = append(cands, analysis.Candidate{Name: k, Kind: "vm", Shared: "host " + hn + " (its HBAs)", Load: analysis.Load{IOPS: v}})
					}
				}
			}
		}
	}
	return cands
}

// naCandidates: the other volumes on the LUN's aggregate, and every other
// LUN on its node (its own volume's siblings first): a back-to-back CP, a
// busy node CPU or busy disks come from whoever writes or sends commands on
// that node, often another LUN of the same volume. Each by IOPS and by MB/s.
func (s *Server) naCandidates(ctx context.Context, g *grid, avg func(string, string) string, c contReq) []analysis.Candidate {
	cl := fmt.Sprintf("{cluster=%q}", c.cluster)
	vk := func(l map[string]string) string { return orStr(l["svm"], l["vserver"]) + "/" + l["volume"] }
	g.calls++
	aggrOf, nodeOf := map[string]string{}, map[string]string{}
	ser, err := s.Metrics.QueryRange(ctx, "max by (svm, volume, aggr, node) (last_over_time(volume_labels"+cl+"[2h]))", g.end, g.end, time.Minute)
	if err != nil {
		g.errs = append(g.errs, err.Error())
		return nil
	}
	for _, x := range ser {
		aggrOf[vk(x.Labels)] = x.Labels["aggr"]
		if n := x.Labels["node"]; n != "" {
			nodeOf[vk(x.Labels)] = n
		}
	}
	own := c.svm + "/" + c.volume
	mine, myNode := aggrOf[own], nodeOf[own]
	if mine == "" {
		g.errs = append(g.errs, "the volume's aggregate is not in Harvest's volume_labels: no neighbours compared")
		return nil
	}
	var cands []analysis.Candidate
	for k, io := range g.run("sum by (svm, volume) (max by ("+naLUNBy+") "+naOps(func(m string) string { return avg(m, cl) })+")", vk) { // each LUN once (two pollers)
		if k == own || aggrOf[k] != mine {
			continue
		}
		cands = append(cands, analysis.Candidate{Name: k, Kind: "na-volume", Shared: "aggregate " + mine, Load: analysis.Load{IOPS: io}})
	}
	// The LUNs of the volumes on this node (or on this aggregate when
	// volume_labels has no node): by IOPS and by MB/s.
	var vols []string
	for k := range aggrOf {
		if aggrOf[k] == mine || myNode != "" && nodeOf[k] == myNode {
			_, v, _ := strings.Cut(k, "/")
			vols = append(vols, v)
		}
	}
	if len(vols) == 0 || len(vols) > 2000 {
		return cands
	}
	slices.Sort(vols)
	vols = slices.Compact(vols)
	ls := fmt.Sprintf("{cluster=%q,volume=~%s}", c.cluster, metricRE(vols))
	lk := func(l map[string]string) string { return vk(l) + "/" + l["lun"] }
	shared := func(k string) string {
		v := k[:strings.LastIndex(k, "/")]
		switch {
		case v == own:
			return "volume " + c.volume
		case aggrOf[v] == mine:
			return "aggregate " + mine
		}
		return "node " + myNode
	}
	ownKey := own + "/" + c.lun
	ios := g.run("max by ("+naLUNBy+") "+naOps(func(m string) string { return avg(m, ls) }), lk)
	wd, rd := g.run("max by ("+naLUNBy+") ("+avg("lun_write_data", ls)+")", lk), g.run("max by ("+naLUNBy+") ("+avg("lun_read_data", ls)+")", lk)
	volMB := map[string]analysis.Series{}
	for k, io := range ios {
		if k == ownKey || strings.HasSuffix(k, "/") {
			continue
		}
		cands = append(cands, analysis.Candidate{Name: k, Kind: "na-lun", Shared: shared(k), Load: analysis.Load{IOPS: io}})
	}
	for k, b := range wd {
		mb := scaleSeries(sumSeries(b, rd[k]), 1.0/(1<<20))
		v := k[:max(0, strings.LastIndex(k, "/"))]
		volMB[v] = sumSeries(volMB[v], mb)
		if k == ownKey || strings.HasSuffix(k, "/") {
			continue
		}
		cands = append(cands, analysis.Candidate{Name: k, Kind: "na-lun", Shared: shared(k), Load: analysis.Load{MBs: mb}, Unit: "MB/s"})
	}
	for v, mb := range volMB {
		if v != own && aggrOf[v] == mine {
			cands = append(cands, analysis.Candidate{Name: v, Kind: "na-volume", Shared: "aggregate " + mine, Load: analysis.Load{MBs: mb}, Unit: "MB/s"})
		}
	}
	return cands
}

// describeContention fills the verdict lines from the attribution.
func describeContention(out *contentionResp, a analysis.Attribution, g *grid) {
	out.Verdict = a.Verdict
	at := func(i int) *time.Time {
		if i < 0 {
			return nil
		}
		x := g.start.Add(time.Duration(i) * g.step)
		return &x
	}
	fp := func(v float64) *float64 {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil
		}
		return &v
	}
	sh := a.LatencyShift
	if sh.At >= 0 {
		out.LatencyBefore, out.LatencyAfter, out.ChangedAt = fp(sh.Before), fp(sh.After), at(sh.At)
	}
	out.SelfRise, out.SelfCorr = fp(a.SelfRise), fp(a.SelfCorr)
	if a.SelfSizeRise > 0 {
		out.SelfSizeRise = fp(a.SelfSizeRise)
	}
	seen := map[string]bool{}
	for _, x := range a.Suspects {
		if seen[x.Kind+"|"+x.Name] || len(out.Suspects) >= 5 { // its IOPS and its MB/s: the better ranked one
			continue
		}
		seen[x.Kind+"|"+x.Name] = true
		cs := ContSuspect{Name: x.Name, Kind: x.Kind, Shared: x.Shared, Corr: x.Corr, Rise: x.Rise, Before: x.Before, After: x.After,
			ChangedAt: at(x.ChangedAt), First: x.First, LeadMin: float64(x.LeadSteps) * g.step.Minutes(), Key: x.Name, Unit: x.Unit}
		if cs.Unit == "" {
			cs.Unit = "IOPS"
		}
		if x.Kind == "na-lun" { // svm/volume/lun: shown as "ds_na_08 (volume vol_ds_na_g2)", linked to its volume
			if i := strings.LastIndex(x.Name, "/"); i > 0 {
				sv, l := x.Name[:i], x.Name[i+1:]
				_, v, _ := strings.Cut(sv, "/")
				cs.Name = l + " (volume " + v + ")"
			}
		}
		if x.Kind == "vm" {
			// "vc/name": linked to the VM's page, shown by its name.
			if vc, n := splitVMKey(x.Name); n != "" {
				cs.Link, cs.Name = "/vms/"+url.PathEscape(vc)+"/"+url.PathEscape(n), n
			}
		}
		if x.Kind == "sg" {
			if name, arr, ok := strings.Cut(x.Name, " on "); ok {
				// Shown as every page names an array ("PowerMax 000120000005"); the link keeps the serial.
				cs.Link, cs.Name = objHref("pmax-sg", "array", arr, "sg", name), name+" on "+arrayName(arr)
			}
		}
		out.Suspects = append(out.Suspects, cs)
	}
	when := ""
	if out.ChangedAt != nil {
		when = " at " + out.ChangedAt.Format("15:04")
	}
	rose := ""
	if out.LatencyBefore != nil && out.LatencyAfter != nil {
		rose = fmt.Sprintf("Latency rose from %s to %s%s", msText(out.LatencyBefore), msText(out.LatencyAfter), when)
	}
	switch a.Verdict {
	case "nodata":
		out.Title = "No latency series for it in this window"
	case "steady":
		out.Title = "No rise in latency in the last " + shortDur(g.end.Sub(g.start))
		out.Detail = "Nothing to attribute: its latency did not step up in this window."
	case "self":
		out.Title = "Self-inflicted: its own load rose with its latency"
		what := ""
		if out.SelfRise != nil {
			what = fmt.Sprintf(" its IOPS went %s", ratioText(*out.SelfRise))
		}
		if out.SelfSizeRise != nil && *out.SelfSizeRise >= 1.3 {
			what += fmt.Sprintf(", its average I/O size %s", ratioText(*out.SelfSizeRise))
		}
		out.Detail = rose + ";" + what + ". Look at what it runs (a job, a backup, a batch), not at the neighbours."
	case "contention":
		top := out.Suspects[0]
		out.Title = "Contention: " + top.Name + " is the likely cause"
		lead := ""
		switch {
		case top.ChangedAt != nil && top.LeadMin > 0:
			lead = fmt.Sprintf(", %.0f min before", top.LeadMin)
		case top.ChangedAt != nil && top.LeadMin == 0:
			lead = ", at the same time"
		}
		selfTxt := ""
		switch {
		case out.SelfRise != nil && *out.SelfRise >= 1.2:
			selfTxt = fmt.Sprintf(" while its own IOPS rose only %s", ratioText(*out.SelfRise))
		case out.SelfRise != nil:
			selfTxt = fmt.Sprintf(" while its own IOPS stayed flat (%s)", ratioText(*out.SelfRise))
		}
		shares := " (shares " + top.Shared + ")"
		if strings.Contains(top.Name, top.Shared) { // "ds_na_08 (volume vol_x)" already says it
			shares = ""
		}
		out.Detail = fmt.Sprintf("%s%s. %s%s rose %s%s%s; correlation %.2f.", rose, selfTxt, top.Name, shares, riseText(top.Rise), unitOfRise(top), lead, top.Corr)
	case "unclear":
		out.Title = "Latency rose, and neither its load nor a neighbour's explains it"
		out.Detail = rose + ". Its own load is flat and no object sharing its front end, pool or node rose with it before it slowed: the cause is not load. " +
			"Look for a fault, a limit or a state change on its path (the VM page's diagnosis and What changed name it)."
	}
}

// contentionFor is the cached answer for one object (the VM page card and
// the diagnosis share it).
func (s *Server) contentionFor(t *topology.Snapshot, c contReq) (*contentionResp, error) {
	sha, _ := s.Snaps.Info()
	return s.contCache.get(sha+"|"+c.key(), held(s.Snaps, t, func() (*contentionResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		return s.loadContention(ctx, t, c)
	}))
}

// diagContention adds "who is hurting it" to a diagnosis whose cause is in
// the array: for the slowest group, PowerFlex volume or ONTAP LUN on the
// VM's path. Steady and no-data answers are left out.
func (s *Server) diagContention(ctx context.Context, t *topology.Snapshot, d *Diagnosis, groups map[[2]string]bool, gNow map[string]float64, pd *platformData) {
	if !d.VM.Slow || t == nil || s.Snaps == nil {
		return
	}
	cs := d.Verdict.Case
	var c contReq
	worst := math.Inf(-1)
	switch {
	case strings.HasPrefix(cs, "pmax-") && cs != "pmax-io-limit":
		for k := range groups {
			if v, ok := gNow[k[0]+"/"+k[1]]; ok && v > worst {
				worst, c = v, contReq{kind: "sg", array: k[0], sg: k[1]}
			}
		}
	case strings.HasPrefix(cs, "pf-") && pd != nil:
		for _, r := range pd.pf {
			if v, ok := pd.pfW[r.system+"/"+r.volume]; ok && v > worst {
				worst, c = v, contReq{kind: "pf-volume", system: r.system, volume: r.volume}
			}
		}
	case strings.HasPrefix(cs, "na-") && pd != nil:
		for _, l := range pd.na {
			if v, ok := pd.naW[naKeyStr(l.cluster, l.svm, l.volume, l.lun)]; ok && v > worst {
				worst, c = v, contReq{kind: "na-lun", cluster: l.cluster, svm: l.svm, volume: l.volume, lun: l.lun}
			}
		}
	}
	if c.kind == "" {
		return
	}
	c.window = 3 * time.Hour
	r, err := s.contentionFor(t, c)
	if err != nil || r == nil || r.Verdict == "steady" || r.Verdict == "nodata" {
		return
	}
	d.Contention = r // its "Who is hurting" line is written with the culprit (diagnose_culprit.go)
}

// nodataText: "nodata" is also a series too short to find a change in (a
// fresh start, a VM moved in): not "No latency series" beside a page that
// shows its latency.
func nodataText(lat analysis.Series, step time.Duration) (string, string) {
	n := 0
	for _, v := range lat {
		if !math.IsNaN(v) {
			n++
		}
	}
	if n == 0 {
		return "No latency series for it in this window", ""
	}
	return "Too little latency history in this window to find a change",
		fmt.Sprintf("%d of %d points (every %.0f min): a change needs a few points before and after it. Try again later or with a longer window.", n, len(lat), step.Minutes())
}

// unitOfRise: " in MB/s (12 to 650)" or " in IOPS (650 to 44.2k)": which load rose and by how much.
func unitOfRise(x ContSuspect) string {
	u := cmpOr(x.Unit, "IOPS")
	if x.Before <= 0 && x.After <= 0 {
		return ""
	}
	return fmt.Sprintf(" in %s (%s to %s)", u, kNum(x.Before), kNum(x.After))
}

// riseText: "x3.2", or "from idle" for a job that started from nothing.
func riseText(r float64) string {
	if r >= analysis.MaxRise {
		return "from idle"
	}
	return ratioText(r)
}
