package unisphere

// SRP efficiency and snapshot space, from the SRP answer SANset already reads
// hourly (GET .../sloprovisioning/symmetrix/{id}/srp/{srp}): no new call.
//
// Key names as Unisphere 10.x sends them (PyU4V get_srp): srp_efficiency
// {data_reduction_ratio_to_one, overall_efficiency_ratio_to_one,
// data_reduction_enabled_percent, ...} and, in srp_capacity,
// subscribed_allocated_tb, snapshot_modified_tb, snapshot_total_tb,
// effective_used_capacity_percent. Older releases spell some differently
// (compression_ratio_to_one, total_snapshot_allocated_cap_gb ...); every
// known spelling is tried, at the top level too. CHECK ON SITE: run
// `sanset probe` and compare with Unisphere's SRP view. A value SANset cannot
// read is left out (shown "not read"), never 0.

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// SRPEfficiency is one SRP's Dell efficiency numbers; nil = not read.
type SRPEfficiency struct {
	DRR        *float64 // data reduction ratio (x:1) of the reducible data
	Overall    *float64 // overall efficiency ratio (thin, snapshots and reduction)
	Allocated  *float64 // bytes hosts have written (subscribed_allocated)
	SnapUsed   *float64 // bytes snapshots hold (snapshot_modified: changed since taken)
	SnapTotal  *float64 // bytes snapshots point at (snapshot_total)
	EffUsedPct *float64 // effective used capacity percent
	DREnabled  *float64 // percent of the SRP's data with data reduction enabled
}

// SRP efficiency metrics (one series per array and SRP when read).
const (
	SRPDRRMetric       = "sanset_powermax_srp_drr"
	SRPOverallMetric   = "sanset_powermax_srp_efficiency_ratio"
	SRPAllocMetric     = "sanset_powermax_srp_allocated_bytes"
	SRPSnapUsedMetric  = "sanset_powermax_srp_snapshot_used_bytes"
	SRPSnapTotalMetric = "sanset_powermax_srp_snapshot_total_bytes"
	SRPEffUsedMetric   = "sanset_powermax_srp_effective_used_percent"
	SRPDREnabledMetric = "sanset_powermax_srp_dr_enabled_percent"
)

func parseSRPEfficiency(obj map[string]json.RawMessage, capm map[string]any) SRPEfficiency {
	var eff map[string]any
	if raw, ok := obj["srp_efficiency"]; ok {
		json.Unmarshal(raw, &eff)
	}
	top := map[string]any{}
	for k, v := range obj {
		var x any
		if json.Unmarshal(v, &x) == nil {
			top[k] = x
		}
	}
	srcs := []map[string]any{eff, capm, top}
	ratio := func(keys ...string) *float64 {
		for _, m := range srcs {
			for _, k := range keys {
				if v, ok := ratioOf(m[k]); ok {
					return &v
				}
			}
		}
		return nil
	}
	type key struct {
		name string
		unit float64
	}
	size := func(keys ...key) *float64 {
		for _, m := range srcs {
			for _, k := range keys {
				if v, ok := sizeOf(m[k.name], k.unit); ok {
					f := float64(v)
					return &f
				}
			}
		}
		return nil
	}
	pct := func(keys ...string) *float64 {
		for _, m := range srcs {
			for _, k := range keys {
				if v, ok := numOf(m[k]); ok && v >= 0 && v <= 100 {
					return &v
				}
			}
		}
		return nil
	}
	return SRPEfficiency{
		DRR:        ratio("data_reduction_ratio_to_one", "data_reduction_ratio", "compression_ratio_to_one", "drr"),
		Overall:    ratio("overall_efficiency_ratio_to_one", "overall_efficiency_ratio", "overall_ratio_to_one", "efficiency_ratio_to_one"),
		Allocated:  size(key{"subscribed_allocated_tb", tb}, key{"usable_allocated_tb", tb}, key{"total_allocated_subscribed_cap_gb", gb}),
		SnapUsed:   size(key{"snapshot_modified_tb", tb}, key{"snapshot_used_tb", tb}, key{"total_snapshot_allocated_cap_gb", gb}, key{"snapshot_allocated_cap_gb", gb}),
		SnapTotal:  size(key{"snapshot_total_tb", tb}, key{"total_snapshot_cap_gb", gb}),
		EffUsedPct: pct("effective_used_capacity_percent", "effective_used_percent"),
		DREnabled:  pct("data_reduction_enabled_percent"),
	}
}

// ratioOf reads 2.4, "2.4", "2.4:1" or "2.4 to 1"; a ratio below 1 or
// absurdly high is no ratio.
func ratioOf(v any) (float64, bool) {
	if s, ok := v.(string); ok {
		s = strings.TrimSpace(strings.ToLower(s))
		for _, sep := range []string{":", " to "} {
			if i := strings.Index(s, sep); i > 0 {
				s = strings.TrimSpace(s[:i])
			}
		}
		v = s
	}
	f, ok := numOf(v)
	if !ok || f < 1 || f > 1000 {
		return 0, false
	}
	return f, true
}

func srpEffSamples(e SRPEfficiency, now time.Time, l []metrics.Label) []metrics.Sample {
	var out []metrics.Sample
	for _, x := range []struct {
		name string
		v    *float64
	}{
		{SRPDRRMetric, e.DRR}, {SRPOverallMetric, e.Overall}, {SRPAllocMetric, e.Allocated},
		{SRPSnapUsedMetric, e.SnapUsed}, {SRPSnapTotalMetric, e.SnapTotal}, {SRPEffUsedMetric, e.EffUsedPct}, {SRPDREnabledMetric, e.DREnabled},
	} {
		if x.v != nil {
			out = append(out, metrics.NewSample(x.name, *x.v, now, l...))
		}
	}
	return out
}
