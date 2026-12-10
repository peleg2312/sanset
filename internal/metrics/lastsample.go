package metrics

import (
	"context"
	"fmt"
	"time"
)

// LastSampleTimes asks VictoriaMetrics for the newest stored sample time of
// metric for one source instance, per value of label by ("" for one value for
// the whole instance, under the key ""). Used when a collector takes over
// (leader failover, restart): its in-memory "last stored end" is empty, and
// starting from "now" would leave the hole of the failover to the gap
// checker, 10-15 minutes later. Looks back at most lookback. A series with no
// sample in that time is not in the answer. An error means "not known".
func LastSampleTimes(ctx context.Context, q *VMClient, metric, instance, by string, lookback time.Duration, now time.Time) (map[string]time.Time, error) {
	sel := fmt.Sprintf(`tlast_over_time(%s{instance=%q}[%ds])`, metric, instance, int(lookback.Seconds()))
	expr := "max(" + sel + ")"
	if by != "" {
		expr = fmt.Sprintf("max by (%s) (%s)", by, sel)
	}
	qctx, cancel := context.WithTimeout(ctx, DefaultQueryTimeout)
	defer cancel()
	series, err := q.QueryRange(qctx, expr, now, now, time.Minute)
	if err != nil {
		return nil, err
	}
	out := map[string]time.Time{}
	for _, s := range series {
		for _, p := range s.Points {
			if p[1] <= 0 || p[1] > float64(now.Add(time.Hour).Unix()) {
				continue
			}
			t := time.Unix(int64(p[1]), 0).UTC()
			k := s.Labels[by]
			if by == "" {
				k = ""
			}
			if t.After(out[k]) {
				out[k] = t
			}
		}
	}
	return out, nil
}
