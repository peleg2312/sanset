package unisphere

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"
)

// TestToSamplesKeepsUsedFields: metric_type=All returns every metric of a
// category; only the fields SANset reads become series.
func TestToSamplesKeepsUsedFields(t *testing.T) {
	row := `{"timestamp": 1765087500000, "HostIOs": 10, "WriteResponseTime": 2.5, "HostIOLimitPercentTimeExceeded": 30,
		"BEReadReqs": 1, "AvgIOSize": 8, "PercentHit": 90, "Name": "x", "PercentBusy": 40, "QueueDepthUtilization": 5,
		"PercentCacheWP": 81, "AvgCycleTime": 15}`
	tests := []struct {
		cat  string
		want []string
	}{
		{"StorageGroup", []string{"sanset_powermax_storage_group_host_io_limit_percent_time_exceeded", "sanset_powermax_storage_group_host_ios", "sanset_powermax_storage_group_write_response_time"}},
		{"FEPort", []string{"sanset_powermax_fe_port_host_ios", "sanset_powermax_fe_port_percent_busy", "sanset_powermax_fe_port_write_response_time"}},
		{"FEDirector", []string{"sanset_powermax_fe_director_host_ios", "sanset_powermax_fe_director_percent_busy", "sanset_powermax_fe_director_queue_depth_utilization", "sanset_powermax_fe_director_write_response_time"}},
		{"RDFA", []string{"sanset_powermax_rdfa_avg_cycle_time"}},
		{"Array", nil}, // pickSamples writes it
		{"RDFS", nil},
		// A category added by hand keeps everything numeric.
		{"BEDirector", []string{"sanset_powermax_be_director_avg_io_size", "sanset_powermax_be_director_avg_cycle_time", "sanset_powermax_be_director_be_read_reqs",
			"sanset_powermax_be_director_host_io_limit_percent_time_exceeded", "sanset_powermax_be_director_host_ios", "sanset_powermax_be_director_percent_busy",
			"sanset_powermax_be_director_percent_cache_wp", "sanset_powermax_be_director_percent_hit", "sanset_powermax_be_director_queue_depth_utilization",
			"sanset_powermax_be_director_write_response_time"}},
	}
	for _, tc := range tests {
		var m CategoryMetrics
		if err := json.Unmarshal([]byte(`{"metric_instances":[{"id":"a","metrics":[`+row+`]}]}`), &m); err != nil {
			t.Fatal(err)
		}
		s, newest := toSamples("u4p", "000120000001", tc.cat, m, time.Time{})
		if !newest.Equal(time.UnixMilli(1765087500000)) {
			t.Errorf("%s: newest %v (the window must advance even when no field is kept)", tc.cat, newest)
		}
		var got []string
		for _, x := range s {
			got = append(got, x.Name)
		}
		sort.Strings(got)
		sort.Strings(tc.want)
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%s:\n got %v\nwant %v", tc.cat, got, tc.want)
		}
	}
}
