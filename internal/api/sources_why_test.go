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

// The Sources page says WHY a source fails (sanset_source_error_info), not
// only "no success for 20m"; an error older than the last success is gone.
func TestSourcesWhy(t *testing.T) {
	now := time.Now().Unix()
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		one := func(inst string, v float64, extra string) string {
			return fmt.Sprintf(`{"metric":{"source":"aria","instance":%q%s},"values":[[%d,"%g"]]}`, inst, extra, now, v)
		}
		var res []string
		switch {
		case strings.Contains(q, "last_success"):
			res = []string{one("down", float64(now-3600), ""), one("fixed", float64(now-60), ""), one("partial", float64(now-400), "")}
		case strings.Contains(q, "progress"):
			res = []string{one("down", 1, ""), one("fixed", 1, ""), one("partial", 1, "")}
		case strings.Contains(q, "error_info"):
			res = []string{
				one("down", float64(now-1200), `,"reason":"old reason"`),
				one("down", float64(now-60), `,"reason":"sign-in held after a refused one (AD lockout protection)"`),
				one("fixed", float64(now-600), `,"reason":"HTTP 503: the source is unavailable or overloaded"`),
				one("partial", float64(now-100), `,"reason":"Aria answers, but its newest numbers are from 08:05"`),
				one("never", float64(now-100), `,"reason":"TLS: the certificate is signed by a CA SANset does not trust (set ca_file)"`),
			}
		}
		fmt.Fprintf(w, `{"status":"success","data":{"result":[%s]}}`, strings.Join(res, ","))
	}))
	defer vm.Close()
	var srcs []config.Source
	for _, n := range []string{"down", "fixed", "partial", "never"} {
		s := config.Source{Name: n, Type: "aria", URL: "https://" + n}
		s.Interval.Duration = 5 * time.Minute
		srcs = append(srcs, s)
	}
	srv := &Server{Snaps: &Snapshots{}, Metrics: &VMClient{URL: vm.URL}, Sources: SourceList(srcs)}
	var out sourcesResp
	if code := get(t, srv.Handler(), "/api/sources", &out); code != 200 {
		t.Fatalf("code %d", code)
	}
	by := map[string]SourceStatus{}
	for _, s := range out.Sources {
		by[s.Name] = s
	}
	tests := []struct{ name, status, why string }{
		{"down", "failing", "AD lockout"},
		{"fixed", "healthy", ""},
		{"partial", "late", "newest numbers"},
		{"never", "failing", "ca_file"},
	}
	for _, tc := range tests {
		st := by[tc.name]
		if st.Status != tc.status || (tc.why == "" && st.Why != "") || !strings.Contains(st.Why, tc.why) {
			t.Errorf("%s: %s %q, want %s with %q", tc.name, st.Status, st.Why, tc.status, tc.why)
		}
	}
	if by["fixed"].LastError != "" {
		t.Errorf("an error before the last success is shown: %q", by["fixed"].LastError)
	}
}
