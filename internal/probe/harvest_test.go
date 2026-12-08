package probe

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestHarvestLabelsNoPathOrSerial(t *testing.T) {
	for _, m := range HarvestMetrics {
		if !strings.HasPrefix(m.Name, "lun_") {
			continue
		}
		if slices.Contains(m.Labels, "path") || slices.Contains(m.Labels, "serial") {
			t.Errorf("%s expects path or serial: Harvest never exports them on lun metrics", m.Name)
		}
	}
}

func TestHarvestClusterChecks(t *testing.T) {
	tests := []struct {
		name string
		per  map[string]map[string]int
		want map[string]string // check name -> level
		has  string            // substring in some detail
	}{
		{"nothing", map[string]map[string]int{}, map[string]string{"ONTAP clusters": Warn}, "is Harvest writing"},
		{"zapi cluster", map[string]map[string]int{
			"volume_labels":                      {"c1": 10, "c2": 5},
			"lun_labels":                         {"c1": 4, "c2": 3},
			"lun_labels_serial":                  {"c1": 4},
			"qos_detail_volume_resource_latency": {"c1": 9, "c2": 9},
			"fcp_util_percent":                   {"c1": 2},
			"headroom_aggr_current_utilization":  {"c1": 1, "c2": 1},
		}, map[string]string{
			"ONTAP clusters with no serial_hex on lun_labels": Warn,
			"fcp_util_percent":                   Warn,
			"qos_detail_volume_resource_latency": OK,
			"headroom_aggr_current_utilization":  OK,
		}, "c2: their LUNs cannot be mapped"},
		{"all good", map[string]map[string]int{
			"volume_labels":                      {"c1": 1},
			"lun_labels":                         {"c1": 1},
			"lun_labels_serial":                  {"c1": 1},
			"qos_detail_volume_resource_latency": {"c1": 1},
			"fcp_util_percent":                   {"c1": 1},
			"headroom_aggr_current_utilization":  {"c1": 1},
		}, map[string]string{"ONTAP clusters with no serial_hex on lun_labels": OK, "fcp_util_percent": OK}, "on all 1 clusters"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := HarvestClusterChecks(tt.per)
			lv := map[string]string{}
			var all string
			for _, c := range got {
				lv[c.Name] = c.Level
				all += c.Detail + "\n"
			}
			for n, l := range tt.want {
				if lv[n] != l {
					t.Errorf("%s: level %q, want %q (%v)", n, lv[n], l, got)
				}
			}
			if !strings.Contains(all, tt.has) {
				t.Errorf("no %q in %s", tt.has, all)
			}
		})
	}
}

func TestVMFlagChecks(t *testing.T) {
	tests := []struct {
		name  string
		flags string
		want  map[string]string
	}{
		{"defaults", "-httpListenAddr=\":8428\"\n", map[string]string{
			"search.maxQueryLen": Warn, "search.maxQueryDuration": Warn, "retentionPeriod": Warn}},
		{"tuned", "-search.maxQueryLen=\"1MB\"\n-search.maxQueryDuration=\"5m0s\"\n-retentionPeriod=\"400d\"\n", map[string]string{
			"search.maxQueryLen": OK, "search.maxQueryDuration": OK, "retentionPeriod": OK}},
		{"months and KiB", "-search.maxQueryLen=256KiB\n-search.maxQueryDuration=10m\n-retentionPeriod=2\n", map[string]string{
			"search.maxQueryLen": OK, "search.maxQueryDuration": OK, "retentionPeriod": OK}},
		{"short", "-search.maxQueryLen=\"64KB\"\n-search.maxQueryDuration=\"1m\"\n-retentionPeriod=\"30d\"\n", map[string]string{
			"search.maxQueryLen": Warn, "search.maxQueryDuration": Warn, "retentionPeriod": Warn}},
		{"garbage", "-retentionPeriod=\"forever\"\n", map[string]string{"retentionPeriod": Warn}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := map[string]string{}
			for _, c := range VMFlagChecks(ParseVMFlags(tt.flags)) {
				got[c.Name] = c.Level
			}
			for k, v := range tt.want {
				if got[k] != v {
					t.Errorf("%s = %q, want %q", k, got[k], v)
				}
			}
		})
	}
}

func TestParseRetention(t *testing.T) {
	for in, want := range map[string]time.Duration{"1": 31 * 24 * time.Hour, "35d": 35 * 24 * time.Hour, "1y": 365 * 24 * time.Hour, "2w": 14 * 24 * time.Hour} {
		if got, err := parseRetention(in); err != nil || got != want {
			t.Errorf("%s: %v %v", in, got, err)
		}
	}
}

// TestPrefixCheck: Harvest's exporter global_prefix hides every metric from SANset.
func TestPrefixCheck(t *testing.T) {
	if _, ok := PrefixCheck(map[string]int{}); ok {
		t.Error("no names: no check")
	}
	if _, ok := PrefixCheck(map[string]int{"lun_labels": 3}); ok {
		t.Error("plain names: no check")
	}
	c, ok := PrefixCheck(map[string]int{"netapp_lun_labels": 3, "netapp_volume_labels": 2})
	if !ok || c.Level != Warn || !strings.Contains(c.Detail, "(netapp_)") {
		t.Errorf("%+v %v", c, ok)
	}
}
