package api

import (
	"fmt"
	"math"
	"slices"
	"strings"
)

// Latency budget (docs/latency-budget.md): one VM's latency split into
// layers, each from its own measurement:
//
//   - host:  ESXi kernel time on the VM's LUNs (KAVG, which holds QAVG, the
//     wait for a device queue slot; Aria or vCenter disk:<naa>).
//   - path:  HBA, FI and fabric: SAN Analytics exchange completion time minus
//     the array's share (ECT - DAL), where the switches measure the flow.
//   - array: the array's own service time for the VM's slowest storage object
//     (PowerMax device or storage group, NetApp LUN via Harvest, PowerFlex volume).
//   - unexplained: the VM's latency minus every measured layer. Never put on
//     a layer: it names the layers that are not measured.
//
// splitLayers is the ONE formula. The diagnosis bar ("Where the time goes",
// budget in diagnose_where.go), the history chart on the VM page
// (/api/vms/{vc}/{name}/budget) and the "Layer at fault" line in Ask and on
// incident pages all call it.

// Layer keys, in path order.
const (
	layerHost        = "host"
	layerPath        = "path"
	layerArray       = "array"
	layerUnexplained = "unexplained"
)

var layerTitle = map[string]string{
	layerHost:        "ESXi host (kernel and queue)",
	layerPath:        "Path (HBA, FI, fabric)",
	layerArray:       "Array service time",
	layerUnexplained: "Unexplained",
}

// layerIn is one moment's measurements, in ms. nil: not measured.
type layerIn struct {
	VM                         float64 // the VM's latency (Aria), the kind asked (write or read)
	Host, Path, Array          *float64
	HostSrc, PathSrc, ArraySrc string
	// IP: every disk goes over IP (PowerFlex SDC): the path is the IP
	// network, not an HBA, FI and fabric.
	IP bool
}

// Layer is one part of the VM's latency.
type Layer struct {
	Key    string   // host | path | array | unexplained
	Name   string   // "Array service time"
	Ms     *float64 // nil: not measured
	Source string   `json:",omitempty"` // how it is measured, or why it is not
	// Trimmed: ms of this layer's own number left out because the layers
	// before it already filled the VM's latency (different averaging).
	Trimmed float64 `json:",omitempty"`
}

// LayerSplit is the whole split and the layer at fault.
type LayerSplit struct {
	TotalMs float64
	Layers  []Layer // host, path, array, unexplained: always 4, in path order
	// Owner is the layer with the most ms (unexplained included: when the
	// gap is larger than any measured layer, SANset does not guess).
	Owner   string
	OwnerMs float64
	// NotMeasured names the layers with no number.
	NotMeasured []string `json:",omitempty"`
	// Text: "Layer at fault: array (4.1 of 5.3 ms)".
	Text string
	ip   bool // the path is the IP network (layerIn.IP)
	// measured: Text before the verdict named the layer (verdictLayerText); a detective game shows it.
	measured string
}

// ipPathTitle is the path layer of a VM whose disks all go over IP.
const ipPathTitle = "Path (SDC over the IP network)"

// pathTitle is the path layer's name for a VM on FC or on IP only.
func pathTitle(ip bool) string {
	if ip {
		return ipPathTitle
	}
	return layerTitle[layerPath]
}

// splitLayers splits in.VM. The array is taken first (it is the most direct
// measurement), then the path, then the host, each trimmed to what is left
// of the VM's latency so the measured parts never add up to more than it.
// What is left is unexplained: it is never added to a layer.
func splitLayers(in layerIn) LayerSplit {
	total := math.Max(in.VM, 0)
	sp := LayerSplit{TotalMs: round2(total), ip: in.IP}
	left := total
	take := func(key string, v *float64, src, missing string) Layer {
		l := Layer{Key: key, Name: layerTitle[key], Source: src}
		if key == layerPath {
			l.Name = pathTitle(in.IP)
		}
		if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) {
			l.Source = "not measured: " + missing
			sp.NotMeasured = append(sp.NotMeasured, key)
			return l
		}
		x := math.Max(*v, 0)
		ms := math.Min(x, left)
		left -= ms
		if x-ms >= 0.05 {
			l.Trimmed = round2(x - ms)
		}
		r := round2(ms)
		l.Ms = &r
		return l
	}
	arr := take(layerArray, in.Array, in.ArraySrc, "no latency from the array for the VM's devices")
	pathMissing := "no SAN Analytics on the VM's flows"
	if in.IP {
		pathMissing = "PowerFlex over IP: no per-I/O timing of the IP network"
	}
	path := take(layerPath, in.Path, in.PathSrc, pathMissing)
	host := take(layerHost, in.Host, in.HostSrc, "no ESXi per-LUN latency (KAVG) for the VM's LUNs")
	un := round2(math.Max(left, 0))
	unSrc := "the VM's latency minus the measured layers"
	if miss := unexplainedHolds(sp.NotMeasured, in.IP); miss != "" {
		unSrc += "; holds " + miss
	}
	sp.Layers = []Layer{host, path, arr, {Key: layerUnexplained, Name: layerTitle[layerUnexplained], Ms: &un, Source: unSrc}}
	for _, l := range sp.Layers {
		if l.Ms != nil && *l.Ms > sp.OwnerMs {
			sp.Owner, sp.OwnerMs = l.Key, *l.Ms
		}
	}
	sp.Text = sp.text()
	return sp
}

// unexplainedHolds says what the unexplained part may be: the guest and
// vSCSI layer above the ESXi kernel is never measured on its own, nor are
// the HBA, the FI and the link to the switch (SAN Analytics starts timing
// at the switch port), plus the layers with no number.
func unexplainedHolds(notMeasured []string, ip bool) string {
	parts := []string{"the guest and vSCSI layer"}
	if !ip && !slices.Contains(notMeasured, layerPath) {
		parts = append(parts, "the HBA, FI and link to the switch (SAN Analytics times from the switch)")
	}
	for _, k := range notMeasured {
		switch k {
		case layerHost:
			parts = append(parts, "the ESXi kernel and queue")
		case layerPath:
			if ip {
				parts = append(parts, "the IP network between the SDC and the SDSs")
			} else {
				parts = append(parts, "the HBA, FI and fabric")
			}
		case layerArray:
			parts = append(parts, "the array")
		}
	}
	if len(parts) == 1 {
		return parts[0]
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

// layerShort is the layer's name in the "Layer at fault" line.
var layerShort = map[string]string{layerHost: "ESXi host", layerPath: "path (HBA, FI, fabric)", layerArray: "array"}

func (sp LayerSplit) text() string {
	if sp.TotalMs <= 0 || sp.Owner == "" {
		return ""
	}
	if sp.Owner == layerUnexplained {
		s := fmt.Sprintf("Layer at fault: not measured (%s of %s ms unexplained", num1(sp.OwnerMs), num1(sp.TotalMs))
		if l, ms := sp.largestMeasured(); l != "" && ms > 0 {
			s += fmt.Sprintf("; largest measured: %s %s ms", sp.short(l), num1(ms))
		}
		return s + ")"
	}
	return fmt.Sprintf("Layer at fault: %s (%s of %s ms)", sp.short(sp.Owner), num1(sp.OwnerMs), num1(sp.TotalMs))
}

// short is a layer's name in the "Layer at fault" line.
func (sp LayerSplit) short(key string) string {
	if key == layerPath && sp.ip {
		return "path (IP network)"
	}
	return layerShort[key]
}

func (sp LayerSplit) largestMeasured() (string, float64) {
	k, w := "", 0.0
	for _, l := range sp.Layers {
		if l.Key != layerUnexplained && l.Ms != nil && *l.Ms > w {
			k, w = l.Key, *l.Ms
		}
	}
	return k, w
}

// layer returns the layer key of sp.
func (sp LayerSplit) layer(key string) Layer {
	for _, l := range sp.Layers {
		if l.Key == key {
			return l
		}
	}
	return Layer{Key: key}
}

func num1(v float64) string { return fmt.Sprintf("%.1f", v) }

// Sources of each layer, worded once for the bar, the chart and the tools.
const (
	srcHostKAVG   = "ESXi KAVG on the VM's LUNs (Aria or vCenter; includes QAVG; reads and writes)"
	srcHostQAVG   = "ESXi QAVG on the VM's LUNs (no KAVG: the queue part only)"
	srcPathECT    = "SAN Analytics: exchange time minus the array's share (ECT - DAL)"
	srcArrayOwnRT = "the array's own response time for the VM's slowest storage object"
	srcArrayDAL   = "SAN Analytics DAL on the VM's flows (higher than the array's object average, which can hide a few slow devices)"
)

// arrayLayer is the array's time: its own response time for the VM's
// slowest storage object, or the switches' DAL (time to the array's first
// answer) on the VM's own flows when that is higher. DAL is a lower bound of
// the array's time, so the higher of the two is the better measure: a
// storage group's average can hide the VM's few slow devices.
func arrayLayer(rt, dal *float64) (*float64, string) {
	switch {
	case dal != nil && (rt == nil || *dal > *rt):
		return dal, srcArrayDAL
	case rt != nil:
		return rt, srcArrayOwnRT
	}
	return nil, srcArrayOwnRT
}

// layerInOf reads one diagnosis's measurements: the VM's slow kind (writes
// unless only reads are slow), the array's latency (arrayRT), the largest
// ECT - DAL of the VM's flows, the largest KAVG (else QAVG) of its LUNs.
// ok is false when the VM has no latency.
func layerInOf(d *Diagnosis) (layerIn, bool) {
	vm, arr := d.VM.WriteNow, arrayRT(d)
	if d.VM.SlowRead {
		vm, arr = d.VM.ReadNow, arrayReadRT(d)
	}
	if vm == nil || *vm <= 0 {
		return layerIn{}, false
	}
	in := layerIn{VM: *vm, PathSrc: srcPathECT, IP: d.ipOnly}
	var kavg, qavg, dal *float64
	for _, h := range d.Hops {
		for _, it := range h.Items {
			switch h.Key {
			case "flows":
				if c := findCheck(&it, "Between host and array"); c != nil && c.Now != nil && (in.Path == nil || *c.Now > *in.Path) {
					in.Path = c.Now
				}
				if c := findCheck(&it, "Of which in the array"); c != nil && c.Now != nil && (dal == nil || *c.Now > *dal) {
					dal = c.Now
				}
			case "host-esx":
				if c := findCheck(&it, "KAVG"); c != nil && c.Now != nil && (kavg == nil || *c.Now > *kavg) {
					kavg = c.Now
				}
				if c := findCheck(&it, "QAVG"); c != nil && c.Now != nil && (qavg == nil || *c.Now > *qavg) {
					qavg = c.Now
				}
			}
		}
	}
	in.Array, in.ArraySrc = arrayLayer(arr, dal)
	switch {
	case kavg != nil:
		in.Host, in.HostSrc = kavg, srcHostKAVG
	case qavg != nil:
		in.Host, in.HostSrc = qavg, srcHostQAVG
	}
	return in, true
}

// diagLayers is the diagnosis's split (Diagnosis.Layers), nil without VM latency.
func diagLayers(d *Diagnosis) *LayerSplit {
	in, ok := layerInOf(d)
	if !ok {
		return nil
	}
	sp := splitLayers(in)
	return &sp
}
