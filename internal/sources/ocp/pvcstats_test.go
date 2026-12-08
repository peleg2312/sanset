package ocp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseVector(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "thanos-used.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v promVector
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	ss, err := ParseVector(&v, "sanset_pvc_used_bytes", "ocp-prod")
	if err != nil {
		t.Fatal(err)
	}
	if len(ss) != 2 {
		t.Fatalf("%d samples, want 2 (no namespace and unparsable values dropped)", len(ss))
	}
	s := ss[0]
	if s.Value != 104857600000 || s.Time.Unix() != 1765200000 {
		t.Errorf("sample %+v: value and the source's own timestamp", s)
	}
	labels := map[string]string{}
	for _, l := range s.Labels {
		labels[l.Name] = l.Value
	}
	if labels["instance"] != "ocp-prod" || labels["namespace"] != "billing" || labels["pvc"] != "db-data" {
		t.Errorf("labels %v", labels)
	}
	if _, err := ParseVector(&promVector{Status: "error"}, "x", "c"); err == nil {
		t.Error("error status accepted")
	}
}

// TestCyclePVCStats: with a thanos_url the cycle reads both queries every
// 15 minutes with the Thanos token, and the inventory is unaffected when Thanos fails.
func TestCyclePVCStats(t *testing.T) {
	srv := fakeAPI(t)
	defer srv.Close()
	var calls int
	fail := false
	th := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "Bearer thanos-token" || r.URL.Path != "/api/v1/query" {
			w.WriteHeader(401)
			return
		}
		if fail {
			w.WriteHeader(500)
			return
		}
		if !strings.Contains(r.URL.Query().Get("query"), "kubelet_volume_stats_") {
			t.Errorf("query %s", r.URL.Query().Get("query"))
		}
		b, _ := os.ReadFile(filepath.Join("testdata", "thanos-used.json"))
		w.Write(b)
	}))
	defer th.Close()
	src := source(t, srv.URL)
	tok := filepath.Join(t.TempDir(), "thanos")
	os.WriteFile(tok, []byte("thanos-token\n"), 0o600)
	src.OCP.ThanosURL, src.OCP.ThanosTokenFile = th.URL, tok
	src.Budget.Retries = new(int)
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c, t.TempDir())
	now := time.Now()
	r, err := col.Cycle(context.Background(), now)
	if err != nil || len(r.Perf) != 4 || calls != 2 {
		t.Fatalf("err %v, %d samples, %d calls", err, len(r.Perf), calls)
	}
	if r, _ := col.Cycle(context.Background(), now.Add(5*time.Minute)); len(r.Perf) != 0 || calls != 2 {
		t.Fatalf("read again within 15 minutes: %d calls", calls)
	}
	fail = true
	r, err = col.Cycle(context.Background(), now.Add(PVCStatsEvery))
	if err != nil || len(r.Perf) != 0 || r.Inventory != nil && len(r.Inventory.PVs) == 0 {
		t.Fatalf("a Thanos failure must not fail the cycle: %v", err)
	}
}
