package api

import (
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestIgnoredBy(t *testing.T) {
	rules := []config.CheckIgnore{
		{Check: "host_single_hba", Object: "vc-a/esx-lab-*", Reason: "lab hosts"},
		{Check: "zone_no_target", Object: "A/z_old", Reason: "kept for the move"},
		{Check: "*", Object: "vc-b/esx-01", Reason: "being retired"},
	}
	for _, tc := range []struct {
		check, object string
		want          bool
	}{
		{"host_single_hba", "vc-a/esx-lab-03", true},
		{"host_single_hba", "vc-a/esx-prod-03", false},
		{"host_one_fabric", "vc-a/esx-lab-03", false}, // other check
		{"zone_no_target", "A/z_old", true},
		{"zone_no_target", "B/z_old", false},
		{"hba_speed_mismatch", "vc-b/esx-01", true}, // any check
	} {
		got := ignoredBy(rules, topology.Finding{Check: tc.check, Object: tc.object}) != nil
		if got != tc.want {
			t.Errorf("%s %s: ignored %v, want %v", tc.check, tc.object, got, tc.want)
		}
	}
}
