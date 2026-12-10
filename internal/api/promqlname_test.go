package api

import (
	"context"
	"regexp"
	"strconv"
	"sync"
	"testing"
	"time"
)

// queryRec records queries and answers nothing.
// Safe for concurrent queries (estate loads ask several at once).
type queryRec struct {
	mu sync.Mutex
	qs []string
}

func (r *queryRec) QueryRange(_ context.Context, q string, _, _ time.Time, _ time.Duration) ([]Series, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.qs = append(r.qs, q)
	return nil, nil
}

// matcherRE returns the regex of label's =~ matcher in q, unquoted as
// PromQL does (Go string syntax); ok false when the string is invalid.
func matcherRE(q, label string) (string, bool) {
	m := regexp.MustCompile(label + `=~("(?:[^"\\]|\\.)*")`).FindStringSubmatch(q)
	if m == nil {
		return "", false
	}
	s, err := strconv.Unquote(m[1])
	return s, err == nil
}

// Storage group names with regex characters (SG.prod, App+DB, vm(1)) made
// the follow-up's latency query an invalid PromQL string (`\.` is not a
// string escape), so the whole comparison failed.
func TestSGLatencyDeltaNames(t *testing.T) {
	for _, tc := range []struct{ name, sg string }{
		{"plain", "SG_APP"},
		{"dot", "SG.prod"},
		{"plus and parens", "App+DB(1)"},
		{"brackets", "sg[a]"},
		{"quote and backslash", `sg"x\y`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &queryRec{}
			s := &Server{Metrics: &VMClient{Direct: rec}}
			now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
			s.sgLatencyDelta(context.Background(), []string{"000120000001/" + tc.sg}, now.Add(-4*time.Hour), now.Add(-3*time.Hour), now)
			if len(rec.qs) == 0 {
				t.Fatal("no query")
			}
			re, ok := matcherRE(rec.qs[0], "id")
			if !ok {
				t.Fatalf("invalid PromQL string in %s", rec.qs[0])
			}
			if !regexp.MustCompile("^(?:" + re + ")$").MatchString(tc.sg) {
				t.Fatalf("%q does not match %q", re, tc.sg)
			}
		})
	}
}
