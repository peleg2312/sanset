package unisphere

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A Unisphere that refuses metric names Dell's code never asks: device calls
// ask only the vendor set, and HostMBs / ResponseTime are derived.
func TestDeviceVendorMetricsOnly(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	known := map[string]bool{}
	for _, m := range vendorDeviceMetrics {
		known[m] = true
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Metrics []string `json:"metrics"`
		}
		json.NewDecoder(r.Body).Decode(&q)
		for _, m := range q.Metrics {
			if !known[m] {
				http.Error(w, `{"message":"unknown metric `+m+`"}`, 400)
				return
			}
		}
		w.Write([]byte(`{"resultList":{"result":[{"timestamp":1796644500000,"volumeId":"00010","MBRead":2,"MBWritten":6,
"Reads":100,"Writes":300,"ReadResponseTime":1,"WriteResponseTime":3,"IoRate":400}]}}`))
	}))
	defer srv.Close()
	c, err := New(testSource(srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	end := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	pts, err := c.DeviceLatency(context.Background(), "000120000001", "00010", end, time.Hour)
	if err != nil || len(pts) != 1 {
		t.Fatalf("device: %v %+v", err, pts)
	}
	if v := pts[0].Values; v["HostMBs"] != 8 || v["ResponseTime"] != 2.5 || v["IoRate"] != 400 {
		t.Errorf("values %+v", v)
	}
	rows, err := c.DeviceRangeMetrics(context.Background(), "000120000001", "00010", "00011", end.Add(-time.Hour), end)
	if err != nil || len(rows) != 1 || rows[0].Values["HostMBs"] != 8 {
		t.Fatalf("range: %v %+v", err, rows)
	}
}

// The enhanced storage-group list refused over the reduction fields: the SG
// list still comes back, from one retry, and later calls do not ask again.
func TestStorageGroupsReductionRefused(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	var withFields, plain atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("select") != "id" {
			withFields.Add(1)
			http.Error(w, `{"message":"invalid select attribute"}`, 400)
			return
		}
		plain.Add(1)
		w.Write([]byte(`[{"id":"SG_A"},{"id":"SG_B"}]`))
	}))
	defer srv.Close()
	c, err := New(testSource(srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		ids, dr, err := c.StorageGroups(context.Background(), "000120000001")
		if err != nil || len(ids) != 2 || dr != nil {
			t.Fatalf("round %d: %v %v %v", i, ids, dr, err)
		}
	}
	if withFields.Load() != 1 || plain.Load() != 3 {
		t.Errorf("asked with fields %d times, plain %d", withFields.Load(), plain.Load())
	}
}

// One replicated storage group that cannot be read: it is named, carried to
// the next hour while unvisited, and emitted as unread.
func TestReplicationFailedSGNamed(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	inner := fakeReplication(t)
	defer inner.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/storagegroup/SG_ORA") {
			http.Error(w, "boom", 500)
			return
		}
		resp, err := http.Get(inner.URL + r.URL.Path)
		if err != nil {
			t.Error(err)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		b := make([]byte, 1<<16)
		n, _ := resp.Body.Read(b)
		w.Write(b[:n])
	}))
	defer srv.Close()
	if _, err := os.Stat("testdata/replication/sg_SG_ORA.json"); err != nil {
		t.Skip(err)
	}
	c, err := New(testSource(srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := c.Replication(context.Background(), "101", "000120000001", Replication{}, MaxRepSGs)
	if err != nil || rep.Failed == 0 || len(rep.FailedSGs) != 1 || rep.FailedSGs[0] != "SG_ORA" {
		t.Fatalf("%v %+v", err, rep)
	}
	var seen bool
	for _, s := range repSamples("u1", "000120000001", rep, time.Now()) {
		if s.Name == "sanset_powermax_sg_replication_unread" {
			seen = true
		}
	}
	if !seen {
		t.Error("no unread series for the failed group")
	}
}
