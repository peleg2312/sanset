package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeVM is a VictoriaMetrics: import takes writes, query answers, and
// lun_labels counts 12 LUNs. It records each method and path.
func liveVM(t *testing.T, token string) (*httptest.Server, func() []string) {
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if token != "" && r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v1/import/prometheus":
			w.WriteHeader(http.StatusNoContent)
		case "/api/v1/query":
			if strings.Contains(r.URL.Query().Get("query"), "lun_labels") {
				w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"12"]}]}}`))
				return
			}
			w.Write([]byte(`{"status":"success","data":{"resultType":"scalar","result":[0,"1"]}}`))
		case "/api/v1/status/buildinfo":
			w.Write([]byte(`{"status":"success","data":{"version":"v1.158.0"}}`))
		case "/metrics":
			io.WriteString(w, "lun_labels{cluster=\"c1\",lun=\"l1\"} 1\nlun_labels{cluster=\"c1\",lun=\"l2\"} 1\nvolume_size{volume=\"v\"} 5\n")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), calls...) }
}

func TestSettingsMetricsLive(t *testing.T) {
	vm, _ := liveVM(t, "")
	harv, harvCalls := liveVM(t, "")
	s, _ := settingsServer(t, "everyone")
	h := s.Handler()
	var cur settingsResp
	get(t, h, "/api/settings", &cur)
	if cur.Metrics.Saved || cur.Metrics.InUse != "Built-in VictoriaMetrics" || cur.Metrics.Live.URL != "" {
		t.Fatalf("fresh: %+v", cur.Metrics)
	}
	save := func(v any) (*httptest.ResponseRecorder, settingsResp) {
		b, _ := json.Marshal(map[string]any{"version": cur.Version, "value": v})
		rec, got := put(t, h, "PUT", "/api/settings/metrics", string(b))
		if rec.Code == 200 {
			cur = got
		}
		return rec, got
	}
	// External VictoriaMetrics and Harvest's own database: tested, saved, live.
	rec, got := save(map[string]any{"url": vm.URL + "/ ", "harvest": map[string]any{"url": harv.URL}})
	if rec.Code != 200 || got.Metrics.Live.URL != vm.URL || !strings.Contains(got.Metrics.InUse, "External "+vm.URL) ||
		!strings.Contains(got.Metrics.Harvest, "read only") || !got.Metrics.Saved {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	if q := s.metricsRoutes.Pick("max(sanset_x)"); q == nil || q.URL != vm.URL {
		t.Fatalf("main route: %+v", q)
	}
	if q := s.metricsRoutes.Pick("last_over_time(lun_labels[2h])"); q == nil || q.URL != harv.URL {
		t.Fatalf("harvest route: %+v", q)
	}
	for _, c := range harvCalls() { // Harvest's database is never written
		if !strings.HasPrefix(c, "GET /api/v1/query") {
			t.Fatalf("harvest db call %s", c)
		}
	}
	// A database that does not answer is not saved.
	rec, _ = save(map[string]any{"url": "http://127.0.0.1:1"})
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "test failed") {
		t.Fatalf("down: %d %s", rec.Code, rec.Body)
	}
	// A key that is not mounted fails the test too (secrets never in the ConfigMap).
	rec, _ = save(map[string]any{"url": vm.URL, "bearer_token_key": "vm-token"})
	if rec.Code != 400 {
		t.Fatalf("unmounted key: %d %s", rec.Code, rec.Body)
	}
	// Exporters: scraped by the collector; tested here.
	rec, got = save(map[string]any{"harvest": map[string]any{"exporters": []string{strings.TrimPrefix(vm.URL, "http://"), " "}}})
	if rec.Code != 200 || got.Metrics.InUse != "Built-in VictoriaMetrics" || !strings.Contains(got.Metrics.Harvest, "1 exporter,") {
		t.Fatalf("exporters: %d %s", rec.Code, rec.Body)
	}
	if s.metricsRoutes.Pick("lun_labels") != nil {
		t.Fatal("routes kept")
	}
	for body, want := range map[string]string{
		`{"url":"ftp://x"}`:                                                           "http://",
		`{"url":"http://vm:8428/api/v1/write"}`:                                       "base URL only",
		`{"harvest":{"exporters":["h:1"],"url":"http://h:2"}}`:                        "not both",
		`{"harvest":{"exporters":["harvest01"]}}`:                                     "host:port",
		`{"url":"http://v","username":"u","password_key":"p","bearer_token_key":"t"}`: "not both",
		`{"mode":"external"}`:                                                         "unknown field",
	} {
		b, _ := json.Marshal(map[string]any{"version": cur.Version, "value": json.RawMessage(body)})
		if rec, _ := put(t, h, "PUT", "/api/settings/metrics", string(b)); rec.Code != 400 || !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	// Back to config.yaml: built-in.
	rec, got = put(t, h, "DELETE", "/api/settings/metrics?version="+cur.Version, "")
	if rec.Code != 200 || got.Metrics.Saved || got.Metrics.InUse != "Built-in VictoriaMetrics" {
		t.Fatalf("reset: %d %s", rec.Code, rec.Body)
	}
}

func TestSettingsMetricsTest(t *testing.T) {
	vm, _ := liveVM(t, "tok")
	exp, _ := liveVM(t, "")
	harv, _ := liveVM(t, "")
	s, _ := settingsServer(t, "everyone")
	h := s.Handler()
	run := func(body map[string]any) []connCheck {
		b, _ := json.Marshal(body)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/settings/metrics/test", strings.NewReader(string(b)))
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		var out struct{ Checks []connCheck }
		json.Unmarshal(rec.Body.Bytes(), &out)
		if rec.Code != 200 {
			t.Fatalf("test: %d %s", rec.Code, rec.Body)
		}
		return out.Checks
	}
	c := run(map[string]any{"token": "tok", "live": map[string]any{"url": vm.URL, "bearer_token_key": "vm-token"}})
	if len(c) != 2 || !c[0].OK || c[0].What != "write" || !c[1].OK || !strings.Contains(c[1].Detail, "v1.158.0") {
		t.Fatalf("good token: %+v", c)
	}
	c = run(map[string]any{"token": "bad", "live": map[string]any{"url": vm.URL, "bearer_token_key": "vm-token"}})
	if c[0].OK || !strings.Contains(c[0].Detail, "wrong username") {
		t.Fatalf("bad token: %+v", c)
	}
	c = run(map[string]any{"live": map[string]any{"harvest": map[string]any{"url": harv.URL}}})
	if len(c) != 1 || !c[0].OK || !strings.Contains(c[0].Detail, "lun_labels for 12 LUNs") {
		t.Fatalf("harvest db: %+v", c)
	}
	c = run(map[string]any{"live": map[string]any{"harvest": map[string]any{"exporters": []string{strings.TrimPrefix(exp.URL, "http://"), "127.0.0.1:1"}}}})
	if len(c) != 2 || !c[0].OK || !strings.Contains(c[0].Detail, "lun_labels for 2 LUNs") || c[1].OK {
		t.Fatalf("exporters: %+v", c)
	}
	s2, _ := settingsServer(t, "nobody")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/settings/metrics/test", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	s2.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("nobody: %d", rec.Code)
	}
}
