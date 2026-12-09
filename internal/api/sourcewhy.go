package api

import (
	"context"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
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

// sourceWhy adds the plain reason of the newest failure to a source that is
// not healthy, when that failure is newer than its last success: "failing:
// never succeeded" becomes "never succeeded: the source's TLS certificate is
// not signed by a CA SANset trusts: set ca_file ...".
func sourceWhy(st *SourceStatus, f failureKind) {
	if st.Status == "healthy" || f.Kind == "" {
		return
	}
	if st.LastSuccess != nil && float64(*st.LastSuccess) >= f.At {
		return
	}
	text := httpx.KindText(f.Kind)
	if text == "" || f.Kind == httpx.KindOther {
		return
	}
	if st.Why == "" {
		st.Why = text
		return
	}
	st.Why += ": " + text
}
