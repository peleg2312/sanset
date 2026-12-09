package api

import (
	"context"
	"fmt"
	"time"
)

// writeProblem says, in one line for the Sources page, when samples the
// collector pulled do not reach the database the pages read; "" when they do.
//
// A source can be pulled on time (healthy on this page) while its numbers
// never get stored: vmagent refuses the collector's push (sanset_sink_errors_total),
// or the external VictoriaMetrics chosen on Settings > Metrics database
// refuses its copy (sanset_extra_write_errors_total, 401 after a password
// change, 400 on a wrong path). The pages read that external database, so
// they froze at the last good write with every source showing green; the
// errors were only in the collector's log.
func (s *Server) writeProblem(ctx context.Context, now time.Time) string {
	if s.Metrics == nil || s.Metrics.Direct != nil {
		return ""
	}
	sum := func(c *VMClient, q string) float64 {
		ser, err := c.QueryRange(ctx, q, now, now, time.Minute)
		if err != nil {
			return 0
		}
		t := 0.0
		for _, x := range ser {
			if n := len(x.Points); n > 0 {
				t += x.Points[n-1][1]
			}
		}
		return t
	}
	s.metricsMu.Lock()
	ext := ""
	if s.metricsLive != nil {
		ext = s.metricsLive.URL
	}
	s.metricsMu.Unlock()
	if ext != "" {
		// The collector's own counters reach the built-in (vmagent scrapes
		// it), not the external database that is refusing them.
		own := s.Metrics.Own()
		if n := sum(own, `sum(increase(sanset_extra_write_errors_total[15m])) + sum(increase(sanset_extra_write_dropped_total[15m]))`); n >= 1 {
			return fmt.Sprintf("Writes to the external metrics database %s failed %.0f times in the last 15 minutes. The pages read that database, so their numbers stop at its last good write; the built-in VictoriaMetrics still has everything. The collector log says why (\"external VictoriaMetrics write\"); Settings > Metrics database > Test connection checks it.", ext, n)
		}
	}
	if n := sum(s.Metrics, `sum(increase(sanset_sink_errors_total[15m]))`); n >= 1 {
		return fmt.Sprintf("%.0f pushes of pulled numbers to vmagent failed in the last 15 minutes: sources may show healthy while their numbers are missing. The collector asks the same window again next cycle; its log says why (\"sink write failed\").", n)
	}
	return ""
}
