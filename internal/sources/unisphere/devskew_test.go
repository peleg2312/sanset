package unisphere

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// A Unisphere whose clock runs ahead stamps intervals in our future. The next
// device call must still ask startDate < endDate (it used to ask from the
// stored future time to now, which Unisphere refuses, so the window froze).
func TestDevicesSourceClockAhead(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	var mu sync.Mutex
	var bodies []map[string]any
	now := time.UnixMilli(1765087560000)
	ahead := now.Add(4 * time.Minute)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q map[string]any
		json.NewDecoder(r.Body).Decode(&q)
		if q["startDate"] == nil {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		bodies = append(bodies, q)
		mu.Unlock()
		row := map[string]any{"timestamp": ahead.UnixMilli(), "volumeId": "00010", "IoRate": 1.0}
		json.NewEncoder(w).Encode(map[string]any{"count": 1, "resultList": map[string]any{"result": []any{row}}})
	}))
	defer srv.Close()
	src := testSource(srv.URL)
	src.Unisphere.Categories = nil
	src.Unisphere.DeviceMetrics = true
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	col.arrays, col.invAt = []string{"000120000001"}, now
	col.good = map[string]ArrayInventory{"000120000001": {Array: "000120000001", Volumes: []Volume{
		{ID: "00010", NAA: "naa.60000970000120000001533030303130", SGs: []string{"SG_A"}},
	}}}
	res, _ := col.Cycle(context.Background(), now)
	res.Commit()
	col.Cycle(context.Background(), now.Add(time.Minute))
	if len(bodies) != 2 {
		t.Fatalf("%d calls, want 2", len(bodies))
	}
	s, e := bodies[1]["startDate"].(float64), bodies[1]["endDate"].(float64)
	if s >= e {
		t.Errorf("second call startDate %v is not before endDate %v", s, e)
	}
}

func TestCommitClampsFutureEnd(t *testing.T) {
	now := time.UnixMilli(1765087560000)
	col := &Collector{lastEnd: map[string]time.Time{}}
	col.commit(map[string]time.Time{"a/StorageGroup": now.Add(3 * time.Hour), "a/FEPort": now.Add(-time.Minute)}, now)
	if got := col.lastEnd["a/StorageGroup"]; got.After(now.Add(time.Hour)) {
		t.Errorf("stored end %v is hours ahead of now: a corrected source clock would lose %v of samples", got, got.Sub(now))
	}
	if !col.lastEnd["a/FEPort"].Equal(now.Add(-time.Minute)) {
		t.Errorf("past end changed: %v", col.lastEnd["a/FEPort"])
	}
}
