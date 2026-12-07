package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSettingsMetricsPlan(t *testing.T) {
	s, _ := settingsServer(t, "everyone")
	h := s.Handler()
	var cur settingsResp
	get(t, h, "/api/settings", &cur)
	if cur.Metrics.Plan != nil || cur.Metrics.Deployed.Mode != "" {
		t.Fatalf("fresh: %+v", cur.Metrics)
	}
	plan := map[string]any{"mode": "external", "write_urls": []string{"https://vm1.corp/api/v1/write", "  "}, "read_url": "https://vm1.corp/",
		"username": "sanset", "password_key": "vm-pw", "ca_file": "ca.crt"}
	b, _ := json.Marshal(map[string]any{"version": cur.Version, "value": plan})
	rec, got := put(t, h, "PUT", "/api/settings/metrics", string(b))
	if rec.Code != 200 || got.Metrics.Plan == nil || len(got.Metrics.Plan.WriteURLs) != 1 || got.Metrics.Plan.ReadURL != "https://vm1.corp" || got.Metrics.Applied ||
		!strings.Contains(got.Metrics.Values, "passwordKey: \"vm-pw\"") || !strings.Contains(got.History[0].What, "external, 1 write URL") {
		t.Fatalf("plan: %d %s", rec.Code, rec.Body)
	}
	// The plan does not change what runs.
	if s.Metrics != nil {
		t.Fatal("plan applied to the running api")
	}
	// Invalid plans are refused with the reason.
	for body, want := range map[string]string{
		`{"mode":"external","write_urls":["https://vm1.corp"],"read_url":"https://vm1.corp"}`:                                              "write path",
		`{"mode":"external","write_urls":["https://a/api/v1/write"],"read_url":"x"}`:                                                       "read URL",
		`{"mode":"external","write_urls":["https://a/w"],"read_url":"https://a","password_key":"p","bearer_token_key":"t","username":"u"}`: "not both",
		`{"mode":"builtin","replicas":2,"retention":"1 year"}`:                                                                             "retention",
		`{"mode":"prometheus"}`: "builtin or external",
	} {
		b, _ := json.Marshal(map[string]any{"version": got.Version, "value": json.RawMessage(body)})
		if rec, _ := put(t, h, "PUT", "/api/settings/metrics", string(b)); rec.Code != 400 || !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	b, _ = json.Marshal(map[string]any{"version": got.Version, "value": map[string]any{"mode": "builtin", "replicas": 2, "retention": "180d", "write_urls": []string{"https://x/api/v1/write"}}})
	rec, got = put(t, h, "PUT", "/api/settings/metrics", string(b))
	if rec.Code != 200 || got.Metrics.Plan.Mode != "builtin" || len(got.Metrics.Plan.WriteURLs) != 0 || !strings.Contains(got.Metrics.Values, "retention: 180d") {
		t.Fatalf("builtin plan: %d %s", rec.Code, rec.Body)
	}
}

func TestSettingsMetricsTest(t *testing.T) {
	var gotAuth []string
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = append(gotAuth, r.Header.Get("Authorization"))
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v1/write":
			w.WriteHeader(http.StatusNoContent)
		case "/api/v1/query":
			w.Write([]byte(`{"status":"success","data":{"resultType":"scalar","result":[0,"1"]}}`))
		case "/api/v1/status/buildinfo":
			w.Write([]byte(`{"status":"success","data":{"version":"v1.158.0"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer vm.Close()
	s, _ := settingsServer(t, "everyone")
	h := s.Handler()
	run := func(token string) []connCheck {
		body, _ := json.Marshal(map[string]any{"token": token, "plan": map[string]any{"mode": "external", "write_urls": []string{vm.URL + "/api/v1/write", vm.URL + "/nope"}, "read_url": vm.URL, "bearer_token_key": "vm-token"}})
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/settings/metrics/test", strings.NewReader(string(body)))
		h.ServeHTTP(rec, req)
		var out struct{ Checks []connCheck }
		json.Unmarshal(rec.Body.Bytes(), &out)
		if rec.Code != 200 || len(out.Checks) != 3 {
			t.Fatalf("test: %d %s", rec.Code, rec.Body)
		}
		return out.Checks
	}
	c := run("tok")
	if !c[0].OK || c[1].OK || !strings.Contains(c[1].Detail, "404") || !c[2].OK || !strings.Contains(c[2].Detail, "v1.158.0") {
		t.Fatalf("good token: %+v", c)
	}
	c = run("bad")
	if c[0].OK || !strings.Contains(c[0].Detail, "wrong username") {
		t.Fatalf("bad token: %+v", c)
	}
	// Refused for someone who may not edit.
	s2, _ := settingsServer(t, "nobody")
	rec := httptest.NewRecorder()
	s2.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/settings/metrics/test", strings.NewReader(`{}`)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("nobody: %d", rec.Code)
	}
}
