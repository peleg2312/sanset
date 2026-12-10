package aria

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A release without the GET list (303 with no Location, 404, 405, 501, an HTML
// page, or a 400) is read with POST /resources/query; the way is kept.
func TestListAlternatives(t *testing.T) {
	for _, tc := range []struct {
		name string
		get  func(w http.ResponseWriter)
	}{
		{"303 no location", func(w http.ResponseWriter) { w.WriteHeader(303) }},
		{"404", func(w http.ResponseWriter) { http.NotFound(w, nil) }},
		{"405", func(w http.ResponseWriter) { w.WriteHeader(405) }},
		{"501", func(w http.ResponseWriter) { w.WriteHeader(501) }},
		{"400", func(w http.ResponseWriter) { http.Error(w, "unknown parameter adapterKind", 400) }},
		{"html 200", func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte("<html><body>sign in</body></html>"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SANSET_TEST_ARIA_PW", "pw")
			inner := fakeAria(t)
			defer inner.Close()
			var gets, posts atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == "GET" && r.URL.Path == pathList:
					gets.Add(1)
					tc.get(w)
				case r.Method == "POST" && r.URL.Path == pathResQuery:
					posts.Add(1)
					var b struct {
						AdapterKind  []string `json:"adapterKind"`
						ResourceKind []string `json:"resourceKind"`
					}
					json.NewDecoder(r.Body).Decode(&b)
					if len(b.ResourceKind) != 1 || len(b.AdapterKind) != 1 || b.AdapterKind[0] != "VMWARE" {
						http.Error(w, "bad body", 400)
						return
					}
					q := r.URL.Query()
					q.Set("resourceKind", b.ResourceKind[0])
					q.Set("adapterKind", "VMWARE")
					req, _ := http.NewRequest("GET", inner.URL+pathList+"?"+q.Encode(), nil)
					req.Header = r.Header.Clone()
					proxyReq(w, req)
				default:
					proxy(inner.URL, w, r)
				}
			}))
			defer srv.Close()
			c, err := New(testSource(srv.URL), nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := c.Login(t.Context()); err != nil {
				t.Fatal(err)
			}
			res, total, err := c.ListResources(t.Context())
			if err != nil || len(res) == 0 || len(res) != total {
				t.Fatalf("list: %d of %d, %v", len(res), total, err)
			}
			g := gets.Load()
			if posts.Load() == 0 {
				t.Fatal("POST /resources/query not used")
			}
			// Remembered: the next list does not ask the refused way again.
			if _, _, err := c.ListResources(t.Context()); err != nil {
				t.Fatal(err)
			}
			if gets.Load() != g {
				t.Errorf("GET asked again after it was learned not to work (%d -> %d)", g, gets.Load())
			}
			// An hour later the remembered way is dropped and tried afresh.
			c.learn.mu.Lock()
			e := c.learn.list["VirtualMachine"]
			e.at = time.Now().Add(-2 * time.Hour)
			c.learn.list["VirtualMachine"] = e
			c.learn.mu.Unlock()
			if _, _, err := c.ListResources(t.Context()); err != nil {
				t.Fatal(err)
			}
			if gets.Load() == g {
				t.Error("GET not tried again after the hour")
			}
		})
	}
}

func proxyReq(w http.ResponseWriter, req *http.Request) {
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	defer resp.Body.Close()
	for k, v := range resp.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(resp.StatusCode)
	buf := make([]byte, 1<<16)
	for {
		n, err := resp.Body.Read(buf)
		w.Write(buf[:n])
		if err != nil {
			return
		}
	}
}

// Every way refused: an error that says so, not an empty list.
func TestListNoWayWorks(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	inner := fakeAria(t)
	defer inner.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, pathList) || r.URL.Path == pathResQuery {
			w.WriteHeader(303)
			return
		}
		proxy(inner.URL, w, r)
	}))
	defer srv.Close()
	c, _ := New(testSource(srv.URL), nil)
	if err := c.Login(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, _, err := c.ListResources(t.Context())
	if err == nil || !strings.Contains(err.Error(), "none of the ways") {
		t.Fatalf("err = %v", err)
	}
}

// A release that refuses the optional "metrics" field of the stats query.
func TestStatsMetricsRefused(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	inner := fakeAria(t)
	defer inner.Close()
	var withM, withoutM atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pathQuery {
			proxy(inner.URL, w, r)
			return
		}
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		if _, ok := m["metrics"]; ok {
			withM.Add(1)
			http.Error(w, `{"message":"Unrecognized field \"metrics\""}`, 400)
			return
		}
		withoutM.Add(1)
		json.NewEncoder(w).Encode(map[string]any{"values": []any{map[string]any{"resourceId": "a", "stat-list": map[string]any{"stat": []any{}}}}})
	}))
	defer srv.Close()
	c, _ := New(testSource(srv.URL), nil)
	if err := c.Login(t.Context()); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for i := range 3 {
		a, err := c.QueryStats(t.Context(), []string{"a"}, now.Add(-time.Hour), now)
		if err != nil || !a.Seen["a"] {
			t.Fatalf("call %d: %v %v", i, a.Seen, err)
		}
	}
	if withM.Load() != 1 || withoutM.Load() != 3 {
		t.Errorf("with metrics %d, without %d; want 1 refused then 3 without", withM.Load(), withoutM.Load())
	}
}

// The release is read for the log; a missing /versions/current is fine.
func TestReleaseScheme(t *testing.T) {
	for _, tc := range []struct {
		name     string
		answer   func(w http.ResponseWriter)
		wantName string
	}{
		{"8.12", func(w http.ResponseWriter) {
			w.Write([]byte(`{"releaseName":"8.12.1","major":8,"minor":12,"minorMinor":1}`))
		}, "8.12.1"},
		{"8.14", func(w http.ResponseWriter) { w.Write([]byte(`{"major":8,"minor":14,"minorMinor":0}`)) }, "8.14.0"},
		{"9.0", func(w http.ResponseWriter) { w.Write([]byte(`{"releaseName":"9.0.0","major":9,"minor":0}`)) }, "9.0.0"},
		{"404", func(w http.ResponseWriter) { http.NotFound(w, nil) }, ""},
		{"html", func(w http.ResponseWriter) { w.Write([]byte("<html>login</html>")) }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SANSET_TEST_ARIA_PW", "pw")
			inner := fakeAriaSchemes(t, schemeOps, schemeLegacy)
			defer inner.Close()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == pathVersion {
					tc.answer(w)
					return
				}
				proxy(inner.URL, w, r)
			}))
			defer srv.Close()
			c, _ := New(testSource(srv.URL), nil)
			if err := c.Login(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := c.ReleaseName(t.Context()); got != tc.wantName {
				t.Errorf("release %q, want %q", got, tc.wantName)
			}
		})
	}
}
