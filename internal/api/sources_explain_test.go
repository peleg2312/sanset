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

// The Sources page says why a source fails (reason and hint, from
// sanset_source_last_error_timestamp), calls a source whose last cycle got
// only part of the data "half working" (late, not failing, not stale) with
// the part it missed (a switch's zones not read), clears the reason once a
// good cycle came after it, counts data problems, and lists paused sources.
func TestSourcesExplainProblems(t *testing.T) {
	// ApplyConfig below sets the process-wide limits from a bare config (all
	// zero): put the defaults back, or every later test sees every path off.
	t.Cleanup(func() { SetThresholds(config.DefaultThresholds) })
	now := time.Now().Unix()
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		one := func(src, inst string, v int64, extra string) string {
			return fmt.Sprintf(`{"metric":{"source":%q,"instance":%q%s},"values":[[%d,"%d"]]}`, src, inst, extra, now, v)
		}
		errL := func(kind, reason, hint string) string {
			return fmt.Sprintf(`,"kind":%q,"reason":%q,"detail":"x","hint":%q`, kind, reason, hint)
		}
		var res []string
		switch {
		case strings.Contains(q, "sanset_source_last_error_timestamp"):
			res = []string{
				one("unisphere", "unis-ca", now-60, errL("failed", "the source's TLS certificate is not signed by a CA SANset trusts", "set ca_file")),
				one("unisphere", "unis-half", now-60, errL("partial", "array 0001 answered HTTP 500", "")),
				one("aria", "aria-ok", now-900, errL("failed", "no answer in time", "")), // before its last success: over
				one("powerflex", "pf-new", now-60, errL("failed", "the source refused the user name or password", "")),
				one("mds", "mds-a1", now-30, errL("partial", "zones not read, last ones kept: command refused", "")),
			}
		case strings.Contains(q, "last_success"):
			res = []string{one("aria", "aria-ok", now-120, ""), one("unisphere", "unis-half", now-60, ""), one("unisphere", "unis-ca", now-7200, ""), one("mds", "mds-a1", now-30, "")}
		case strings.Contains(q, "progress"):
			res = []string{one("mds", "mds-a1", 1, ""), one("aria", "aria-ok", 1, "")}
		case strings.Contains(q, "failures"):
			res = []string{one("unisphere", "unis-ca", 12, ""), one("unisphere", "unis-half", 12, ""), one("powerflex", "pf-new", 3, "")}
		case strings.Contains(q, "sanset_source_problems_total"):
			res = []string{one("unisphere", "unis-half", 2, `,"kind":"shrink_kept_last_good"`)}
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
		mk("pf-new", "powerflex", false), mk("mds-a1", "mds", false), mk("ocp-new", "openshift", false), mk("ucs-off", "ucs", true)}})
	var out sourcesResp
	if code := get(t, srv.Handler(), "/api/sources", &out); code != 200 {
		t.Fatalf("code %d", code)
	}
	by := map[string]SourceStatus{}
	for _, s := range out.Sources {
		by[s.Name] = s
	}
	for _, tc := range []struct{ name, status, state, why, err, hint string }{
		{"unis-ca", "failing", "failing", "not signed by a CA SANset trusts", "not signed", "ca_file"},
		{"unis-half", "late", "half working", "array 0001", "array 0001", ""},
		{"aria-ok", "healthy", "working", "", "", ""},
		{"pf-new", "failing", "failing", "never succeeded: the source refused", "password", ""},
		{"mds-a1", "late", "half working", "zones not read", "zones not read", ""},
		{"ocp-new", "unknown", "not polled yet", "", "", ""},
		{"ucs-off", "paused", "paused", "paused", "", ""},
	} {
		s := by[tc.name]
		if s.Status != tc.status || s.State != tc.state || !strings.Contains(s.Why, tc.why) || !strings.Contains(s.Error, tc.err) || !strings.Contains(s.Hint, tc.hint) {
			t.Errorf("%s: status %q state %q why %q error %q hint %q", tc.name, s.Status, s.State, s.Why, s.Error, s.Hint)
		}
	}
	if by["aria-ok"].Error != "" {
		t.Errorf("error older than the last success still shown: %q", by["aria-ok"].Error)
	}
	if p := by["unis-half"].Problems; len(p) != 1 || p[0].Kind != "shrink_kept_last_good" || p[0].Count != 2 {
		t.Errorf("unis-half problems %v", p)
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
