package unisphere

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDeviceChunks(t *testing.T) {
	vols := []Volume{{ID: "0000A", SGs: []string{"a"}}, {ID: "00009", SGs: []string{"a"}}, {ID: "00100", SGs: []string{"b"}},
		{ID: "00002"}, {ID: "000FF", SGs: []string{"a"}}}
	ch := deviceChunks(vols, 2)
	if len(ch) != 2 || ch[0][0].ID != "00009" || ch[0][1].ID != "0000A" || ch[1][0].ID != "000FF" || ch[1][1].ID != "00100" {
		t.Fatalf("chunks %+v", ch)
	}
}

func TestParseDeviceRows(t *testing.T) {
	ts := float64(1765087500000)
	rows, err := parseDeviceRows([]map[string]any{{"timestamp": ts, "volumeId": "0000a", "WriteResponseTime": 2.5, "IoRate": 40.0, "Other": 1.0}}, "00001", "000FF")
	if err != nil || len(rows) != 1 || rows[0].Device != "0000A" || rows[0].Values["WriteResponseTime"] != 2.5 || len(rows[0].Values) != 2 {
		t.Fatalf("%+v %v", rows, err)
	}
	// A ranged answer that does not name devices is refused; one device needs no name.
	if _, err := parseDeviceRows([]map[string]any{{"timestamp": ts, "IoRate": 1.0}}, "00001", "000FF"); !errors.Is(err, ErrNoDeviceID) {
		t.Fatalf("want ErrNoDeviceID, got %v", err)
	}
	if rows, err := parseDeviceRows([]map[string]any{{"timestamp": ts, "IoRate": 1.0}}, "00001", "00001"); err != nil || rows[0].Device != "00001" {
		t.Fatalf("%+v %v", rows, err)
	}
}

// TestCollectorDevices: with device_metrics on, the cycle reads every device
// in a storage group by ranged calls, stores samples at the source time with
// array, device and NAA, counts devices that answered nothing, and does not
// emit an interval twice.
func TestCollectorDevices(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	var mu sync.Mutex
	var bodies []map[string]any
	named := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/univmax/restapi/performance/Volume/metrics" {
			http.NotFound(w, r)
			return
		}
		var q map[string]any
		json.NewDecoder(r.Body).Decode(&q)
		mu.Lock()
		bodies = append(bodies, q)
		mu.Unlock()
		var res []map[string]any
		for _, d := range []string{"00010", "00011"} { // 00012 answers nothing
			row := map[string]any{"timestamp": 1765087500000, "WriteResponseTime": 3.0, "ReadResponseTime": 1.0, "IoRate": 100.0, "HostMBs": 4.0}
			if named {
				row["volumeId"] = d
			}
			res = append(res, row)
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
	now := time.UnixMilli(1765087560000)
	col.arrays, col.invAt = []string{"000120000001"}, now
	col.good = map[string]ArrayInventory{"000120000001": {Array: "000120000001", Volumes: []Volume{
		{ID: "00010", NAA: "naa.60000970000120000001533030303130", SGs: []string{"SG_A"}},
		{ID: "00011", NAA: "naa.60000970000120000001533030303131", SGs: []string{"SG_A"}},
		{ID: "00012", NAA: "naa.60000970000120000001533030303132", SGs: []string{"SG_B"}},
		{ID: "00013", NAA: "naa.60000970000120000001533030303133"}, // in no group: not asked
	}}}
	res, _ := col.Cycle(context.Background(), now)
	res.Commit()
	// Devices are the only planned work here: read, so progress is 1 (it was 0 with Objects > 0).
	if res.Pull.Objects == 0 || res.Pull.Progress != 1 {
		t.Errorf("objects %d progress %v, want progress 1", res.Pull.Objects, res.Pull.Progress)
	}
	var dev int
	for _, s := range res.Samples {
		if !strings.HasPrefix(s.Name, "sanset_powermax_device_") {
			continue
		}
		dev++
		if !s.Time.Equal(time.UnixMilli(1765087500000)) {
			t.Errorf("sample time %v is not the source interval", s.Time)
		}
		l := map[string]string{}
		for _, x := range s.Labels {
			l[x.Name] = x.Value
		}
		if l["array"] != "000120000001" || (l["device"] != "00010" && l["device"] != "00011") || !strings.HasPrefix(l["naa"], "naa.6000") {
			t.Errorf("labels %v", l)
		}
	}
	if dev != 8 {
		t.Errorf("%d device samples, want 2 devices x 4 fields", dev)
	}
	if len(bodies) != 1 || bodies[0]["volumeStartRange"] != "00010" || bodies[0]["volumeEndRange"] != "00012" {
		t.Errorf("calls %v", bodies)
	}
	missing := -1.0
	for _, s := range res.State {
		if s.Name == "sanset_powermax_device_missing" {
			missing = s.Value
		}
	}
	if missing != 1 {
		t.Errorf("missing %v, want 1", missing)
	}
	// The same interval again: nothing new.
	res, _ = col.Cycle(context.Background(), now.Add(time.Minute))
	for _, s := range res.Samples {
		if strings.HasPrefix(s.Name, "sanset_powermax_device_") {
			t.Fatalf("repeat interval emitted %s", s.Name)
		}
	}
	// An answer that does not name devices turns the pull off for that array for an hour.
	named = false
	col.lastEnd = map[string]time.Time{}
	bodies = nil
	col.Cycle(context.Background(), now.Add(5*time.Minute))
	col.Cycle(context.Background(), now.Add(10*time.Minute))
	if len(bodies) != 1 {
		t.Errorf("%d calls after an unnamed answer, want 1", len(bodies))
	}
}
