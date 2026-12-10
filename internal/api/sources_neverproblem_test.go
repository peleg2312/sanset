package api

import (
	"strings"
	"testing"
	"time"
)

// A source that never succeeded says why (UCS Central session limit): the
// collector's own reason belongs in Why, not only in Problem.
func TestClassifyNeverSucceededProblem(t *testing.T) {
	fh := 1.0
	for _, tc := range []struct{ problem, want string }{
		{"", "never succeeded"},
		{"sign-in failed: error 572: User reached maximum session limit", "never succeeded: sign-in failed: error 572: User reached maximum session limit"},
	} {
		st := &SourceStatus{FailuresHour: &fh, Problem: tc.problem}
		status, why := classify(st, 5*time.Minute, time.Now())
		if status != "failing" || why != tc.want || !strings.HasPrefix(why, "never succeeded") {
			t.Errorf("%q: %s / %q, want failing / %q", tc.problem, status, why, tc.want)
		}
	}
}
