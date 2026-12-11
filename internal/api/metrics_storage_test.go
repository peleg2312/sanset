package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

func TestParseVMRetentionAndSize(t *testing.T) {
	for _, c := range []struct {
		in   string
		days float64
		bad  bool
	}{{"1y", 365, false}, {"180d", 180, false}, {"1M", 31, false}, {"3", 93, false}, {"2w", 14, false}, {"48h", 2, false}, {"", 0, true}, {"x", 0, true}} {
		d, err := parseVMRetention(c.in)
		if (err != nil) != c.bad || math.Abs(d-c.days) > 1e-9 {
			t.Errorf("retention %q = %v, %v; want %v", c.in, d, err, c.days)
		}
	}
	for _, c := range []struct {
		in string
		b  float64
	}{{"120GB", 120e9}, {"60GiB", 60 << 30}, {"100000000", 1e8}, {"10MB", 1e7}, {"300Gi", 300 << 30}} {
		if b, err := parseVMSize(c.in); err != nil || b != c.b {
			t.Errorf("size %q = %v, %v; want %v", c.in, b, err, c.b)
		}
	}
}

func TestStoreCopy(t *testing.T) {
	base := func() storeIn {
		return storeIn{Name: "vm-0", Used: storeF(148e9), Free: storeF(300e9), DataBytes: storeF(120e9), IndexBytes: storeF(20e9),
			Rows: storeF(200e9), IngestPerS: storeF(20000), DedupPerS: storeF(10000), TrendPerDay: storeF(0.6e9), TrendDays: 7,
			Retention: "1y", Floor: 120e9}
	}
	for _, c := range []struct {
		name   string
		mod    func(*storeIn)
		state  string
		growth string
		days   float64 // 0: do not check
	}{
		{"fits at retention", func(*storeIn) {}, "ok", "7-day trend", 300},
		{"short history uses the ingest rate", func(i *storeIn) { i.TrendDays = 0.3 }, "ok", "ingest rate", 0},
		{"no trend at all", func(i *storeIn) { i.TrendPerDay = nil }, "ok", "ingest rate", 0},
		{"filling in 20 days, does not fit", func(i *storeIn) { i.Free = storeF(132e9); i.Retention = "5y" }, "warning", "7-day trend", 20},
		{"filling in 5 days, does not fit", func(i *storeIn) { i.Free = storeF(123e9); i.Retention = "5y" }, "critical", "7-day trend", 5},
		{"free under 2x floor although it fits", func(i *storeIn) { i.Free = storeF(200e9); i.Used = storeF(20e9); i.Retention = "30d" }, "warning", "", 0},
		{"at the floor", func(i *storeIn) { i.Free = storeF(119e9) }, "critical", "", 0},
		{"steady state too big", func(i *storeIn) { i.Retention = "5y" }, "warning", "", 0},
		{"days left short but retention keeps it from filling", func(i *storeIn) { i.Free = storeF(250e9); i.Retention = "30d"; i.TrendPerDay = storeF(5e9) }, "ok", "", 26},
		{"unknown", func(i *storeIn) { i.Free = nil }, "unknown", "", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := base()
			c.mod(&in)
			got := storeCopy(in)
			if got.State != c.state {
				t.Errorf("state %s (%s), want %s; %+v", got.State, got.Why, c.state, got)
			}
			if c.growth != "" && got.GrowthFrom != c.growth {
				t.Errorf("growth from %q, want %q", got.GrowthFrom, c.growth)
			}
			if c.days > 0 && (got.DaysLeft == nil || math.Abs(*got.DaysLeft-c.days) > 0.5) {
				t.Errorf("days left %v, want %v", got.DaysLeft, c.days)
			}
			if got.State != "ok" && got.State != "unknown" && got.Why == "" {
				t.Error("no why")
			}
		})
	}
	// The numbers: 10k stored samples/s at 0.6 B/sample = 0.518 GB/day; 1y = 189 GB + 20 GB index.
	got := storeCopy(base())
	if math.Abs(*got.BytesPerSample-0.6) > 1e-9 || math.Abs(*got.StoredPerS-10000) > 1e-9 {
		t.Errorf("bps %v stored %v", *got.BytesPerSample, *got.StoredPerS)
	}
	if want := (10000*86400*0.6*365 + 20e9) / 1e9; math.Abs(*got.SteadyGB-want) > 0.01 {
		t.Errorf("steady %v want %v", *got.SteadyGB, want)
	}
	if math.Abs(*got.RoomGB-328) > 0.01 || !*got.Fits {
		t.Errorf("room %v fits %v", *got.RoomGB, *got.Fits)
	}
}

func TestStoreSettings(t *testing.T) {
	db := config.MetricsDB{Retention: "1y", MinFreeDisk: "120GB"}
	r, rf, f, ff := storeSettings(map[string]string{"retentionPeriod": "180d", "storage.minFreeDiskSpaceBytes": "60GB"}, db)
	if r != "180d" || f != 60e9 || rf != "running flag" || ff != "running flag" {
		t.Errorf("flags: %s %s %v %s", r, rf, f, ff)
	}
	r, _, f, ff = storeSettings(nil, db)
	if r != "1y" || f != 120e9 || ff != "config.yaml" {
		t.Errorf("config: %s %v %s", r, f, ff)
	}
	r, _, f, _ = storeSettings(nil, config.MetricsDB{})
	if r != "1" || f != 10e6 {
		t.Errorf("defaults: %s %v", r, f)
	}
}

// storeVM answers the storage queries for two copies, the second one nearly full.
func storeVM(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		q := r.Form.Get("query")
		now := float64(time.Now().Unix())
		type ser struct {
			labels map[string]string
			v      float64
		}
		var out []ser
		add := func(v0, v1 float64, extra ...string) {
			for i, v := range []float64{v0, v1} {
				l := map[string]string{"pod": fmt.Sprintf("sanset-vm-%d", i)}
				for j := 0; j+1 < len(extra); j += 2 {
					l[extra[j]] = extra[j+1]
				}
				out = append(out, ser{l, v})
			}
		}
		switch {
		case strings.HasPrefix(q, "sum by (pod, instance) (last_over_time(vm_data_size_bytes[10m]))"):
			add(148e9, 180e9)
		case strings.Contains(q, "vm_free_disk_space_limit_bytes"):
			add(0, 120e9) // copy 0: an older release without it (the flag says)
		case strings.Contains(q, "vm_free_disk_space_bytes"):
			add(300e9, 125e9)
		case strings.Contains(q, `vm_data_size_bytes{type=~"storage/.*"}[10m]`):
			add(120e9, 150e9)
		case strings.Contains(q, "indexdb"):
			add(20e9, 20e9)
		case strings.Contains(q, "vm_rows{"):
			add(200e9, 200e9)
		case strings.Contains(q, "vm_rows_added_to_storage_total"):
			add(20000, 20000)
		case strings.Contains(q, "vm_deduplicated_samples_total"):
			add(10000, 10000)
		case strings.Contains(q, "deriv("):
			add(0.6e9, 1e9)
		case strings.Contains(q, "tfirst_over_time"):
			add(now-7*86400, now-7*86400)
		case strings.Contains(q, "flag{"):
			add(1, 1, "name", "retentionPeriod", "value", "1y")
			add(1, 1, "name", "storage.minFreeDiskSpaceBytes", "value", "120GB")
		}
		res := []map[string]any{}
		for _, s := range out {
			res = append(res, map[string]any{"metric": s.labels, "values": [][]any{{now, fmt.Sprint(s.v)}}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "matrix", "result": res}})
	}))
}

func TestMetricsStorageEndpoint(t *testing.T) {
	vm := storeVM(t)
	defer vm.Close()
	srv := &Server{Metrics: &VMClient{URL: vm.URL}}
	ms := loadMetricsStorage(context.Background(), srv.Metrics, config.MetricsDB{}, time.Now())
	if len(ms.Copies) != 2 {
		t.Fatalf("copies: %+v", ms)
	}
	a, b := ms.Copies[0], ms.Copies[1]
	if a.Name != "sanset-vm-0" || a.State != "ok" || a.FloorFrom != "running flag" || a.Retention != "1y" || a.GrowthFrom != "7-day trend" {
		t.Errorf("copy 0: %+v", a)
	}
	if b.State != "critical" || b.DaysLeft == nil || math.Abs(*b.DaysLeft-5) > 0.1 {
		t.Errorf("copy 1: %+v (days %v)", b, b.DaysLeft)
	}
	ps := storeProblems(ms)
	if len(ps) != 1 || ps[0].Count != 1 || ps[0].Objects[0] != "sanset-vm-1" || ps[0].Link != "/settings?tab=system" {
		t.Errorf("problems: %+v", ps)
	}
	samples := MetricsStorageSamples(context.Background(), srv.Metrics, config.MetricsDB{}, time.Now())
	days := 0
	for _, s := range samples {
		if s.Name == "sanset_metrics_storage_days_left" {
			days++
		}
	}
	if days != 1 { // copy 0 fits at retention: no days-left series
		t.Errorf("days-left samples %d: %+v", days, samples)
	}
	var got MetricsStorage
	if code := get(t, srv.Handler(), "/api/system/metrics-storage", &got); code != 200 || len(got.Copies) != 2 {
		t.Errorf("GET: %d %+v", code, got)
	}
}

func TestMetricsStorageDemo(t *testing.T) {
	ms := demoMetricsStorage(time.Now())
	if len(ms.Copies) != 2 || !ms.Sample {
		t.Fatalf("%+v", ms)
	}
	for _, c := range ms.Copies {
		if c.State != "ok" || c.GBPerDay == nil || c.SteadyGB == nil || c.DaysLeft == nil || c.BytesPerSample == nil {
			t.Errorf("demo copy not filled or not ok: %+v", c)
		}
	}
	if len(storeProblems(ms)) != 0 {
		t.Error("demo shows a problem")
	}
}
