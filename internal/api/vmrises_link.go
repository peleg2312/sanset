package api

import (
	"context"
	"fmt"
	"time"
)

// linkRise is one link series on a switch port for "what changed": link
// resets, FEC corrected blocks, and how far DIRL holds the port back.
type linkRise struct {
	kind, what string
	pts        [][2]float64
	floor      float64
	usual      string
	scale      float64
}

// linkRiseSeries reads link resets, FEC and DIRL per step on one port
// (psel). A step with no sample counts as 0, so a DIRL limit that starts
// mid-window (the series appears only then) still reads as a rise.
func (s *Server) linkRiseSeries(ctx context.Context, psel, win string, start, end time.Time, step time.Duration) []linkRise {
	var out []linkRise
	for _, x := range []struct {
		kind, what, expr, usual string
		floor                   float64
	}{
		{"port-linkreset", "link resets per 5 min", fmt.Sprintf("max by (instance, port) (increase(sanset_mds_port_link_resets_total%s%s) <= %g)", psel, win, counterPerSec["sanset_mds_port_link_resets_total"]*2*step.Seconds()),
			"max(increase(sanset_mds_port_link_resets_total" + psel + win + usualOff + "))", 1},
		{"port-fec", "FEC corrected blocks per 5 min", fmt.Sprintf("max by (instance, port) (increase(sanset_mds_port_fec_corrected_total%s%s) <= %g)", psel, win, counterPerSec["sanset_mds_port_fec_corrected_total"]*2*step.Seconds()),
			"max(increase(sanset_mds_port_fec_corrected_total" + psel + win + usualOff + "))", 500},
		{"port-discards", "timeout discards per 5 min", fmt.Sprintf("max by (instance, port) (increase(sanset_mds_port_timeout_discards_total%s%s) <= %g)", psel, win, counterPerSec["sanset_mds_port_timeout_discards_total"]*2*step.Seconds()),
			"max(increase(sanset_mds_port_timeout_discards_total" + psel + win + usualOff + "))", 5},
		{"port-dirl", "DIRL limit (% of rate held back)", "100 - min by (instance, port) (min_over_time(sanset_mds_port_dirl_rate_percent" + psel + win + "))",
			"max(100 - min_over_time(sanset_mds_port_dirl_rate_percent" + psel + win + usualOff + "))", 10},
	} {
		ser, err := s.Metrics.QueryRange(ctx, x.expr, start, end, step)
		if err != nil || len(ser) == 0 {
			continue
		}
		have := map[int64]float64{}
		for _, p := range ser[0].Points {
			have[int64(p[0])] = p[1]
		}
		var pts [][2]float64
		for t := start; !t.After(end); t = t.Add(step) {
			pts = append(pts, [2]float64{float64(t.Unix()), have[t.Unix()]})
		}
		out = append(out, linkRise{x.kind, x.what, pts, x.floor, x.usual, 1})
	}
	return out
}
