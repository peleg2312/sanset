package unisphere

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/peleg2312/sanset/internal/metrics"
	"time"
)

func TestSnake(t *testing.T) {
	tests := map[string]string{"HostIOs": "host_ios", "FEPort": "fe_port", "StorageGroup": "storage_group",
		"ResponseTime": "response_time", "SRP": "srp", "PercentBusy": "percent_busy",
		"HostMBs": "host_mbs", "HostReads": "host_reads", "HostWrites": "host_writes"}
	for in, want := range tests {
		if got := snake(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

func TestCollectorCycle(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	var mu sync.Mutex
	var filters []string
	inner := fakeUnisphere(t, "version.json")
	defer inner.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/performance-categories/StorageGroup") {
			f := r.URL.Query().Get("filter")
			mu.Lock()
			filters = append(filters, f)
			mu.Unlock()
			switch {
			case strings.Contains(f, "id in (SG_DB01)"):
				w.Write([]byte(`{"id":"StorageGroup","metric_instances":[{"id":"SG_DB01","metrics":[{"Timestamp":1765087500000,"HostIOs":5}]}]}`))
			default: // SG_DB01 is missing from the bulk answer
				w.Write([]byte(`{"id":"StorageGroup","metric_instances":[{"id":"SG_APP01","metrics":[{"Timestamp":1765087500000,"HostIOs":1520.5,"ResponseTime":0.42,"Note":"x"}]}]}`))
			}
			return
		}
		req, _ := http.NewRequest(r.Method, inner.URL+r.URL.RequestURI(), nil)
		req.Header = r.Header.Clone()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		b := new(strings.Builder)
		buf := make([]byte, 4096)
		for {
			n, err := resp.Body.Read(buf)
			b.Write(buf[:n])
			if err != nil {
				break
			}
		}
		w.Write([]byte(b.String()))
	}))
	defer srv.Close()

	src := testSource(srv.URL)
	src.Unisphere.Categories = []string{"StorageGroup"}
	src.Unisphere.Arrays = []string{"000120000001"}
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	now := time.UnixMilli(1765087560000)
	res, err := col.Cycle(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	// Write pending (Array category, two intervals in the fixture): only the two fields used.
	var sg []metrics.Sample
	wp := 0.0
	for _, s := range res.Samples {
		switch {
		case strings.HasPrefix(s.Name, "sanset_powermax_array_"):
			if s.Name == "sanset_powermax_array_percent_cache_wp" && s.Time.Equal(time.UnixMilli(1765087500000)) {
				wp = s.Value
			}
		default:
			sg = append(sg, s)
		}
	}
	if wp != 81 || len(res.Samples)-len(sg) != 4 {
		t.Errorf("write pending %v, %d array samples", wp, len(res.Samples)-len(sg))
	}
	res.Samples = sg
	// SG_APP01: 2 numeric fields; SG_DB01 via re-fetch: 1. "Note" is skipped.
	if len(res.Samples) != 3 {
		t.Errorf("%d samples: %+v", len(res.Samples), res.Samples)
	}
	if len(filters) != 2 || !strings.Contains(filters[1], "id in (SG_DB01)") {
		t.Errorf("filters %q, want bulk then re-fetch of SG_DB01", filters)
	}
	for _, s := range res.Samples {
		if !s.Time.Equal(time.UnixMilli(1765087500000)) {
			t.Errorf("sample time %v is not the source interval", s.Time)
		}
	}

	var srp map[string]float64 = map[string]float64{}
	for _, s := range res.State {
		if strings.HasPrefix(s.Name, "sanset_powermax_srp_") {
			srp[s.Name] = s.Value
		}
	}
	if srp["sanset_powermax_srp_capacity_bytes"] != 300*(1<<40) || srp["sanset_powermax_srp_used_bytes"] != 252*(1<<40) || srp["sanset_powermax_srp_subscribed_bytes"] != 630*(1<<40) {
		t.Errorf("srp capacity %v", srp)
	}

	// Same interval again: nothing new is emitted.
	filters = nil
	res, _ = col.Cycle(context.Background(), now.Add(time.Minute))
	if len(res.Samples) != 0 {
		t.Errorf("repeat interval emitted %d samples", len(res.Samples))
	}

	// After a 3-hour outage the bulk call asks for a 4-hour window.
	filters = nil
	col.Cycle(context.Background(), now.Add(3*time.Hour))
	if len(filters) == 0 || filters[0] != "time_range eq 4" {
		t.Errorf("refill filter %q, want time_range eq 4", filters)
	}
}

func TestInventorySaved(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	for _, reject := range []bool{false, true} {
		rejectSelect.Store(reject)
		srv := fakeUnisphere(t, "version.json")
		c, err := New(testSource(srv.URL), nil)
		if err != nil {
			t.Fatal(err)
		}
		col := NewCollector(c)
		col.Dir = t.TempDir()
		if _, err := col.Cycle(context.Background(), time.UnixMilli(1765087560000)); err != nil {
			t.Fatalf("reject=%v: %v", reject, err)
		}
		srv.Close()
		invs, err := LoadDir(col.Dir)
		if err != nil || len(invs) != 1 || len(invs[0].Arrays) != 2 {
			t.Fatalf("reject=%v: %v %+v", reject, err, invs)
		}
		v := invs[0].Arrays[0].Volumes
		if len(v) != 3 || v[0].NAA != "naa.60000970000120000001533030303031" || v[0].SizeBytes != 512<<30 || len(v[0].SGs) != 1 || v[0].SGs[0] != "SG_APP01" {
			t.Errorf("reject=%v: volume %+v", reject, v[0])
		}
		if v[1].NAA != "naa.60000970000120000009533030303032" || len(v[1].SGs) != 2 {
			t.Errorf("effective wwn / sgs: %+v", v[1])
		}
		if v[2].SGs != nil {
			t.Errorf("no sg: %+v", v[2])
		}
		if ps := invs[0].Arrays[0].Ports; len(ps) != 2 || ps[0].ID != "FA-1D:4" {
			t.Errorf("ports: %+v", ps)
		}
	}
	rejectSelect.Store(false)
}
