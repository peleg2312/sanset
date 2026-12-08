package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// The sign-out list is merge-patched one key at a time (no read-modify-write),
// so three replicas signing people out together never drop each other's entries.
func TestSignoutConfigMap(t *testing.T) {
	var mu sync.Mutex
	data := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path != "/api/v1/namespaces/sanset/configmaps/sanset-signouts" || r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "forbidden", 403)
			return
		}
		switch r.Method {
		case http.MethodGet:
		case http.MethodPatch:
			if r.Header.Get("Content-Type") != "application/merge-patch+json" {
				http.Error(w, "bad type", 415)
				return
			}
			var p struct{ Data map[string]*string }
			b, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(b, &p); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			for k, v := range p.Data {
				if v == nil {
					delete(data, k)
				} else {
					data[k] = *v
				}
			}
		default:
			http.Error(w, "verb", 405)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]string{"name": "sanset-signouts"}, "data": data})
	}))
	defer srv.Close()
	st := SignoutConfigMap{CM: &ConfigMapStore{APIServer: srv.URL, Namespace: "sanset", Name: "sanset-signouts",
		Token: func() (string, error) { return "tok", nil }, Client: srv.Client()}}
	ctx := context.Background()
	if err := st.Revoke(ctx, map[string]int64{"a-1": 100, "b_2": 200}); err != nil {
		t.Fatal(err)
	}
	if err := st.Revoke(ctx, map[string]int64{"c": 300}); err != nil {
		t.Fatal(err)
	}
	if err := st.Forget(ctx, []string{"a-1"}); err != nil {
		t.Fatal(err)
	}
	got, err := st.Revoked(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["b_2"] != 200 || got["c"] != 300 {
		t.Errorf("list %v", got)
	}
	srv.Close()
	if _, err := st.Revoked(ctx); err == nil {
		t.Error("unreachable API read as an empty list")
	}
}
