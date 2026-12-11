package unisphere

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sched"
	"github.com/peleg2312/sanset/internal/sim"
)

// The collector against sansim's PowerMax-inside-the-array modes: each
// mode's number lands under its sanset_powermax_* name on the array it hits,
// and the same number stays normal with no fault.
func TestCycleSimDeep(t *testing.T) {
	if testing.Short() {
		t.Skip("one collector cycle per fault mode")
	}
	// Other tests of the package use the same source name and array ids
	// against servers that refuse the deep categories: start with none refused.
	deepMu.Lock()
	deepOff = map[string]time.Time{}
	deepMu.Unlock()
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	type want struct {
		metric string
		group  bool // on the mode's group (else any id on the array)
		min    float64
	}
	for _, tc := range []struct {
		mode string
		w    want
	}{
		{"", want{"sanset_powermax_be_director_percent_busy", false, -1}},
		{sim.FaultUniBEBusy, want{"sanset_powermax_be_director_percent_busy", false, 85}},
		{sim.FaultUniCompression, want{"sanset_powermax_be_director_compressed_reqs", false, 0}},
		{sim.FaultUniDriveRT, want{"sanset_powermax_disk_group_response_time", false, 5}},
		{sim.FaultUniWPLimit, want{"sanset_powermax_array_system_wp_events", false, 25}},
		{sim.FaultUniSGWP, want{"sanset_powermax_storage_group_wp_count", true, 46000}},
		{sim.FaultUniWritePacing, want{"sanset_powermax_storage_group_write_paced_delay", true, 2.9}},
		{sim.FaultUniXCopy, want{"sanset_powermax_storage_group_xcopy_mb", true, 500}},
		{sim.FaultUniReadMiss, want{"sanset_powermax_storage_group_read_miss_response_time", true, 4.9}},
		{sim.FaultUniFEQueue, want{"sanset_powermax_fe_director_queue_depth_utilization", false, 85}},
		{sim.FaultUniHotDevice, want{"sanset_powermax_device_write_response_time", false, 23}},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			e := sim.New(sim.Small, 1)
			if err := e.SetFaults(tc.mode); err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(e.Unisphere(0))
			defer srv.Close()
			src := testSource(srv.URL)
			// Its own source name: a fixture test that refused a deep category
			// for u4p-test turns it off for a day (deepOff is per process).
			src.Name = "u4p-deep-sim"
			src.Unisphere.Categories = []string{"StorageGroup", "FEPort", "FEDirector"}
			src.Unisphere.DeviceMetrics = tc.mode == sim.FaultUniHotDevice
			c, err := New(src, nil)
			if err != nil {
				t.Fatal(err)
			}
			col := NewCollector(c)
			r, err := col.Cycle(context.Background(), time.Now())
			if err != nil && !sched.IsPartial(err) {
				t.Fatalf("cycle: %v", err)
			}
			first := col.arrays[0]
			sg := ""
			if tc.w.group {
				for _, s := range r.Samples {
					if s.Name == tc.w.metric && sampleLabel(s, "array") == first && (sg == "" || sampleLabel(s, "id") < sg) {
						sg = sampleLabel(s, "id")
					}
				}
			}
			top, n := -1.0, 0
			for _, s := range r.Samples {
				if s.Name != tc.w.metric || sampleLabel(s, "array") != first || (sg != "" && sampleLabel(s, "id") != sg) {
					continue
				}
				n++
				top = max(top, s.Value)
			}
			if n == 0 {
				t.Fatalf("no %s on array %s", tc.w.metric, first)
			}
			if tc.mode == "" && (top > 60 || top < 0) {
				t.Errorf("normal %s = %v", tc.w.metric, top)
			}
			if tc.mode != "" && top < tc.w.min {
				t.Errorf("%s: %s = %v, want at least %v", tc.mode, tc.w.metric, top, tc.w.min)
			}
		})
	}
}
