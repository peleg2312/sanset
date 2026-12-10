package ocp

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
)

// A proxy or API server that refuses the pod field selector (400, 404, a
// non-JSON 200, a 303 with no Location) must not lose the pod links; the
// refusal is remembered, so the next read does not ask again.
func TestPodSelectorRefusedFallsBack(t *testing.T) {
	for _, tc := range []struct {
		name  string
		refus func(w http.ResponseWriter)
	}{
		{"400", func(w http.ResponseWriter) {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"message":"field label not supported"}`)
		}},
		{"404", func(w http.ResponseWriter) { w.WriteHeader(404) }},
		{"html", func(w http.ResponseWriter) { fmt.Fprint(w, "<html>login</html>") }},
		{"303", func(w http.ResponseWriter) { w.WriteHeader(303) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var withSel, without atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/persistentvolumes":
					fmt.Fprint(w, `{"items":[{"metadata":{"name":"pv1"},"spec":{"claimRef":{"namespace":"a","name":"data"}},"status":{"phase":"Bound"}}]}`)
				case "/api/v1/pods":
					if r.URL.Query().Get("fieldSelector") != "" {
						withSel.Add(1)
						tc.refus(w)
						return
					}
					without.Add(1)
					fmt.Fprint(w, `{"items":[{"metadata":{"name":"p","namespace":"a"},"spec":{"volumes":[{"name":"v","persistentVolumeClaim":{"claimName":"data"}}]},"status":{"phase":"Running"}},
{"metadata":{"name":"done","namespace":"a"},"spec":{"volumes":[{"name":"v","persistentVolumeClaim":{"claimName":"data"}}]},"status":{"phase":"Succeeded"}}]}`)
				default:
					fmt.Fprint(w, `{"items":[]}`)
				}
			}))
			defer srv.Close()
			c, _ := New(source(t, srv.URL), nil)
			for i := 0; i < 2; i++ {
				inv, err := c.ReadInventory(context.Background(), time.Now())
				if err != nil {
					t.Fatal(err)
				}
				if inv.PodsErr != "" || len(inv.PVs[0].Pods) != 1 || inv.PVs[0].Pods[0] != "a/p" {
					t.Fatalf("read %d: pods %v err %q", i, inv.PVs[0].Pods, inv.PodsErr)
				}
			}
			if withSel.Load() != 1 {
				t.Errorf("selector asked %d times, want once (remembered)", withSel.Load())
			}
		})
	}
}

func TestDerivedAuthorize(t *testing.T) {
	for in, want := range map[string]string{
		"https://api.ocp1.example.com:6443": "https://oauth-openshift.apps.ocp1.example.com/oauth/authorize",
		"https://kube.example.com":          "",
	} {
		if got := derivedAuthorize(in); got != want {
			t.Errorf("%s: %q want %q", in, got, want)
		}
	}
	if !strings.Contains(thanosWhy(source(t, "https://x"), &httpx.StatusError{Method: "GET", Path: "/api/v1/query", Code: 404}, time.Now()), "thanos-querier route") {
		t.Error("404 from Thanos has no plain advice")
	}
}
