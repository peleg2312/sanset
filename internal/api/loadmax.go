package api

import (
	"context"
	"strings"
)

// Average and max of IOPS and throughput (docs/sources.md, "Peaks"). Every
// place that shows a VM's or a LUN's IOPS or MB/s shows the average of the
// window and its highest point, and says what that highest point is:
//
//	VM (Aria)       the worst 20 s sample of a 5-minute cycle where this Aria
//	                keeps that peak (sanset_vm_{read,write}_{iops,kbps}_peak,
//	                found by internal/sources/aria/peakkeys.go): kind "peak";
//	                else the highest 5-minute average: kind "avg5".
//	NetApp LUN      the highest Harvest sample (every 1 or 5 minutes): "array".
//	PowerMax,       the highest 5-minute sample, itself a 5-minute average:
//	PowerFlex       "array5".
//
// Max kinds.
const (
	maxPeak   = "peak"
	maxAvg5   = "avg5"
	maxArray  = "array"
	maxArray5 = "array5"
)

// vmMaxSide is one side of a VM's load: Aria's peak and the 5-minute average it falls back to.
type vmMaxSide struct{ peak, avg string }

var (
	vmIOPSSides = [2]vmMaxSide{{"sanset_vm_read_iops_peak", "sanset_vm_read_iops"}, {"sanset_vm_write_iops_peak", "sanset_vm_write_iops"}}
	vmKBpsSides = [2]vmMaxSide{{"sanset_vm_read_kbps_peak", "sanset_vm_read_kbps"}, {"sanset_vm_write_kbps_peak", "sanset_vm_write_kbps"}}
)

// vmMax is one quantity's maxima of the last 15 minutes per VM key: read and
// write, and per key whether they are Aria's peaks (both sides) or the
// highest 5-minute averages (both sides: a peak is never added to an average).
type vmMax struct {
	read, write map[string]float64
	peak        map[string]float64 // key -> 1 when read and write are peaks
}

// loadVMMax reads both sides' peaks and highest averages (four reads, side
// by side) for the series of sel ("" every VM). scale turns the unit into the
// one shown (KBps -> bytes per second).
func (s *Server) loadVMMax(ctx context.Context, sides [2]vmMaxSide, sel string, scale float64) (vmMax, error) {
	var v [4]map[string]float64
	var errs [4]error
	names := []string{sides[0].peak, sides[1].peak, sides[0].avg, sides[1].avg}
	loads := make([]func(), 4)
	for i, m := range names {
		loads[i] = func() {
			v[i], errs[i] = s.instant(ctx, "max by (vc, vm) (max_over_time("+m+sel+"[15m]))", vmKeyOf)
		}
	}
	parallel(loads...)
	for _, e := range errs[2:] {
		if e != nil {
			return vmMax{}, e
		}
	}
	out := vmMax{read: map[string]float64{}, write: map[string]float64{}, peak: map[string]float64{}}
	keys := map[string]bool{}
	for _, m := range v {
		for k := range m {
			keys[k] = true
		}
	}
	for k := range keys {
		pr, okR := v[0][k]
		pw, okW := v[1][k]
		if okR && okW && errs[0] == nil && errs[1] == nil {
			out.read[k], out.write[k], out.peak[k] = pr*scale, pw*scale, 1
			continue
		}
		if x, ok := v[2][k]; ok {
			out.read[k] = x * scale
		}
		if x, ok := v[3][k]; ok {
			out.write[k] = x * scale
		}
	}
	return out, nil
}

// canon keys the maxima as vmIndex.canon does the other VM maps.
func (m vmMax) canon(vi vmIndex) vmMax {
	return vmMax{read: vi.canon(m.read), write: vi.canon(m.write), peak: vi.canon(m.peak)}
}

// total is read + write max per key (both sides known), for the list sort.
func (m vmMax) total() map[string]float64 {
	out := make(map[string]float64, len(m.read))
	for k, r := range m.read {
		if w, ok := m.write[k]; ok {
			out[k] = r + w
		}
	}
	return out
}

// fill sets VM k's maxima of one quantity: iops true for IOPS, else bytes.
func (m vmMax) fill(st *VMStat, k string, iops bool) {
	r, w := ptr(m.read, k), ptr(m.write, k)
	if r == nil && w == nil {
		return
	}
	kind := maxAvg5
	if m.peak[k] == 1 {
		kind = maxPeak
	}
	var t *float64
	if r != nil && w != nil {
		t = sumPtr(r, w)
	}
	if iops {
		st.ReadIOPSMax, st.WriteIOPSMax, st.IOPSMax, st.IOPSMaxKind = r, w, t, kind
	} else {
		st.ReadBpsMax, st.WriteBpsMax, st.BpsMax, st.BpsMaxKind = r, w, t, kind
	}
}

// maxOf turns a query of 15-minute averages into the same query of the
// highest sample in those 15 minutes: the array-side max (one more read of
// the same series, no source call).
func maxOf(q string) string {
	return strings.ReplaceAll(q, "avg_over_time(", "max_over_time(")
}

// arrayMaxKind is the max kind of an array platform: Harvest keeps its own
// samples (often every minute), PowerMax and PowerFlex 5-minute ones.
func arrayMaxKind(platform string) string {
	if platform == "netapp" {
		return maxArray
	}
	return maxArray5
}

// fillArrayMax sets a LUN's maxima from the max reads of loadFamilyStats:
// the IOPS metrics (added up: PowerFlex read and write) and the split
// (read and write IOPS, read and write bytes, total bytes; bytesPer bytes in
// one unit). Totals only where every part is known.
func fillArrayMax(st *VMStat, k, kind string, ios []map[string]float64, split [5]map[string]float64, bytesPer float64) {
	var io *float64
	for _, m := range ios {
		v := ptr(m, k)
		if v == nil {
			io = nil
			break
		}
		io = sumPtr(io, v)
	}
	st.ReadIOPSMax, st.WriteIOPSMax = ptr(split[0], k), ptr(split[1], k)
	if io == nil && st.ReadIOPSMax != nil && st.WriteIOPSMax != nil {
		io = sumPtr(st.ReadIOPSMax, st.WriteIOPSMax)
	}
	st.IOPSMax = io
	st.ReadBpsMax, st.WriteBpsMax = scaled(ptr(split[2], k), bytesPer), scaled(ptr(split[3], k), bytesPer)
	switch {
	case st.ReadBpsMax != nil && st.WriteBpsMax != nil:
		st.BpsMax = sumPtr(st.ReadBpsMax, st.WriteBpsMax)
	default:
		st.BpsMax = scaled(ptr(split[4], k), bytesPer)
	}
	if st.IOPSMax != nil || st.ReadIOPSMax != nil || st.WriteIOPSMax != nil {
		st.IOPSMaxKind = kind
	}
	if st.BpsMax != nil || st.ReadBpsMax != nil || st.WriteBpsMax != nil {
		st.BpsMaxKind = kind
	}
}
