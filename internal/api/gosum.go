package api

import (
	"context"
	"strings"
)

// instantAdd runs each query and adds the answers per key, in Go. Use it in
// place of "a + b" in PromQL: there a key that only one side has drops out,
// and every store (VictoriaMetrics and the demo's) gives the same total.
func (s *Server) instantAdd(ctx context.Context, key func(map[string]string) string, qs ...string) (map[string]float64, error) {
	out := map[string]float64{}
	var err error
	for _, q := range qs {
		v, e := s.instant(ctx, q, key)
		if e != nil {
			err = e
		}
		for k, x := range v {
			out[k] += x
		}
	}
	return out, err
}

// pfVolIOPS is each PowerFlex volume's IOPS now (read + write, 15-minute
// average), keyed system\x00pool\x00volume. sel narrows the volumes, as a
// PromQL label set ("" or "{system=\"x\"}"). The array list, the system,
// the pool and the volume tables all add these same numbers, so their totals
// agree.
func (s *Server) pfVolIOPS(ctx context.Context, sel string) map[string]float64 {
	if s.Metrics == nil {
		return map[string]float64{}
	}
	k := func(l map[string]string) string { return l["system"] + "\x00" + l["pool"] + "\x00" + l["volume"] }
	q := func(m string) string {
		return "max by (system, pool, volume) (avg_over_time(" + m + sel + "[15m]))"
	}
	out, _ := s.instantAdd(ctx, k, q("sanset_powerflex_volume_read_iops"), q("sanset_powerflex_volume_write_iops"))
	return out
}

// pfIOPSRollup adds pfVolIOPS up per system, per system\x00pool and per
// system\x00volume.
func pfIOPSRollup(vols map[string]float64) (bySys, byPool, byVol map[string]float64) {
	bySys, byPool, byVol = map[string]float64{}, map[string]float64{}, map[string]float64{}
	for k, v := range vols {
		parts := strings.SplitN(k, "\x00", 3)
		if len(parts) != 3 {
			continue
		}
		bySys[parts[0]] += v
		byPool[parts[0]+"\x00"+parts[1]] += v
		// One volume under two pool labels (a rename mid-window): the higher.
		if vk := parts[0] + "\x00" + parts[2]; v > byVol[vk] {
			byVol[vk] = v
		}
	}
	return
}

// naHeadUsed is ONTAP headroom used, % of the optimal point (Harvest
// headroom_<kind>_current_utilization / _optimal_point_utilization * 100,
// 15-minute averages), keyed by the by labels joined with \x00. kind is
// "cpu" (per node) or "aggr". Divided here: current utilization alone is
// the raw busy %, not "% of the optimal point" the pages say.
func (s *Server) naHeadUsed(ctx context.Context, kind, sel string, by ...string) map[string]float64 {
	out := map[string]float64{}
	if s.Metrics == nil {
		return out
	}
	k := func(l map[string]string) string {
		parts := make([]string, len(by))
		for i, b := range by {
			parts[i] = l[b]
		}
		return strings.Join(parts, "\x00")
	}
	q := func(m string) string {
		return "max by (" + strings.Join(by, ", ") + ") (avg_over_time(headroom_" + kind + "_" + m + sel + "[15m]))"
	}
	cur, _ := s.instant(ctx, q("current_utilization"), k)
	opt, _ := s.instant(ctx, q("optimal_point_utilization"), k)
	for key, c := range cur {
		if o := opt[key]; o > 0 {
			out[key] = c / o * 100
		}
	}
	return out
}
