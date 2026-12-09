package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

// The Sources page says why a source fails, not only for how long, and
// names data problems of a source that still answers.
func TestSourcesErrorReason(t *testing.T) {
	now := time.Now().Unix()
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		one := func(src, inst string, v float64, extra string) string {
			return fmt.Sprintf(`{"metric":{"source":%q,"instance":%q%s},"values":[[%d,"%g"]]}`, src, inst, extra, now, v)
		}
		var res []string
		switch {
		case strings.Contains(q, "last_success"):
			res = []string{one("mds", "sw-down", float64(now-3600), ""), one("mds", "sw-partial", float64(now-60), ""),
				one("mds", "sw-fixed", float64(now-60), ""), one("ucs", "ucsc", float64(now-60), "")}
		case strings.Contains(q, "progress"):
			res = []string{one("mds", "sw-down", 1, ""), one("mds", "sw-partial", 1, ""), one("mds", "sw-fixed", 1, ""), one("ucs", "ucsc", 1, "")}
		case strings.Contains(q, "source_error_info"):
			res = []string{
				one("mds", "sw-down", float64(now-30), `,"reason":"TLS certificate not trusted (check ca_file): x509"`),
				one("mds", "sw-down", float64(now-4000), `,"reason":"an older reason"`),
				one("mds", "sw-partial", float64(now-59), `,"reason":"switch answered fewer outputs than asked"`),
				one("mds", "sw-fixed", float64(now-900), `,"reason":"connection refused"`),
				one("ucs", "ucsc", 0, `,"reason":"cleared"`),
			}
		case strings.Contains(q, "source_problems"):
			res = []string{one("ucs", "ucsc", 2, `,"kind":"shrink_kept_last_good"`), one("ucs", "ucsc", 0.2, `,"kind":"rounding"`)}
		case strings.Contains(q, "failures"):
			res = []string{one("mds", "sw-down", 12, "")}
		}
		fmt.Fprintf(w, `{"status":"success","data":{"result":[%s]}}`, strings.Join(res, ","))
	}))
	defer vm.Close()
	mk := func(name, typ string) config.Source {
		s := config.Source{Name: name, Type: typ, URL: "https://" + name}
		s.Interval.Duration = 5 * time.Minute
		return s
	}
	srv := &Server{Snaps: &Snapshots{}, Metrics: &VMClient{URL: vm.URL},
		Sources: SourceList([]config.Source{mk("sw-down", "mds"), mk("sw-partial", "mds"), mk("sw-fixed", "mds"), mk("ucsc", "ucs")})}
	var out sourcesResp
	if code := get(t, srv.Handler(), "/api/sources", &out); code != 200 {
		t.Fatalf("code %d", code)
	}
	by := map[string]SourceStatus{}
	for _, s := range out.Sources {
		by[s.Name] = s
	}
	for _, tc := range []struct{ name, status, why, lastErr string }{
		{"sw-down", "failing", "no success for 1h: TLS certificate not trusted (check ca_file): x509", "TLS certificate not trusted (check ca_file): x509"},
		{"sw-partial", "healthy", "", "switch answered fewer outputs than asked"},
		{"sw-fixed", "healthy", "", ""},
		{"ucsc", "healthy", "", ""},
	} {
		s := by[tc.name]
		if s.Status != tc.status || s.Why != tc.why || s.LastError != tc.lastErr {
			t.Errorf("%s: status %q why %q lastErr %q, want %q %q %q", tc.name, s.Status, s.Why, s.LastError, tc.status, tc.why, tc.lastErr)
		}
	}
	if p := by["ucsc"].Problems; len(p) != 1 || p["shrink_kept_last_good"] != 2 {
		t.Errorf("ucsc problems %v", p)
	}
}
