package api

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A PowerMax array that two Unisphere servers both manage (both answer
// "local") writes every storage group series twice, once per instance label.
// Per-group numbers must fold those (max), never add them: a sum by (array,
// id) showed twice the group's real IOPS.
func TestPowerMaxGroupIOPSNotSummedPerInstance(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	bad := regexp.MustCompile(`sum(\s+by\s*\([^)]*\))?\s*\(\s*(avg_over_time|last_over_time|quantile_over_time)\(\s*(0\.5,\s*)?sanset_powermax_storage_group_`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if bad.MatchString(line) {
				t.Errorf("%s:%d sums storage group series across Unisphere instances: %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}

func TestHeatmapPowerMaxIOPSFoldsInstances(t *testing.T) {
	for _, src := range heatSources {
		q := src.iopsQuery(strings.Join(src.By, ", "), "30m")
		pm := src.Platform == "powermax" && src.Kind == ""
		if src.Platform == "powermax" && !strings.Contains(q, "max by (array, id) (avg_over_time(") {
			t.Errorf("%s %s: not folded per instance: %s", src.Platform, src.Kind, q)
		}
		if got := strings.Contains(q, "max by (array, id) (avg_over_time(sanset_powermax_storage_group_host_ios[30m]))"); got != pm {
			t.Errorf("%s: %s", src.Platform, q)
		}
		if !strings.HasPrefix(q, "sum by (") {
			t.Errorf("%s: rows must still sum their series: %s", src.Platform, q)
		}
	}
}
