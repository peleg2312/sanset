package metrics

import (
	"strings"
	"testing"
)

// One reason series per source: a new reason replaces the old, "" and
// ForgetInstance remove it (no frozen reason after a fix or a removal).
func TestSourceProblem(t *testing.T) {
	has := func(sub string) bool {
		for _, n := range Self.ListMetricNames() {
			if strings.HasPrefix(n, "sanset_source_problem_info") && strings.Contains(n, `instance="sw-p1"`) && strings.Contains(n, sub) {
				return true
			}
		}
		return false
	}
	count := func() int {
		n := 0
		for _, m := range Self.ListMetricNames() {
			if strings.HasPrefix(m, "sanset_source_problem_info") && strings.Contains(m, `instance="sw-p1"`) {
				n++
			}
		}
		return n
	}
	for _, step := range []struct {
		reason string
		want   int
	}{{"login refused (HTTP 401)", 1}, {"NX-API not\nlistening", 1}, {"", 0}, {"zones not read", 1}} {
		RecordPull(PullResult{Source: "mds", Instance: "sw-p1", Reason: step.reason})
		if count() != step.want || step.want == 1 && !has(strings.Join(strings.Fields(step.reason), " ")) {
			t.Errorf("reason %q: %d series, names %v", step.reason, count(), Self.ListMetricNames())
		}
	}
	ForgetInstance("sw-p1")
	SourceProblem("mds", "sw-p1", "x")
	if count() != 1 {
		t.Errorf("after forget and a new reason: %d", count())
	}
	SourceProblem("mds", "sw-p1", "")
	if count() != 0 {
		t.Errorf("cleared: %d", count())
	}
}
