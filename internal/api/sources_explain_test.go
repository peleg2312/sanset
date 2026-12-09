package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

// The Sources page says why a source fails (kind, reason, hint), calls a
// source with one array of several failing "half working" (not failing,
// not stale), clears the reason once a good cycle came after it, and lists
// paused sources.
func TestSourcesExplainProblems(t *testing.T) {
	now := time.Now().Unix()
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		one := func(src, inst string, v int64, extra string) string {
			return fmt.Sprintf(`{"metric":{"source":%q,"instance":%q%s},"values":[[%d,"%d"]]}`, src, inst, extra, now, v)
		}
		var res []string
		switch {
		case strings.Contains(q, "sanset_source_failure_timestamp"):
			res = []string{
				one("unisphere", "unis-ca", now-60, `,"kind":"tls_unknown_ca"`),
				one("unisphere", "unis-half", now-60, `,"kind":"server_error"`),
				one("aria", "aria-ok", now-900, `,"kind":"header_timeout"`), // before its last success: over
				one("mds", "mds-blip", now-60, `,"kind":"closed"`),
				one("powerflex", "pf-new", now-60, `,"kind":"auth"`),
			}
		case strings.Contains(q, "sanset_pull_partial"):
			res = []string{one("unisphere", "unis-half", 1, ""), one("aria", "aria-ok", 0, "")}
		case strings.Contains(q, "last_success"):
			// A partial cycle records its success too (collector store).
			res = []string{one("aria", "aria-ok", now-120, ""), one("unisphere", "unis-half", now-60, ""), one("mds", "mds-blip", now-300, ""), one("unisphere", "unis-ca", now-7200, "")}
		case strings.Contains(q, "failures"):
			res = []string{one("unisphere", "unis-ca", 12, ""), one("unisphere", "unis-half", 12, ""), one("powerflex", "pf-new", 3, ""), one("mds", "mds-blip", 1, "")}
		}
		fmt.Fprintf(w, `{"status":"success","data":{"result":[%s]}}`, strings.Join(res, ","))
	}))
	defer vm.Close()
	mk := func(name, typ string, off bool) config.Source {
		s := config.Source{Name: name, Type: typ, URL: "https://" + name, Disabled: off}
		s.Interval.Duration = 5 * time.Minute
		return s
	}
	srv := &Server{Snaps: &Snapshots{}, Metrics: &VMClient{URL: vm.URL}}
	srv.ApplyConfig(&config.Config{Sources: []config.Source{mk("unis-ca", "unisphere", false), mk("unis-half", "unisphere", false), mk("aria-ok", "aria", false),
		mk("mds-blip", "mds", false), mk("pf-new", "powerflex", false), mk("ocp-new", "openshift", false), mk("ucs-off", "ucs", true)}})
	var out sourcesResp
	if code := get(t, srv.Handler(), "/api/sources", &out); code != 200 {
		t.Fatalf("code %d", code)
	}
	by := map[string]SourceStatus{}
	for _, s := range out.Sources {
		by[s.Name] = s
	}
	for _, tc := range []struct{ name, status, state, problem, why, hint string }{
		{"unis-ca", "failing", "failing", "tls_unknown_ca", "not signed by a CA SANset trusts", ""},
		{"unis-half", "late", "half working", "server_error", "half working", ""},
		{"aria-ok", "healthy", "working", "", "", ""},
		{"mds-blip", "healthy", "working", "closed", "", ""}, // one failed cycle, success within its interval: still working
		{"pf-new", "failing", "failing", "auth", "never succeeded", ""},
		{"pf-new", "failing", "failing", "auth", "password", ""},
		{"ocp-new", "unknown", "not polled yet", "", "", ""},
		{"ucs-off", "paused", "paused", "", "paused", ""},
	} {
		s := by[tc.name]
		if s.Status != tc.status || s.State != tc.state || s.ProblemKind != tc.problem || !strings.Contains(s.Why, tc.why) || !strings.Contains(s.Hint, tc.hint) {
			t.Errorf("%s: status %q state %q problem %q why %q hint %q", tc.name, s.Status, s.State, s.ProblemKind, s.Why, s.Hint)
		}
	}
	if !strings.Contains(by["unis-ca"].Reason, "ca_file") {
		t.Errorf("reason lacks what to check: %q", by["unis-ca"].Reason)
	}
	// Half working: numbers aged from the last partial cycle, not stale.
	fr := buildFreshness(&out, &topology.SourceObjects{}, func(string) time.Duration { return 5 * time.Minute }, time.Now())
	for _, a := range fr.Sources {
		if a.Name == "unis-half" && a.Stale {
			t.Errorf("half-working source reads stale: %+v", a)
		}
		if a.Name == "ucs-off" {
			t.Errorf("paused source in freshness: %+v", a)
		}
	}
}
