package collector

import (
	"errors"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sched"
)

// One result series per source, replaced by the next cycle's.
func TestRecordResult(t *testing.T) {
	series := func() []string {
		var out []string
		for _, n := range metrics.Self.ListMetricNames() {
			if strings.HasPrefix(n, "sanset_source_result_timestamp") && strings.Contains(n, `instance="rr-1"`) {
				out = append(out, n)
			}
		}
		return out
	}
	p := metrics.PullResult{Source: "openshift", Instance: "rr-1"}
	for _, tc := range []struct {
		pull metrics.PullResult
		err  error
		want string
	}{
		{p, &httpx.StatusError{Path: "/api/v1/persistentvolumes", Code: 401}, `status="failed",reason="sign-in refused`},
		{metrics.PullResult{Source: "openshift", Instance: "rr-1", OK: true, Warn: "pods cannot be listed"}, nil, `status="partial",reason="pods cannot be listed"`},
		{p, sched.Partial(errors.New("one array down")), `status="partial"`},
		{p, nil, `status="ok",reason=""`},
	} {
		recordResult(tc.pull, tc.err)
		s := series()
		if len(s) != 1 || !strings.Contains(s[0], tc.want) {
			t.Errorf("%v: %v, want %s", tc.err, s, tc.want)
		}
	}
	metrics.ForgetInstance("rr-1")
	if s := series(); len(s) != 0 {
		t.Errorf("forgotten: %v", s)
	}
}
