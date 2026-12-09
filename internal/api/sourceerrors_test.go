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

// The Sources page says why a source fails (the collector's last error and
// what to fix), a partial cycle is "late" not "healthy", a paused source is
// listed as paused, and with VictoriaMetrics down the collector's errors
// still show.
func TestSourcesWhyPartialPaused(t *testing.T) {
	now := time.Now().Unix()
	vmUp := true
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !vmUp {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		q := r.FormValue("query")
		one := func(src, inst string, v float64) string {
			return fmt.Sprintf(`{"metric":{"source":%q,"instance":%q},"values":[[%d,"%g"]]}`, src, inst, now, v)
		}
		var res []string
		switch {
		case strings.Contains(q, "last_success"):
			res = []string{one("unisphere", "unis-1", float64(now-60))}
		case strings.Contains(q, "progress"):
			res = []string{one("unisphere", "unis-1", 1)}
		case strings.Contains(q, "failures"):
			res = []string{one("unisphere", "unis-1", 1), one("unisphere", "unis-2", 6)}
		}
		fmt.Fprintf(w, `{"status":"success","data":{"result":[%s]}}`, strings.Join(res, ","))
	}))
	defer vm.Close()
	col := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/sources/errors" {
			http.NotFound(w, r)
			return
		}
		at := time.Unix(now-30, 0).UTC().Format(time.RFC3339)
		fmt.Fprintf(w, `[{"Source":"unisphere","Instance":"unis-1","Error":"partial: array 000120000003: HTTP 503","At":%q,"Since":%q,"Fails":2,"Partial":true},
{"Source":"unisphere","Instance":"unis-2","Error":"Get \"https://u2:8443/univmax/restapi/version\": dial tcp 10.1.1.2:8443: connect: connection refused","At":%q,"Since":%q,"Fails":6}]`, at, at, at, at)
	}))
	defer col.Close()
	mk := func(name, typ string, off bool) config.Source {
		s := config.Source{Name: name, Type: typ, URL: "https://" + name, Disabled: off}
		s.Interval.Duration = 5 * time.Minute
		return s
	}
	srv := &Server{Snaps: &Snapshots{}, Metrics: &VMClient{URL: vm.URL}, CollectorURL: col.URL}
	srv.ApplyConfig(&config.Config{Sources: []config.Source{mk("unis-1", "unisphere", false), mk("unis-2", "unisphere", false), mk("pflex-2", "powerflex", true)}})
	read := func() map[string]SourceStatus {
		srv.srcCache.reset()
		var out sourcesResp
		if code := get(t, srv.Handler(), "/api/sources", &out); code != 200 {
			t.Fatalf("code %d", code)
		}
		by := map[string]SourceStatus{}
		for _, s := range out.Sources {
			by[s.Name] = s
		}
		return by
	}
	by := read()
	if u := by["unis-1"]; u.Status != "late" || !u.Partial || !strings.Contains(u.LastError, "000120000003") {
		t.Errorf("partial: %+v", u)
	}
	if u := by["unis-2"]; u.Status != "failing" || !strings.Contains(u.LastError, "connection refused") || !strings.Contains(u.Hint, "check the URL and port") || u.FailingSince == nil {
		t.Errorf("failing: %+v", u)
	}
	if p := by["pflex-2"]; p.Status != "paused" || !p.Paused {
		t.Errorf("paused source: %+v", p)
	}
	// Freshness never calls a paused source stale.
	var fr freshnessResp
	get(t, srv.Handler(), "/api/freshness", &fr)
	for _, a := range fr.Sources {
		if a.Name == "pflex-2" {
			t.Errorf("paused source in freshness: %+v", a)
		}
	}
	vmUp = false
	by = read()
	if u := by["unis-2"]; u.Status != "failing" || !strings.Contains(u.Hint, "check the URL") {
		t.Errorf("VictoriaMetrics down, collector error lost: %+v", u)
	}
	if p := by["pflex-2"]; p.Status != "paused" {
		t.Errorf("VictoriaMetrics down, paused source lost: %+v", p)
	}
	var down sourcesResp
	srv.srcCache.reset()
	get(t, srv.Handler(), "/api/sources", &down)
	if down.Error == "" || strings.Count(down.Error, "503") != 1 {
		t.Errorf("the store's error should be said once: %q", down.Error)
	}
}

func TestErrorHint(t *testing.T) {
	for _, tc := range []struct{ typ, err, want string }{
		{"aria", `Post "https://a/suite-api/api/auth/token/acquire": dial tcp 10.0.0.1:443: connect: connection refused`, "Aria is running"},
		{"unisphere", "GET /univmax/restapi/version: HTTP 401: Unauthorized", "username and password"},
		{"mds", `Post "https://mds/ins": tls: failed to verify certificate: x509: certificate signed by unknown authority`, "CA file"},
		{"powerflex", `dial tcp: lookup pflex.corp.local on 10.0.0.2:53: no such host`, "does not resolve"},
		{"ucs", `Post "https://ucs/xmlIM/central": context deadline exceeded (Client.Timeout exceeded while awaiting headers)`, "firewall"},
		{"aria", "GET /suite-api/api/resources: HTTP 403: Forbidden", "read-only"},
		{"openshift", "something odd", ""},
		{"unisphere", "tls: failed to verify certificate: x509: certificate has expired or is not yet valid: current time 2026-12-09T21:00:00Z is after 2026-12-01T00:00:00Z", "has expired"},
		{"mds", "tls: failed to verify certificate: x509: certificate is valid for mds-a01.corp.local, not 10.1.1.5", "name the certificate carries"},
	} {
		if got := errorHint(tc.typ, tc.err); !strings.Contains(got, tc.want) || (tc.want == "" && got != "") {
			t.Errorf("%s %q: %q, want %q", tc.typ, tc.err, got, tc.want)
		}
	}
}
