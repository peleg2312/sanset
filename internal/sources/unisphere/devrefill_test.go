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

// A device window older than MaxDeviceWindow used to be cut to its newest
// hour (the older hours never refilled). It is now read oldest hour first,
// one call per chunk per cycle, also across an hour with no rows.
func TestDevicesLongGapRefilledInSteps(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	var mu sync.Mutex
	var wins [][2]int64
	now := time.UnixMilli(1765087560000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q map[string]any
		json.NewDecoder(r.Body).Decode(&q)
		if q["startDate"] == nil {
			http.NotFound(w, r)
			return
		}
		s, e := int64(q["startDate"].(float64)), int64(q["endDate"].(float64))
		mu.Lock()
		wins = append(wins, [2]int64{s, e})
		mu.Unlock()
		var res []map[string]any
		if len(wins) != 2 { // the second hour has no rows
			res = append(res, map[string]any{"timestamp": e - 60000, "volumeId": "00010", "IoRate": 1.0})
		}
		json.NewEncoder(w).Encode(map[string]any{"count": len(res), "resultList": map[string]any{"result": res}})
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
	gapStart := now.Add(-150 * time.Minute)
	col.lastEnd["000120000001/Volume/00010"] = gapStart
	for i := 0; i < 4; i++ {
		res, _ := col.Cycle(context.Background(), now.Add(time.Duration(i)*time.Second))
		res.Commit()
	}
	if len(wins) != 4 {
		t.Fatalf("%d calls, want 4: %v", len(wins), wins)
	}
	if got := wins[0][0]; got != gapStart.UnixMilli() {
		t.Errorf("first call starts %d, want the gap start %d", got, gapStart.UnixMilli())
	}
	for i, w := range wins[:2] {
		if w[1]-w[0] != MaxDeviceWindow.Milliseconds() {
			t.Errorf("step %d spans %dms, want %v", i, w[1]-w[0], MaxDeviceWindow)
		}
	}
	if wins[1][0] != wins[0][1] {
		t.Errorf("second step starts %d, not where the first ended %d", wins[1][0], wins[0][1])
	}
	if wins[3][1] < now.UnixMilli() {
		t.Errorf("last call ends %d before now", wins[3][1])
	}
}
