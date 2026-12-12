package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// GET /api/vms/{vc}/{name}/budget?range=6h&kind=write|read: the VM's latency
// budget over time (docs/latency-budget.md). Each step is split by
// splitLayers, the formula the diagnosis bar uses. Reads only
// VictoriaMetrics: the VM's latency, the array latency of at most
// arrayViewDevices devices, the SAN Analytics counters of their flows and
// the host's KAVG on the VM's LUNs. Steps of at least 5 minutes, at most
// budgetPoints of them.

const budgetPoints = 144

// BudgetHistory is the answer.
type BudgetHistory struct {
	Range, Step string
	Kind        string // write | read
	Times       []int64
	VM          []*float64 // the VM's latency per step (nil: no sample)
	Layers      []BudgetSeries
	// Owner over the whole range: the layer with the most ms on average
	// over the steps where the VM has latency.
	Owner   string
	OwnerMs float64
	MeanMs  float64
	Text    string
	Now     *LayerSplit `json:",omitempty"` // the last step with VM latency
	Worst   *LayerSplit `json:",omitempty"` // the step where the VM was slowest
	WorstAt int64       `json:",omitempty"`
	Host    string      // the ESXi host whose KAVG is read (the VM's host now)
	Devices int         // devices whose array latency is read
	Notes   []string    `json:",omitempty"`
}

// BudgetSeries is one layer over time.
type BudgetSeries struct {
	Key, Name, Source string
	Measured          bool       // some step has a number
	Ms                []*float64 // per step; nil: not measured then
}

// budgetInputs are the per-step measurements, keyed by unix second.
type budgetInputs struct {
	vm, host, array, path map[int64]float64
	dal                   map[int64]float64 // SAN Analytics DAL of the VM's flows (arrayLayer)
	hostSrc               string
	ip                    bool // every disk over IP (PowerFlex SDC): layerIn.IP
}

// splitHistory applies splitLayers to every step. Pure, for tests.
func splitHistory(in budgetInputs, times []int64) BudgetHistory {
	h := BudgetHistory{Times: times, VM: make([]*float64, len(times))}
	keys := []string{layerHost, layerPath, layerArray, layerUnexplained}
	ser := make([]BudgetSeries, len(keys))
	for i, k := range keys {
		ser[i] = BudgetSeries{Key: k, Name: layerTitle[k], Ms: make([]*float64, len(times))}
		if k == layerPath {
			ser[i].Name = pathTitle(in.ip)
		}
	}
	sum := map[string]float64{}
	n := 0
	var vmSum float64
	opt := func(m map[int64]float64, ts int64) *float64 {
		if v, ok := m[ts]; ok && !math.IsNaN(v) && !math.IsInf(v, 0) {
			return &v
		}
		return nil
	}
	for i, ts := range times {
		v := opt(in.vm, ts)
		if v == nil || *v <= 0 {
			continue
		}
		x := round2(*v)
		h.VM[i] = &x
		arr, arrSrc := arrayLayer(opt(in.array, ts), opt(in.dal, ts))
		sp := splitLayers(layerIn{VM: *v, Host: opt(in.host, ts), HostSrc: in.hostSrc, Path: opt(in.path, ts), PathSrc: srcPathECT,
			Array: arr, ArraySrc: arrSrc, IP: in.ip})
		for j, l := range sp.Layers {
			ser[j].Ms[i] = l.Ms
			if l.Ms != nil {
				if !ser[j].Measured || ser[j].Source == "" || strings.HasPrefix(ser[j].Source, "not measured") {
					ser[j].Source = l.Source
				}
				ser[j].Measured = true
				sum[l.Key] += *l.Ms
			} else if ser[j].Source == "" {
				ser[j].Source = l.Source
			}
		}
		n++
		vmSum += *v
		c := sp
		h.Now = &c
		if h.Worst == nil || sp.TotalMs > h.Worst.TotalMs {
			w := sp
			h.Worst, h.WorstAt = &w, ts
		}
	}
	h.Layers = ser
	if n == 0 {
		return h
	}
	h.MeanMs = round2(vmSum / float64(n))
	for _, k := range keys {
		if m := sum[k] / float64(n); m > h.OwnerMs {
			h.Owner, h.OwnerMs = k, round2(m)
		}
	}
	// The same words as one moment's split, on the range's means.
	mean := LayerSplit{TotalMs: h.MeanMs, Owner: h.Owner, OwnerMs: h.OwnerMs}
	for _, s := range ser {
		l := Layer{Key: s.Key}
		if s.Measured {
			m := round2(sum[s.Key] / float64(n))
			l.Ms = &m
		}
		mean.Layers = append(mean.Layers, l)
	}
	h.Text = mean.text()
	if h.Text != "" {
		h.Text += " on average over the range"
	}
	return h
}

// vmBudget serves the history.
func (s *Server) vmBudget(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errMetricsOff)
		return
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	t := ref.Snap
	vm, err := s.vmDetail(t, r.PathValue("vc"), r.PathValue("name"))
	if err != nil || vm == nil {
		writeErr(w, http.StatusNotFound, errors.New("not found"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	h, err := s.budgetHistory(ctx, t, vm, rangeParam(r.URL.Query().Get("range")), r.URL.Query().Get("kind"))
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, h)
}

// budgetHistory reads the inputs and splits every step. kind: write, read,
// or "" for the one with the higher average latency over the range.
func (s *Server) budgetHistory(ctx context.Context, t *topology.Snapshot, vm *topology.VMDetail, rng time.Duration, kind string) (*BudgetHistory, error) {
	step := max(rng/budgetPoints, 5*time.Minute).Truncate(time.Minute)
	end := stepEnd(evalAt(ctx), step) // the last point covers now
	start := end.Add(-rng)
	var vi vmIndex = s.vmNameIndex(t)
	sel := vi.sel1(vm.VC, vm.Name)
	q := func(qs string) ([]Series, error) { return s.Metrics.QueryRange(ctx, qs, start, end, step) }

	// The VM's latency, both kinds: the kind is picked after.
	var vmW, vmR []Series
	var vmErr error
	// Arrays: each device's own object (PowerMax device, NetApp LUN), else its group or volume.
	type dev struct {
		own, grp       latObj
		hasOwn, hasGrp bool
		w, r           []Series
	}
	var devs []*dev
	for _, dv := range vmDevices(vm, arrayViewDevices) {
		ld, err := t.LUN(ctx, dv[0])
		if err != nil || ld == nil {
			continue
		}
		d := &dev{}
		d.own, d.hasOwn = deviceOwnObj(ld)
		d.grp, d.hasGrp = deviceLatObj(ld)
		if d.hasOwn || d.hasGrp {
			devs = append(devs, d)
		}
	}
	// Flows: one selector per distinct set of ends (devices often share them).
	ends := map[string]map[string]string{}
	flowSels := map[string]bool{}
	for _, dv := range vmDevices(vm, arrayViewDevices) {
		if fs := flowSel(ctx, t, vm.Paths, dv[0], ends); fs != "" {
			flowSels[fs] = true
		}
	}
	window := shortDur(max(step, 10*time.Minute))
	flowNames := []string{"read_time_us_total", "read_dal_us_total", "read_ios_total", "write_time_us_total", "write_dal_us_total", "write_ios_total"}
	type flowRes struct{ s [6][]Series }
	var flows []*flowRes
	// ESXi KAVG (QAVG as the fallback) on the VM's LUNs, on its host now.
	var naas []string
	for _, dv := range vmDevices(vm, 64) {
		naas = append(naas, dv[0])
	}
	var kavg, qavg []Series

	loads := []func(){
		func() { vmW, vmErr = q(fmt.Sprintf("max(sanset_vm_write_latency_ms%s)", sel)) },
		func() { vmR, _ = q(fmt.Sprintf("max(sanset_vm_read_latency_ms%s)", sel)) },
	}
	for _, d := range devs {
		o := d.grp
		if d.hasOwn {
			o = d.own
		}
		loads = append(loads, func() {
			d.w, _ = q(o.write)
			d.r, _ = q(o.read)
			if len(d.w)+len(d.r) == 0 && d.hasOwn && d.hasGrp { // no numbers of its own: its group's
				d.w, _ = q(d.grp.write)
				d.r, _ = q(d.grp.read)
			}
		})
	}
	for fs := range flowSels {
		f := &flowRes{}
		flows = append(flows, f)
		for i, m := range flowNames {
			loads = append(loads, func() {
				f.s[i], _ = q(fmt.Sprintf("sum(rate(sanset_mds_flow_%s%s[%s]))", m, fs, window))
			})
		}
	}
	if vm.Host != "" && len(naas) > 0 {
		hs := fmt.Sprintf("{vc=%s,host=%s,naa=~%s}", pql(vm.VC), pql(vm.Host), metricRE(naas))
		loads = append(loads,
			func() { kavg, _ = q("max(sanset_esx_lun_kernel_latency_ms" + hs + ")") },
			func() { qavg, _ = q("max(sanset_esx_lun_queue_latency_ms" + hs + ")") })
	}
	parallel(loads...)
	if vmErr != nil {
		return nil, vmErr
	}

	mw, mr := maxByTime(vmW), maxByTime(vmR)
	if kind != "write" && kind != "read" {
		kind = "write"
		if meanOf(mr) > meanOf(mw) {
			kind = "read"
		}
	}
	in := budgetInputs{vm: mw, array: map[int64]float64{}, path: map[int64]float64{}, dal: map[int64]float64{}, ip: ipOnlyPaths(vm.Paths)}
	if kind == "read" {
		in.vm = mr
	}
	for _, d := range devs {
		src := d.w
		if kind == "read" {
			src = d.r
		}
		for ts, v := range maxByTime(finiteSeries(src)) {
			if cur, ok := in.array[ts]; !ok || v > cur {
				in.array[ts] = v // the slowest of the VM's storage objects, as arrayRT
			}
		}
	}
	off := 0
	if kind == "write" {
		off = 3
	}
	for _, f := range flows {
		tm, dal, ios := sumByTime(f.s[off]), sumByTime(f.s[off+1]), sumByTime(f.s[off+2])
		for ts, n := range ios {
			x, okT := tm[ts]
			y, okD := dal[ts]
			if n <= 0 || !okT || !okD {
				continue
			}
			g := math.Max(0, (x-y)/n/1000) // ECT - DAL per I/O, us -> ms
			if cur, ok := in.path[ts]; !ok || g > cur {
				in.path[ts] = g // the slowest flow set, as the diagnosis
			}
			if a := y / n / 1000; a > in.dal[ts] {
				in.dal[ts] = a
			}
		}
	}
	in.host, in.hostSrc = maxByTime(kavg), srcHostKAVG
	if len(in.host) == 0 && len(qavg) > 0 {
		in.host, in.hostSrc = maxByTime(qavg), srcHostQAVG
	}
	var times []int64
	for ts := start.Unix(); ts <= end.Unix(); ts += int64(step.Seconds()) {
		times = append(times, ts)
	}
	h := splitHistory(in, times)
	h.Range, h.Step, h.Kind, h.Host, h.Devices = shortDur(rng), shortDur(step), kind, vm.Host, len(devs)
	if in.ip {
		h.Notes = append(h.Notes, "The VM's disks are PowerFlex over IP (SDC): no HBA, FI or SAN switch on its path. The IP network is not timed on its own.")
	} else if len(flowSels) == 0 {
		h.Notes = append(h.Notes, "No SAN Analytics on the VM's flows: the path (HBA, FI, fabric) is not measured.")
	} else {
		h.Notes = append(h.Notes, "SAN Analytics times the exchange from the switch: the HBA, the FI and the link to the switch stay in the unexplained part.")
	}
	if len(in.host) == 0 {
		h.Notes = append(h.Notes, "No ESXi per-LUN latency (KAVG) for the VM's LUNs on "+cmpOr(vm.Host, "its host")+": the host's kernel and queue are not measured (Aria's host disk instance metrics are off by default).")
	} else {
		h.Notes = append(h.Notes, "KAVG is read on the VM's host now ("+vm.Host+"); before a vMotion it is that host's numbers for the same LUNs. It mixes reads and writes.")
	}
	return &h, nil
}

// maxByTime: the highest value of all series at each time (unix seconds).
func maxByTime(ss []Series) map[int64]float64 {
	out := map[int64]float64{}
	for _, x := range ss {
		for _, p := range x.Points {
			if math.IsNaN(p[1]) || math.IsInf(p[1], 0) {
				continue
			}
			ts := int64(math.Round(p[0]))
			if cur, ok := out[ts]; !ok || p[1] > cur {
				out[ts] = p[1]
			}
		}
	}
	return out
}

// sumByTime: the sum of all series at each time (the demo store ignores sum()).
func sumByTime(ss []Series) map[int64]float64 {
	out := map[int64]float64{}
	for _, x := range ss {
		for _, p := range x.Points {
			if !math.IsNaN(p[1]) && !math.IsInf(p[1], 0) {
				out[int64(math.Round(p[0]))] += p[1]
			}
		}
	}
	return out
}

func meanOf(m map[int64]float64) float64 {
	if len(m) == 0 {
		return 0
	}
	var s float64
	for _, v := range m {
		s += v
	}
	return s / float64(len(m))
}

// IncidentLayers is the layer at fault for an incident: the split of the
// slowest of its sample VMs (up to incLayerVMs, from their diagnoses).
type IncidentLayers struct {
	Text  string // "Layer at fault: array (4.1 of 5.3 ms) on vc01/ora-prod-db71"
	Owner string `json:",omitempty"`
	VM    string `json:",omitempty"` // vc/name of the VM the numbers are from
	// Agree: how many of the slow sample VMs have the same layer at fault.
	Agree, Slow, Read int
	VMs               []IncidentVMLayers
}

// IncidentVMLayers is one sample VM's split.
type IncidentVMLayers struct {
	VM     string
	Slow   bool
	Layers *LayerSplit `json:",omitempty"`
}

const incLayerVMs = 3

// incidentLayers diagnoses up to incLayerVMs sample VMs of the incident
// (cached diagnoses, the same as the VM page) and names the layer at fault.
func (s *Server) incidentLayers(ctx context.Context, d *IncidentDetail) (*IncidentLayers, error) {
	out := &IncidentLayers{}
	if d == nil || len(d.Blast.SampleVMs) == 0 {
		out.Text = "No VMs behind this incident: no latency to split."
		return out, nil
	}
	if s.Metrics == nil {
		return nil, errMetricsOff
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return nil, err
	}
	defer ref.Release()
	vms := d.Blast.SampleVMs[:min(len(d.Blast.SampleVMs), incLayerVMs)]
	res := make([]IncidentVMLayers, len(vms))
	loads := make([]func(), len(vms))
	for i, key := range vms {
		res[i].VM = key
		loads[i] = func() {
			vc, name, ok := strings.Cut(key, "/")
			if !ok {
				return
			}
			dg, err := s.cachedDiagnosis(ref.Snap, ref.SHA, vc, name)
			if err != nil || dg == nil {
				return
			}
			res[i].Slow, res[i].Layers = dg.VM.Slow, dg.Layers
		}
	}
	parallel(loads...)
	out.VMs = res
	return incidentLayersOf(out), nil
}

// incidentLayersOf picks the slowest slow VM's split. Pure, for tests.
func incidentLayersOf(out *IncidentLayers) *IncidentLayers {
	var best *IncidentVMLayers
	for i := range out.VMs {
		v := &out.VMs[i]
		if v.Layers == nil {
			continue
		}
		out.Read++
		if !v.Slow {
			continue
		}
		out.Slow++
		if best == nil || v.Layers.TotalMs > best.Layers.TotalMs {
			best = v
		}
	}
	switch {
	case best == nil && out.Read == 0:
		out.Text = "No latency for the incident's sample VMs yet."
		return out
	case best == nil:
		out.Text = fmt.Sprintf("None of the %d sample VMs read is slow now: no layer at fault.", out.Read)
		return out
	}
	out.Owner, out.VM = best.Layers.Owner, best.VM
	for _, v := range out.VMs {
		if v.Slow && v.Layers != nil && v.Layers.Owner == out.Owner {
			out.Agree++
		}
	}
	out.Text = best.Layers.Text + " on " + best.VM
	if out.Slow > 1 {
		out.Text += fmt.Sprintf(" (%d of %d slow sample VMs agree)", out.Agree, out.Slow)
	}
	return out
}

func (s *Server) incidentLayersGet(w http.ResponseWriter, r *http.Request) {
	d, err := s.Incident(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	if d == nil {
		writeErr(w, http.StatusNotFound, fmt.Errorf("no incident %q", r.PathValue("id")))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	l, err := s.incidentLayers(ctx, d)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, l)
}
