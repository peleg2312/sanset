package aria

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// kbPeakKeys is the shape of a statkeys answer on an Aria that keeps the
// "within collection cycle" peaks (Broadcom KB 444403) under its own names,
// per disk and as an aggregate, and not the default readLatency_peak.
var kbPeakKeys = []string{
	"virtualDisk|totalReadLatency_average", "virtualDisk|totalWriteLatency_average",
	"virtualDisk|peakReadLatency", "virtualDisk|peakWriteLatency",
	"virtualDisk:scsi0:0|vDiskPeakLatency", "virtualDisk:scsi0:1|vDiskPeakLatency",
	"virtualDisk:Aggregate of all instances|vDiskPeakLatency",
	"virtualDisk:Aggregate of all instances|peakNumberReadAveraged", "virtualDisk:Aggregate of all instances|peakNumberWriteAveraged",
	"virtualDisk:scsi0:0|peakNumberReadAveraged", "virtualDisk:scsi0:1|peakNumberReadAveraged",
	"virtualDisk|vDiskOIO_Peak",
	"guest|Peak_Disk_Queue",
	"guest|peak_cpu_usage",                  // not a disk queue: left out
	"datastore|peakLatency",                 // not the VM's disks
	"cpu|readyPct", "virtualDisk|readPeakX", // "readPeakX": other peak, default name
}

func TestPeakMetric(t *testing.T) {
	for _, tc := range []struct{ key, metric, inst string }{
		{"virtualDisk|peakReadLatency", PeakReadLatency, ""},
		{"virtualDisk|writeLatency_peak", PeakWriteLatency, ""},
		{"virtualDisk:Aggregate of all instances|vDiskPeakLatency", PeakLatency, "Aggregate of all instances"},
		{"VIRTUALDISK|PEAKLATENCY", PeakLatency, ""},
		{"virtualDisk|peakNumberReadAveraged", PeakReadIOPS, ""},
		{"virtualDisk|peak_write_iops", PeakWriteIOPS, ""},
		{"virtualDisk|peakCommandsRead", PeakReadIOPS, ""},
		{"virtualDisk|peakCommands", "sanset_aria_virtualdisk_peakcommands", ""},
		{"virtualDisk:scsi0:0|vDiskOIO_Peak", "sanset_aria_virtualdisk_vdiskoio_peak", "scsi0:0"},
		{"guest|Peak_Disk_Queue", PeakDiskQueue, ""},
		{"guest|peak_cpu_usage", "", ""},
		{"datastore|peakLatency", "", ""},
		{"virtualDisk|totalReadLatency_average", "", ""},
		{"virtualDisk|threadPeakLatency", PeakLatency, ""}, // "thread" is not "read"
		{"peakLatency", "", ""},
		{"virtualDisk|read_peak", PeakReadKBps, ""},
		{"virtualDisk|peakWrite", PeakWriteKBps, ""},
		{"virtualDisk:Aggregate of all instances|peakReadRate", PeakReadKBps, "Aggregate of all instances"},
		{"virtualDisk|peak_write_kbps", PeakWriteKBps, ""},
		{"virtualDisk|peakThroughputRead", PeakReadKBps, ""},
		{"virtualDisk|usage_peak", "sanset_aria_virtualdisk_usage_peak", ""}, // read + write together: no side
	} {
		m, inst := peakMetric(tc.key)
		if m != tc.metric || inst != tc.inst {
			t.Errorf("%s: (%q, %q), want (%q, %q)", tc.key, m, inst, tc.metric, tc.inst)
		}
	}
}

func TestPickPeaks(t *testing.T) {
	for _, tc := range []struct {
		name string
		have []string
		skip []string
		want map[string]string
	}{
		{"kb shape", kbPeakKeys, nil, map[string]string{
			"virtualDisk|peakReadLatency":                                    PeakReadLatency,
			"virtualDisk|peakWriteLatency":                                   PeakWriteLatency,
			"virtualDisk:Aggregate of all instances|vDiskPeakLatency":        PeakLatency,
			"virtualDisk:Aggregate of all instances|peakNumberReadAveraged":  PeakReadIOPS,
			"virtualDisk:Aggregate of all instances|peakNumberWriteAveraged": PeakWriteIOPS,
			"virtualDisk|vDiskOIO_Peak":                                      "sanset_aria_virtualdisk_vdiskoio_peak",
			"guest|Peak_Disk_Queue":                                          PeakDiskQueue,
			"virtualDisk|readPeakX":                                          "sanset_aria_virtualdisk_readpeakx",
		}},
		{"served metric skipped", []string{"virtualDisk|peakReadLatency", "virtualDisk|peakWriteLatency"}, []string{PeakWriteLatency},
			map[string]string{"virtualDisk|peakReadLatency": PeakReadLatency}},
		{"one disk instance", []string{"virtualDisk:scsi0:0|peakWriteLatency"}, nil,
			map[string]string{"virtualDisk:scsi0:0|peakWriteLatency": PeakWriteLatency}},
		{"several instances, no aggregate", []string{"virtualDisk:scsi0:0|peakWriteLatency", "virtualDisk:scsi0:1|peakWriteLatency"}, nil, map[string]string{}},
		{"plain beats aggregate", []string{"virtualDisk:Aggregate of all instances|peakLatency", "virtualDisk|peakLatency"}, nil,
			map[string]string{"virtualDisk|peakLatency": PeakLatency}},
		{"none", []string{"virtualDisk|totalReadLatency_average", "cpu|readyPct"}, nil, map[string]string{}},
	} {
		got := pickPeaks(tc.have, func(m string) bool { return slices.Contains(tc.skip, m) })
		if !maps.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// An Aria with KB-style peak keys only: statkeys once per resource list
// (shared with the alias search), the peak keys asked in the same stats call,
// their samples stored under the peak metric names; an empty configured
// readLatency_peak does not hide peakReadLatency.
func TestPeakKeysLearned(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	inner := fakeAria(t)
	defer inner.Close()
	var keyCalls, statCalls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/statkeys") {
			keyCalls.Add(1)
			var out []any
			for _, k := range append(kbPeakKeys, "virtualDisk|readLatency_peak") {
				out = append(out, map[string]string{"key": k})
			}
			json.NewEncoder(w).Encode(map[string]any{"stat-key": out})
			return
		}
		if r.URL.Path != pathQuery {
			proxy(inner.URL, w, r)
			return
		}
		statCalls.Add(1)
		var q statsQuery
		json.NewDecoder(r.Body).Decode(&q)
		var out []map[string]any
		for _, id := range q.ResourceID {
			var st []any
			for _, k := range q.StatKey {
				if k == "virtualDisk|readLatency_peak" || !slices.Contains(kbPeakKeys, k) {
					continue // the configured peak keys are empty here
				}
				st = append(st, map[string]any{"timestamps": []int64{q.End - 60_000}, "statKey": map[string]string{"key": k}, "data": []float64{7}})
			}
			out = append(out, map[string]any{"resourceId": id, "stat-list": map[string]any{"stat": st}})
		}
		json.NewEncoder(w).Encode(map[string]any{"values": out})
	}))
	defer srv.Close()
	src := testSource(srv.URL)
	src.Aria.StatKeys = []string{"virtualDisk|totalReadLatency_average", "virtualDisk|readLatency_peak"}
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	t0 := time.Date(2026, 12, 10, 10, 0, 30, 0, time.UTC)
	got := map[string]int{}
	for i := range 3 {
		res, err := cycleCommit(col, t0.Add(time.Duration(i)*5*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range res.Samples {
			got[s.Name]++
		}
	}
	for _, m := range []string{PeakReadLatency, PeakWriteLatency, PeakLatency, PeakReadIOPS, PeakWriteIOPS, PeakDiskQueue} {
		if got[m] == 0 {
			t.Errorf("no %s samples (got %v)", m, got)
		}
	}
	if n := keyCalls.Load(); n != 1 {
		t.Errorf("statkeys called %d times, want once per resource list", n)
	}
	if got := c.Peaks()[PeakReadLatency]; got != "virtualDisk|peakReadLatency" {
		t.Errorf("read peak read as %q", got)
	}
	qk := c.queryKeys()
	if !slices.Contains(qk, "virtualDisk|readLatency_peak") || !slices.Contains(qk, "virtualDisk|peakReadLatency") {
		t.Errorf("query keys %v: configured key dropped or peak key not asked", qk)
	}
	if slices.Contains(qk, "virtualDisk:scsi0:0|vDiskPeakLatency") {
		t.Error("a per-disk instance asked although the aggregate exists")
	}
}
