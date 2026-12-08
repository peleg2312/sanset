package aria

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"
)

func TestCollectorCycle(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	var mu sync.Mutex
	var begins, ends []int64
	inner := fakeAria(t)
	defer inner.Close()
	// Wrap the fake to record each stats query window.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == pathQuery {
			var q statsQuery
			b := new(json.RawMessage)
			json.NewDecoder(r.Body).Decode(b)
			json.Unmarshal(*b, &q)
			mu.Lock()
			begins = append(begins, q.Begin)
			ends = append(ends, q.End)
			mu.Unlock()
			r.Body = http.NoBody
			r.Header.Set("Content-Length", "0")
			if q.RollUpType != "AVG" {
				http.Error(w, "bad", 400)
				return
			}
			// Answer only for the requested resources, like Aria does.
			raw, _ := os.ReadFile("testdata/stats.json")
			var all struct {
				Values []map[string]any `json:"values"`
			}
			json.Unmarshal(raw, &all)
			want := map[string]bool{}
			for _, id := range q.ResourceID {
				want[id] = true
			}
			var out []map[string]any
			for _, v := range all.Values {
				if want[v["resourceId"].(string)] {
					out = append(out, v)
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"values": out})
			return
		}
		proxy(inner.URL, w, r)
	}))
	defer srv.Close()

	c, err := New(testSource(srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	col.VCNames = func() []string { return []string{"vc01", "vc02"} }
	now := time.UnixMilli(1765087560000)
	res, err := cycleCommit(col, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Samples) != 4 {
		t.Errorf("%d samples, want 4", len(res.Samples))
	}
	// vm-3 has no data: re-fetched once (1 extra batch), still missing.
	if len(begins) != 3 {
		t.Errorf("%d stats queries, want 2 batches + 1 re-fetch", len(begins))
	}
	if res.Pull.Objects != 2 || !res.Pull.OK || res.Pull.Progress != 1 {
		t.Errorf("pull %+v", res.Pull)
	}
	// vm-1 and vm-2 are both app01, in two vCenters: their series differ by vc.
	vcOf := map[string]string{}
	for _, s := range res.Samples {
		l := map[string]string{}
		for _, x := range s.Labels {
			l[x.Name] = x.Value
		}
		if l["vm"] != "app01" {
			t.Errorf("labels %+v", s.Labels)
		}
		vcOf[l["aria_id"]] = l["vc"]
	}
	if vcOf["vm-1"] != "vc01" || vcOf["vm-2"] != "vc02" {
		t.Errorf("vc per resource %v, want vm-1 vc01 (VCURL host), vm-2 vc02 (bare VCURL)", vcOf)
	}
	perVC := map[string]float64{}
	for _, s := range res.State {
		if s.Name == "sanset_aria_vcenter_vms" {
			for _, x := range s.Labels {
				if x.Name == "vc" {
					perVC[x.Value] = s.Value
				}
			}
		}
	}
	if len(perVC) != 2 || perVC["vc01"] != 1 || perVC["vc02"] != 1 {
		t.Errorf("vCenters this Aria reports: %v, want vc01 and vc02 one VM each", perVC)
	}
	if got := col.VC(col.byID["vm-3"]); got != "" {
		t.Errorf("vm-3 (no adapter) vc %q, want empty", got)
	}
	if res.Pull.Lag != time.Minute {
		t.Errorf("lag %v, want 1m", res.Pull.Lag)
	}

	// Second cycle, 20 minutes later (missed cycles): window starts one interval
	// before the newest stored sample, so the gap is refilled.
	begins = nil
	if _, err := cycleCommit(col, now.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	want := time.UnixMilli(1765087500000).Add(-5 * time.Minute).UnixMilli()
	if len(begins) == 0 || begins[0] != want {
		t.Errorf("refill begin %v, want %v", begins, want)
	}

	// The gap checker asks for a refill from 3 hours ago. The current window
	// is pulled first (last two intervals), then one refill step from there.
	from := now.Add(-3 * time.Hour)
	col.RefillFrom(from)
	begins, ends = nil, nil
	now3 := now.Add(25 * time.Minute)
	if _, err := cycleCommit(col, now3); err != nil {
		t.Fatal(err)
	}
	// 2 current batches + 1 re-fetch, then 2 refill batches.
	if len(begins) != 5 {
		t.Fatalf("%d queries, want 5: %v", len(begins), begins)
	}
	for i := range 3 {
		if begins[i] != now3.Add(-10*time.Minute).UnixMilli() || ends[i] != now3.UnixMilli() {
			t.Errorf("query %d: %d..%d, want current window first", i, begins[i], ends[i])
		}
	}
	for i := 3; i < 5; i++ {
		if begins[i] != from.UnixMilli() || ends[i] != from.Add(30*time.Minute).UnixMilli() {
			t.Errorf("query %d: %d..%d, want refill step from %d", i, begins[i], ends[i], from.UnixMilli())
		}
	}
}

// After a long Aria outage, every cycle still pulls current data (lag stays
// one interval), and the gap is refilled one step per cycle behind it.
func TestCollectorCurrentFirstAfterGap(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	inner := fakeAria(t)
	defer inner.Close()
	var mu sync.Mutex
	down := false
	type win struct{ b, e int64 }
	var wins []win
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pathQuery {
			proxy(inner.URL, w, r)
			return
		}
		var q statsQuery
		json.NewDecoder(r.Body).Decode(&q)
		mu.Lock()
		defer mu.Unlock()
		if down {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		wins = append(wins, win{q.Begin, q.End})
		// One sample per resource at the newest 5-minute boundary in the window.
		ts := time.UnixMilli(q.End).Truncate(5 * time.Minute).UnixMilli()
		var out []map[string]any
		for _, id := range q.ResourceID {
			out = append(out, map[string]any{"resourceId": id, "stat-list": map[string]any{"stat": []any{
				map[string]any{"timestamps": []int64{ts}, "statKey": map[string]string{"key": "virtualDisk|totalReadLatency_average"}, "data": []float64{1}},
			}}})
		}
		json.NewEncoder(w).Encode(map[string]any{"values": out})
	}))
	defer srv.Close()
	src := testSource(srv.URL)
	src.Budget.Retries = new(int) // no retries
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	t0 := time.Date(2026, 12, 1, 0, 0, 30, 0, time.UTC)
	if _, err := cycleCommit(col, t0); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	down = true
	mu.Unlock()
	if _, err := cycleCommit(col, t0.Add(5*time.Minute)); err == nil {
		t.Fatal("want error while Aria is down")
	}
	mu.Lock()
	down = false
	mu.Unlock()

	prevPending := 1e18
	for i := range 6 {
		now := t0.Add(24*time.Hour + time.Duration(i)*5*time.Minute)
		mu.Lock()
		wins = nil
		mu.Unlock()
		res, err := cycleCommit(col, now)
		if err != nil {
			t.Fatal(err)
		}
		if res.Pull.Lag > 5*time.Minute {
			t.Errorf("cycle %d: lag %v, want current data despite the gap", i, res.Pull.Lag)
		}
		if wins[0].e != now.UnixMilli() {
			t.Errorf("cycle %d: first query ends %v, want now", i, time.UnixMilli(wins[0].e))
		}
		last := wins[len(wins)-1]
		if time.Duration(last.e-last.b)*time.Millisecond != 30*time.Minute {
			t.Errorf("cycle %d: refill window %v, want 30m", i, time.Duration(last.e-last.b)*time.Millisecond)
		}
		var pending float64 = -1
		for _, s := range res.State {
			if s.Name == "sanset_pull_refill_pending_seconds" {
				pending = s.Value
			}
		}
		if pending <= 0 || pending >= prevPending {
			t.Errorf("cycle %d: pending %v, want shrinking from %v", i, pending, prevPending)
		}
		prevPending = pending
	}
}

func TestRefillFits(t *testing.T) {
	col := &Collector{RefillStep: 30 * time.Minute}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	tests := []struct {
		took, win time.Duration
		want      bool
	}{
		{10 * time.Second, 10 * time.Minute, true},  // est 30s < 60s left
		{30 * time.Second, 10 * time.Minute, false}, // est 90s > 60s left
		{50 * time.Second, 40 * time.Minute, true},  // window longer than a step: est = took
	}
	for _, tt := range tests {
		if got := col.refillFits(ctx, tt.took, tt.win); got != tt.want {
			t.Errorf("took %v win %v: %v, want %v", tt.took, tt.win, got, tt.want)
		}
	}
	if !col.refillFits(context.Background(), time.Hour, time.Minute) {
		t.Error("no deadline: want true")
	}
}

func TestMetricName(t *testing.T) {
	tests := map[string]string{
		"virtualDisk|totalReadLatency_average": "sanset_vm_read_latency_ms",
		"disk|commandsAveraged_average":        "sanset_aria_disk_commandsaveraged_average",
	}
	for in, want := range tests {
		if got := MetricName(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

func proxy(base string, w http.ResponseWriter, r *http.Request) {
	req, _ := http.NewRequest(r.Method, base+r.URL.RequestURI(), r.Body)
	req.Header = r.Header.Clone()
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
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		w.Write(buf[:n])
		if err != nil {
			return
		}
	}
}

// cycleCommit runs a cycle and commits it, as the collector does after a good write.
func cycleCommit(col *Collector, now time.Time) (Result, error) {
	r, err := col.Cycle(context.Background(), now)
	r.Commit()
	return r, err
}

// A cycle whose write failed (no Commit) asks for the same window again;
// a source clock ahead of ours never moves the window past now.
func TestCollectorWindowCommitAndSkew(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	inner := fakeAria(t)
	defer inner.Close()
	var mu sync.Mutex
	var begins []int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pathQuery {
			proxy(inner.URL, w, r)
			return
		}
		var q statsQuery
		json.NewDecoder(r.Body).Decode(&q)
		mu.Lock()
		begins = append(begins, q.Begin)
		mu.Unlock()
		ts := time.UnixMilli(q.End).Truncate(5 * time.Minute).UnixMilli()
		var out []map[string]any
		for _, id := range q.ResourceID {
			out = append(out, map[string]any{"resourceId": id, "stat-list": map[string]any{"stat": []any{
				map[string]any{"timestamps": []int64{ts}, "statKey": map[string]string{"key": "virtualDisk|totalReadLatency_average"}, "data": []float64{1}},
			}}})
		}
		json.NewEncoder(w).Encode(map[string]any{"values": out})
	}))
	defer srv.Close()
	c, err := New(testSource(srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 1, 0, 0, 30, 0, time.UTC)
	col := NewCollector(c)
	tests := []struct {
		name      string
		now       time.Time
		setLast   time.Time // forced lastEnd before the cycle (zero: keep)
		commit    bool
		wantBegin time.Time
	}{
		{"first cycle", t0, time.Time{}, true, t0.Add(-10 * time.Minute)},
		{"written: from newest minus one interval", t0.Add(5 * time.Minute), time.Time{}, false, t0.Truncate(5 * time.Minute).Add(-5 * time.Minute)},
		{"not written: same start again", t0.Add(10 * time.Minute), time.Time{}, true, t0.Truncate(5 * time.Minute).Add(-5 * time.Minute)},
		{"source clock 1h ahead: clamped to now", t0.Add(15 * time.Minute), t0.Add(75 * time.Minute), true, t0.Add(10 * time.Minute)},
	}
	for _, tc := range tests {
		if !tc.setLast.IsZero() {
			col.lastEnd = tc.setLast
		}
		mu.Lock()
		begins = nil
		mu.Unlock()
		r, err := col.Cycle(context.Background(), tc.now)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if tc.commit {
			r.Commit()
		}
		mu.Lock()
		got := time.UnixMilli(begins[0]).UTC()
		mu.Unlock()
		if !got.Equal(tc.wantBegin) {
			t.Errorf("%s: begin %v, want %v", tc.name, got, tc.wantBegin)
		}
	}
}

// An Aria that says it is busy (503 after retries) gets no further stats
// queries in that cycle: the other batches would meet the same answer.
func TestFetchStopsWhenBusy(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	inner := fakeAria(t)
	defer inner.Close()
	var mu sync.Mutex
	queries := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pathQuery {
			proxy(inner.URL, w, r)
			return
		}
		mu.Lock()
		queries++
		mu.Unlock()
		w.Header().Set("Retry-After", "0")
		http.Error(w, "busy", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	src := testSource(srv.URL)
	src.Budget.Retries = new(int)
	src.Budget.MaxSessions = 1
	src.Aria.BatchSize = 1 // three resources: three batches
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	res, err := col.Cycle(context.Background(), time.Date(2026, 12, 1, 0, 0, 30, 0, time.UTC))
	if err == nil {
		t.Fatal("want an error while Aria is busy")
	}
	if len(col.res) != 3 {
		t.Fatalf("test needs 3 resources, has %d", len(col.res))
	}
	if queries != 1 {
		t.Errorf("%d stats queries while busy, want 1", queries)
	}
	if res.Pull.Progress != 0 {
		t.Errorf("progress %v, want 0", res.Pull.Progress)
	}
}
