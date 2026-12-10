package unisphere

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/peleg2312/sanset/internal/metrics"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sched"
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
	res.Commit()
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
	res.Commit()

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

// A cycle that was not written (no Commit) emits the same interval again.
func TestCollectorNoCommitRepeats(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	srv := fakeUnisphere(t, "version.json")
	defer srv.Close()
	c, err := New(testSource(srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	now := time.UnixMilli(1765087560000)
	r1, err := col.Cycle(context.Background(), now)
	if err != nil || len(r1.Samples) == 0 {
		t.Fatalf("first cycle: %v, %d samples", err, len(r1.Samples))
	}
	r2, _ := col.Cycle(context.Background(), now.Add(time.Minute))
	if len(r2.Samples) != len(r1.Samples) {
		t.Fatalf("after a failed write: %d samples, want %d again", len(r2.Samples), len(r1.Samples))
	}
	r2.Commit()
	r3, _ := col.Cycle(context.Background(), now.Add(2*time.Minute))
	if len(r3.Samples) != 0 {
		t.Fatalf("after commit: %d samples, want 0", len(r3.Samples))
	}
}

// window() measures the gap on the source's clock (smallest delay of the day).
func TestWindowSourceClock(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		delay time.Duration // source newest is this far behind our clock
		last  time.Duration // lastEnd = now - last
		want  string
	}{
		{"in step, no gap", 0, 5 * time.Minute, ""},
		{"no delay known, 12m old", -1, 12 * time.Minute, "time_range eq 1"},
		{"source 10m behind, one interval since", 10 * time.Minute, 15 * time.Minute, ""},
		{"source 10m behind, real 3h gap", 10 * time.Minute, 3*time.Hour + 10*time.Minute, "time_range eq 4"},
		// One interval skipped (breaker, or a late interval the last cycle
		// did not get yet): no filter would return only the newest and lose the other.
		{"in step, one interval skipped", 0, 10 * time.Minute, "time_range eq 1"},
		{"source 10m behind, one interval skipped", 10 * time.Minute, 20 * time.Minute, "time_range eq 1"},
		{"in step, cycle a little late", 0, 5*time.Minute + 40*time.Second, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			col := &Collector{c: &Client{src: config.Source{Interval: config.Duration{Duration: 5 * time.Minute}}}, lastEnd: map[string]time.Time{"a/SG": now.Add(-tc.last)}, maxHours: 24}
			if tc.delay >= 0 {
				col.noteSkew(now.Add(-time.Hour), now.Add(-time.Hour-tc.delay))
				col.noteSkew(now.Add(-30*time.Minute), now.Add(-30*time.Minute-tc.delay-time.Minute))
			}
			got := strings.Join(col.window("a/SG", now), ",")
			if got != tc.want {
				t.Errorf("window %q, want %q", got, tc.want)
			}
		})
	}
}

// A Unisphere that says it is busy (503 after retries) gets no more calls
// for the rest of the cycle: before, every array and category was still
// asked (and retried), ~90 refused calls per cycle on the full-scale stack.
// The windows stay, so the next good cycle asks for the same data.
func TestCycleStopsWhenBusy(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	inner := fakeUnisphere(t, "version.json")
	defer inner.Close()
	var mu sync.Mutex
	busy, perfCalls := false, 0
	var busyArrays []string        // only these arrays answer 503, when set
	var firstPerf string           // array of the first performance call since reset
	perfArrays := map[string]int{} // performance calls per array since reset
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/univmax/restapi/101/sloprovisioning/symmetrix" { // three arrays: a stop mid-list
			w.Write([]byte(`{"symmetrixId":["000120000001","000120000002","000120000003"]}`))
			return
		}
		if strings.Contains(r.URL.Path, "/performance-categories/") {
			mu.Lock()
			if firstPerf == "" {
				firstPerf = r.URL.Path
			}
			if a, _, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/univmax/rest/v1/systems/"), "/"); ok {
				perfArrays[a]++
			}
			b := busy
			for _, a := range busyArrays {
				b = b || strings.Contains(r.URL.Path, "/"+a+"/")
			}
			if b {
				perfCalls++
			}
			mu.Unlock()
			if b {
				w.Header().Set("Retry-After", "0")
				http.Error(w, "busy", http.StatusServiceUnavailable)
				return
			}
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
		buf := make([]byte, 32<<10)
		for {
			n, err := resp.Body.Read(buf)
			w.Write(buf[:n])
			if err != nil {
				break
			}
		}
	}))
	defer srv.Close()
	src := testSource(srv.URL)
	src.Budget.Retries = new(int) // no retries: one refused call is one call
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	now := time.UnixMilli(1765087560000)
	r1, err := col.Cycle(context.Background(), now)
	if err != nil || len(r1.Samples) == 0 {
		t.Fatalf("first cycle: %v, %d samples", err, len(r1.Samples))
	}
	if len(col.arrays)*len(src.Unisphere.Categories) < 2 {
		t.Fatalf("test needs at least two performance calls per cycle, has %d arrays", len(col.arrays))
	}

	mu.Lock()
	busy = true
	mu.Unlock()
	r2, err := col.Cycle(context.Background(), now.Add(5*time.Minute))
	if err == nil {
		t.Fatal("busy cycle: want an error")
	}
	r2.Commit()
	mu.Lock()
	got := perfCalls
	busy = false
	mu.Unlock()
	if got != 2 { // the second array confirms the server is busy (one 503 may be one array's)
		t.Errorf("busy cycle made %d performance calls, want 2", got)
	}
	r3, err := col.Cycle(context.Background(), now.Add(10*time.Minute))
	if err != nil || len(r3.Samples) != len(r1.Samples) {
		t.Errorf("after busy: %v, %d samples, want the %d not stored yet", err, len(r3.Samples), len(r1.Samples))
	}
	r3.Commit()

	// Busy from the second array on: the next cycle starts there, so the
	// end of the list is not starved by a Unisphere that is busy at the same point.
	second := col.arrays[1]
	mu.Lock()
	busyArrays = col.arrays[1:]
	mu.Unlock()
	r4, _ := col.Cycle(context.Background(), now.Add(15*time.Minute))
	r4.Commit()
	mu.Lock()
	busyArrays, firstPerf = nil, ""
	mu.Unlock()
	if _, err := col.Cycle(context.Background(), now.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(firstPerf, "/"+second+"/") {
		t.Errorf("cycle after a stop began with %s, want array %s first", firstPerf, second)
	}

	// sansim unisphere-array-503: ONE array answers 503 every time (offline,
	// degraded). The other arrays are read every cycle; the cycle is partial
	// (the breaker stays shut) and the bad array costs one call per cycle.
	first := col.arrays[0]
	for i := range 3 {
		mu.Lock()
		busyArrays, perfCalls = []string{first}, 0
		clear(perfArrays)
		mu.Unlock()
		r, err := col.Cycle(context.Background(), now.Add(time.Duration(25+5*i)*time.Minute))
		r.Commit()
		mu.Lock()
		got := perfCalls
		ok2, ok3 := perfArrays[col.arrays[1]] >= len(src.Unisphere.Categories), perfArrays[col.arrays[2]] >= len(src.Unisphere.Categories)
		mu.Unlock()
		if !ok2 || !ok3 {
			t.Errorf("one array 503, cycle %d: other arrays not read (%v)", i, perfArrays)
		}
		if err == nil || !sched.IsPartial(err) {
			t.Errorf("one array 503, cycle %d: err %v, want a partial error", i, err)
		}
		if got != 1 {
			t.Errorf("one array 503, cycle %d: %d calls to it, want 1", i, got)
		}
	}
}

// metric_type=All answers every diagnostic metric of a category; only the
// fields SANset uses become series (a category not in CategoryKeep keeps all).
func TestToSamplesKeepsUsedFields(t *testing.T) {
	raw := `{"id":"StorageGroup","metric_instances":[{"id":"SG1","metrics":[{"timestamp":1765087500000,
	  "HostIOs":10,"WriteResponseTime":0.5,"AllocatedCapacity":100,"BEReqs":7,"PercentHit":90,"AvgIOSize":8,"BlockSize":128,"name":"x"}]}]}`
	var m CategoryMetrics
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	samples, _ := toSamples("u1", "000120000001", "StorageGroup", m, time.Time{})
	for _, s := range samples {
		got[s.Name] = true
	}
	want := []string{"sanset_powermax_storage_group_host_ios", "sanset_powermax_storage_group_write_response_time", "sanset_powermax_storage_group_allocated_capacity"}
	if len(got) != len(want) {
		t.Errorf("stored %v, want only %v", got, want)
	}
	for _, w := range want {
		if !got[w] {
			t.Errorf("missing %s", w)
		}
	}
	// A category added in config keeps every numeric field.
	m.ID = "Board"
	if s, _ := toSamples("u1", "000120000001", "Board", m, time.Time{}); len(s) != 7 {
		t.Errorf("Board kept %d fields, want 7", len(s))
	}
}

func TestSeedLastEnd(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	col := &Collector{c: &Client{src: config.Source{Unisphere: config.UnisphereOptions{Categories: []string{"StorageGroup", "FEPort"}}, Interval: config.Duration{Duration: 5 * time.Minute}}},
		lastEnd: map[string]time.Time{"A1/FEPort": now.Add(-time.Minute)}, maxHours: 24}
	col.SeedLastEnd(map[string]time.Time{"A1": now.Add(-30 * time.Minute), "A2": now.Add(-10 * time.Minute), "A3": {}})
	if got := col.lastEnd["A1/StorageGroup"]; !got.Equal(now.Add(-30 * time.Minute)) {
		t.Errorf("A1/StorageGroup %v", got)
	}
	if got := col.lastEnd["A1/FEPort"]; !got.Equal(now.Add(-time.Minute)) {
		t.Errorf("a known window was overwritten: %v", got)
	}
	if got := col.lastEnd["A2/FEPort"]; !got.Equal(now.Add(-10 * time.Minute)) {
		t.Errorf("A2/FEPort %v", got)
	}
	if _, ok := col.lastEnd["A3/FEPort"]; ok {
		t.Error("a zero time was seeded")
	}
	// 30 minutes behind: the next read asks for a time range, not just the newest interval.
	if w := col.window("A1/StorageGroup", now); w == nil {
		t.Error("window after a seeded hole is the plain newest interval")
	}
}
