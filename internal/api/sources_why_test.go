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

func TestClassifyWhy(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	ago := func(d time.Duration) *int64 { v := now.Add(-d).Unix(); return &v }
	f := func(v float64) *float64 { return &v }
	tests := []struct {
		name      string
		st        SourceStatus
		want, why string
	}{
		{"failed once after a success", SourceStatus{LastSuccess: ago(6 * time.Minute), Error: "connection refused", ErrorKind: "failed", ErrorAt: ago(time.Minute)}, "late", "last cycle failed: connection refused"},
		{"failing long", SourceStatus{LastSuccess: ago(time.Hour), Error: "sign-in refused (HTTP 401)", ErrorKind: "failed", ErrorAt: ago(time.Minute)}, "failing", "no success for 1h: sign-in refused"},
		{"never, with reason", SourceStatus{Error: "TLS certificate is not trusted", ErrorKind: "failed", ErrorAt: ago(time.Minute)}, "failing", "never succeeded: TLS"},
		{"cannot start", SourceStatus{Error: "cannot start: no password file", ErrorKind: "config", ErrorAt: ago(time.Minute)}, "failing", "cannot start"},
		{"paused", SourceStatus{LastSuccess: ago(time.Hour), Error: "connection refused", ErrorKind: "failed", PausedUntil: ago(-10 * time.Minute)}, "failing", "paused for 10m more after failed cycles: connection refused"},
		{"partial for hours", SourceStatus{LastSuccess: ago(3 * time.Hour), Error: "partly failed: HTTP 503", ErrorKind: "partial", ErrorAt: ago(2 * time.Minute)}, "late", "partly failed: HTTP 503; last complete cycle 3h ago"},
		{"stuck", SourceStatus{LastSuccess: ago(time.Hour), RunningSince: ago(50 * time.Minute)}, "late", "running for 50m"},
		{"zero objects", SourceStatus{LastSuccess: ago(time.Minute), Objects: f(0), Interval: "5m", Type: "aria"}, "late", "0 objects"},
		{"kept", SourceStatus{LastSuccess: ago(time.Minute), Objects: f(10), Kept: []string{"volumes"}}, "late", "last good inventory is kept for volumes"},
		{"healthy", SourceStatus{LastSuccess: ago(time.Minute), Objects: f(10), Progress: f(1)}, "healthy", ""},
	}
	for _, tc := range tests {
		got, why := classify(&tc.st, 5*time.Minute, now)
		if got != tc.want || !strings.Contains(why, tc.why) {
			t.Errorf("%s: %s %q, want %s containing %q", tc.name, got, why, tc.want, tc.why)
		}
	}
}

// The collector's error series, problems and kept inventory reach the
// Sources answer; a source removed from the config is no row.
func TestSourcesShowWhy(t *testing.T) {
	now := time.Now().Unix()
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		one := func(src, inst string, v float64, extra string) string {
			return fmt.Sprintf(`{"metric":{"source":%q,"instance":%q%s},"values":[[%d,"%g"]]}`, src, inst, extra, now, v)
		}
		var res []string
		switch {
		case strings.Contains(q, "last_error"):
			res = []string{
				one("aria", "aria-1", float64(now-60), `,"kind":"failed","reason":"sign-in refused (HTTP 401)","detail":"GET /x: HTTP 401"`),
				one("aria", "aria-1", float64(now-4000), `,"kind":"failed","reason":"old","detail":"old"`),
				one("openshift", "ocp-1", float64(now-4000), `,"kind":"failed","reason":"over","detail":"over"`),
			}
		case strings.Contains(q, "last_success"):
			res = []string{one("aria", "aria-1", float64(now-3600), ""), one("openshift", "ocp-1", float64(now-60), ""), one("aria", "aria-removed", float64(now-60), ""),
				one("harvest-exporter", "ntap-01", float64(now-3600), "")}
		case strings.Contains(q, "interval"):
			res = []string{one("harvest-exporter", "ntap-01", 60, "")}
		case strings.Contains(q, "problems"):
			res = []string{one("openshift", "ocp-1", 3, `,"kind":"pv_size_unreadable"`)}
		case strings.Contains(q, "inventory_kept"):
			res = []string{one("openshift", "ocp-1", 1, `,"object":"pvs"`)}
		}
		fmt.Fprintf(w, `{"status":"success","data":{"result":[%s]}}`, strings.Join(res, ","))
	}))
	defer vm.Close()
	mk := func(name, typ string) config.Source {
		s := config.Source{Name: name, Type: typ, URL: "https://" + name}
		s.Interval.Duration = 5 * time.Minute
		return s
	}
	srv := &Server{Snaps: &Snapshots{}, Metrics: &VMClient{URL: vm.URL}, Sources: SourceList([]config.Source{mk("aria-1", "aria"), mk("ocp-1", "openshift")})}
	var out sourcesResp
	if code := get(t, srv.Handler(), "/api/sources", &out); code != 200 {
		t.Fatalf("code %d", code)
	}
	by := map[string]SourceStatus{}
	for _, s := range out.Sources {
		by[s.Name] = s
	}
	if _, ok := by["aria-removed"]; ok {
		t.Error("a source removed from the config is still a row")
	}
	a := by["aria-1"]
	if a.Status != "failing" || a.Error != "sign-in refused (HTTP 401)" || !strings.Contains(a.Why, "sign-in refused") || a.ErrorDetail == "" {
		t.Errorf("aria-1: %+v", a)
	}
	o := by["ocp-1"]
	if o.Error != "" {
		t.Errorf("an error older than the last success shows: %q", o.Error)
	}
	if len(o.Problems) != 1 || o.Problems[0].Count != 3 || len(o.Kept) != 1 || o.Status != "late" {
		t.Errorf("ocp-1: %+v", o)
	}
	if h := by["ntap-01"]; h.Interval != "1m" || h.Status != "failing" {
		t.Errorf("harvest exporter silent for an hour on a 1-minute job: %s %s (%s)", h.Interval, h.Status, h.Why)
	}
}

// A source whose cycles are partial (one array of five down) is not stale.
func TestFreshnessPartialNotStale(t *testing.T) {
	now := time.Now()
	old, recent := now.Add(-2*time.Hour).Unix(), now.Add(-2*time.Minute).Unix()
	src := &sourcesResp{Sources: []SourceStatus{
		{Type: "unisphere", Name: "u1", Interval: "5m", LastSuccess: &old, ErrorKind: "partial", ErrorAt: &recent, Error: "partly failed: HTTP 503"},
		{Type: "unisphere", Name: "u2", Interval: "5m", LastSuccess: &old, ErrorKind: "failed", ErrorAt: &recent, Error: "connection refused", Status: "failing"},
	}}
	f := buildFreshness(src, &topology.SourceObjects{}, func(string) time.Duration { return 5 * time.Minute }, now)
	for _, a := range f.Sources {
		if a.Name == "u1" && a.Stale {
			t.Error("partial source marked stale")
		}
		if a.Name == "u2" && (!a.Stale || !strings.Contains(a.Note, "connection refused")) {
			t.Errorf("failed source: stale %v note %q", a.Stale, a.Note)
		}
	}
}

// The Sources page says WHY a source fails (sanset_source_last_error_timestamp), not
// only "no success for 20m"; an error older than the last success is gone.
func TestSourcesWhyLastError(t *testing.T) {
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
		case strings.Contains(q, "last_error_timestamp"):
			res = []string{
				one("down", float64(now-1200), `,"kind":"failed","reason":"old reason"`),
				one("down", float64(now-60), `,"kind":"failed","reason":"sign-in held after a refused one (AD lockout protection)"`),
				one("fixed", float64(now-600), `,"kind":"failed","reason":"HTTP 503: the source is unavailable or overloaded"`),
				one("partial", float64(now-100), `,"kind":"partial","reason":"Aria answers, but its newest numbers are from 08:05"`),
				one("never", float64(now-100), `,"kind":"failed","reason":"TLS: the certificate is signed by a CA SANset does not trust (set ca_file)"`),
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
	if by["fixed"].Error != "" {
		t.Errorf("an error before the last success is shown: %q", by["fixed"].Error)
	}
}
