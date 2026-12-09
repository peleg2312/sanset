package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// siteVM answers as VictoriaMetrics v1.158.0 does (measured with the real
// binary): a path it does not serve is 400 text "unsupported path
// requested", a query over -search.maxQueryLen is 400 JSON. layout:
// "single" (default flags), "vmauth-cluster" (vmauth routing /insert/ and
// /select/ by path, tenant 0), "vmselect" (the vmselect itself).
func siteVM(t *testing.T, layout string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch layout {
		case "vmauth-cluster":
			switch {
			case strings.HasPrefix(p, "/insert/0/prometheus/"):
				p = strings.TrimPrefix(p, "/insert/0/prometheus")
				if p != "/api/v1/import/prometheus" {
					p = "-"
				}
			case strings.HasPrefix(p, "/select/0/prometheus/"):
				p = strings.TrimPrefix(p, "/select/0/prometheus")
				if p == "/api/v1/import/prometheus" {
					p = "-"
				}
			default:
				p = "-"
			}
		case "vmselect":
			p = strings.TrimPrefix(p, "/select/0/prometheus")
			if p == "/api/v1/import/prometheus" || p == r.URL.Path {
				p = "-"
			}
		}
		switch p {
		case "/api/v1/import/prometheus":
			w.WriteHeader(http.StatusNoContent)
		case "/api/v1/query", "/api/v1/query_range":
			_ = r.ParseForm()
			if q := r.Form.Get("query"); layout == "single" && len(q) > 16384 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprintf(w, `{"status":"error","errorType":"400","error":"too long query; got %d bytes; mustn't exceed `+"`-search.maxQueryLen=16384`"+` bytes"}`, len(q))
				return
			}
			w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
		case "/api/v1/status/buildinfo":
			w.Write([]byte(`{"status":"success","data":{"version":"v1.158.0"}}`))
		default:
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, "unsupported path requested: %q\n", r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestSettingsMetricsTestSiteLayouts(t *testing.T) {
	s, _ := settingsServer(t, "everyone")
	h := s.Handler()
	run := func(u string) []connCheck {
		b, _ := json.Marshal(map[string]any{"live": map[string]any{"url": u}})
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/settings/metrics/test", strings.NewReader(string(b)))
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		var out struct{ Checks []connCheck }
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if rec.Code != 200 || len(out.Checks) != 2 {
			t.Fatalf("%s: %d %s", u, rec.Code, rec.Body)
		}
		return out.Checks
	}
	// Default flags: short queries pass, SANset's long ones are refused.
	c := run(siteVM(t, "single").URL)
	if !c[0].OK || !c[1].OK || !strings.Contains(c[1].Warning, "-search.maxQueryLen=262144") {
		t.Fatalf("default flags: %+v", c)
	}
	// A cluster behind vmauth: one /select/ URL reads; writes go to /insert/.
	c = run(siteVM(t, "vmauth-cluster").URL + "/select/0/prometheus")
	if !c[0].OK || !strings.HasSuffix(c[0].URL, "/insert/0/prometheus") || !c[1].OK || strings.Contains(c[1].Warning, "maxQueryLen") {
		t.Fatalf("vmauth cluster: %+v", c)
	}
	// The vmselect itself: reads pass, the write fails and says why.
	c = run(siteVM(t, "vmselect").URL + "/select/0/prometheus")
	if c[0].OK || !strings.Contains(c[0].Detail, "unsupported path requested") || !strings.Contains(c[0].Detail, "vminsert") || !c[1].OK {
		t.Fatalf("vmselect: %+v", c)
	}
}

// VictoriaMetrics' buildinfo says "2.24.0" (Prometheus compatibility,
// v1.158.0 measured): the test must not print that as its version.
func TestBuildVersion(t *testing.T) {
	for _, tc := range []struct{ info, metrics, want string }{
		{`{"status":"success","data":{"version":"2.24.0"}}`, `vm_app_version{version="victoria-metrics-20251010-v1.158.0", short_version="v1.158.0"} 1` + "\n", "VictoriaMetrics v1.158.0"},
		{`{"status":"success","data":{"version":"2.24.0"}}`, "", "VictoriaMetrics"},
		{`{"status":"success","data":{"version":"2.53.0","revision":"abc","branch":"HEAD"}}`, "", "Prometheus 2.53.0"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/status/buildinfo":
				fmt.Fprint(w, tc.info)
			case "/metrics":
				if tc.metrics == "" {
					w.WriteHeader(404)
				}
				fmt.Fprint(w, "vm_other 1\n"+tc.metrics)
			}
		}))
		got := buildVersion(t.Context(), srv.Client(), func(*http.Request) {}, srv.URL)
		srv.Close()
		if got != tc.want {
			t.Errorf("%s: %q, want %q", tc.info, got, tc.want)
		}
	}
}
