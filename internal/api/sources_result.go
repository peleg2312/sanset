package api

import (
	"context"
	"time"
)

// SourceResult is how a source's last cycle ended and why, from
// sanset_source_result_timestamp (collector recordResult).
type SourceResult struct {
	Status string // ok, partial, failed
	Reason string
	At     time.Time
}

// sourceResults reads the newest result per source/instance of the last
// hour: the series with the latest cycle time wins (an older failure that a
// later cycle replaced is no longer the answer).
func (s *Server) sourceResults(ctx context.Context, now time.Time) map[string]SourceResult {
	out := map[string]SourceResult{}
	if s.Metrics == nil {
		return out
	}
	ser, err := s.Metrics.QueryRange(ctx, "max by (source, instance, status, reason) (last_over_time(sanset_source_result_timestamp[1h]))", now, now, time.Minute)
	if err != nil {
		return out
	}
	for _, x := range ser {
		n := len(x.Points)
		if n == 0 {
			continue
		}
		at := time.Unix(int64(x.Points[n-1][1]), 0)
		k := x.Labels["source"] + "/" + x.Labels["instance"]
		if cur, ok := out[k]; ok && !at.After(cur.At) {
			continue
		}
		out[k] = SourceResult{Status: x.Labels["status"], Reason: x.Labels["reason"], At: at}
	}
	return out
}

// withReason adds the last cycle's reason to the status line: "no success
// for 25m: sign-in refused (HTTP 401 ...)"; a healthy source whose last
// cycle was partial says what it could not read.
func withReason(status, why, result, reason string) string {
	if reason == "" || result == "ok" {
		return why
	}
	switch {
	case why == "":
		if result == "partial" {
			return "partly read: " + reason
		}
		return "last cycle failed: " + reason
	case status == "failing" || status == "late" || result == "failed":
		return why + ": " + reason
	}
	return why
}

