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

// Pulls on time but numbers not stored: the Sources page says so. The
// external database's write errors are read from the built-in (where the
// collector's counters land), not from the external one the pages read.
func TestSourcesWriteProblem(t *testing.T) {
	now := time.Now().Unix()
	vmFor := func(answers map[string]float64) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.FormValue("query")
			res := ""
			for k, v := range answers {
				if strings.Contains(q, k) {
					res = fmt.Sprintf(`{"metric":{},"values":[[%d,"%g"]]}`, now, v)
				}
			}
			fmt.Fprintf(w, `{"status":"success","data":{"result":[%s]}}`, res)
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	for _, tc := range []struct {
		name          string
		builtin, extr map[string]float64
		want          string
	}{
		{"all fine", nil, nil, ""},
		{"vmagent refuses pushes", map[string]float64{"sanset_sink_errors_total": 6}, nil, "6 pushes of pulled numbers to vmagent failed"},
		{"external refuses its copy", map[string]float64{"sanset_extra_write_errors_total": 12}, nil, "failed 12 times"},
		// Counted only in the built-in: the same counter in the external
		// (from before it broke) is not what is read.
		{"external has stale counters only", nil, map[string]float64{"sanset_extra_write_errors_total": 5}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, e := vmFor(tc.builtin), vmFor(tc.extr)
			srv := &Server{Snaps: &Snapshots{}, Metrics: &VMClient{URL: b.URL}}
			srv.Metrics.Routes = srv.MetricsRoutes()
			if tc.name != "all fine" && tc.name != "vmagent refuses pushes" {
				cfg := &config.Config{}
				cfg.Metrics.URL = e.URL
				srv.applyMetricsLive(cfg)
			}
			var out sourcesResp
			if code := get(t, srv.Handler(), "/api/sources", &out); code != 200 {
				t.Fatalf("code %d", code)
			}
			if (tc.want == "") != (out.WriteProblem == "") || !strings.Contains(out.WriteProblem, tc.want) {
				t.Fatalf("WriteProblem %q, want %q", out.WriteProblem, tc.want)
			}
		})
	}
}
