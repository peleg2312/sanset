package api

import (
	"context"
	"time"
)

// failureKinds reads, per "source/instance", the newest failure kind the
// collector recorded (collector.noteWhy) and when.
func (s *Server) failureKinds(ctx context.Context, now time.Time) map[string]failureKind {
	out := map[string]failureKind{}
	ser, err := s.Metrics.QueryRange(ctx, "max by (source, instance, kind) (last_over_time(sanset_source_failure_timestamp[1h]))", now, now, time.Minute)
	if err != nil {
		return out
	}
	for _, x := range ser {
		n := len(x.Points)
		if n == 0 {
			continue
		}
		k := x.Labels["source"] + "/" + x.Labels["instance"]
		if at := x.Points[n-1][1]; at > out[k].At {
			out[k] = failureKind{Kind: x.Labels["kind"], At: at}
		}
	}
	return out
}

type failureKind struct {
	Kind string
	At   float64 // unix seconds
}
