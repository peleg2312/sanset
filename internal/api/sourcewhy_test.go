package api

import (
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/httpx"
)

// Settings > Sources said only "never succeeded" / "no success for 2h":
// now the plain reason of the newest failure follows, unless a success
// came after it.
func TestSourceWhy(t *testing.T) {
	ts := func(v int64) *int64 { return &v }
	tests := []struct {
		name string
		st   SourceStatus
		f    failureKind
		want string
	}{
		{"never succeeded, wrong CA", SourceStatus{Status: "failing", Why: "never succeeded"}, failureKind{httpx.KindTLSUnknownCA, 100}, "never succeeded: the source's TLS certificate is not signed by a CA SANset trusts: set ca_file"},
		{"paused sign-ins", SourceStatus{Status: "failing", Why: "no success for 2h", LastSuccess: ts(50)}, failureKind{httpx.KindAuthPaused, 100}, "no success for 2h: SANset stopped signing in"},
		{"failure older than success", SourceStatus{Status: "late", Why: "last cycle finished 80%", LastSuccess: ts(200)}, failureKind{httpx.KindDeadline, 100}, "last cycle finished 80%"},
		{"healthy", SourceStatus{Status: "healthy"}, failureKind{httpx.KindAuth, 100}, ""},
		{"unknown kind", SourceStatus{Status: "failing", Why: "never succeeded"}, failureKind{httpx.KindOther, 100}, "never succeeded"},
	}
	for _, tc := range tests {
		st := tc.st
		explainStatus(&st, tc.f, false)
		if !strings.HasPrefix(st.Why, tc.want) || (tc.want == "" && st.Why != "") {
			t.Errorf("%s: %q", tc.name, st.Why)
		}
	}
}
