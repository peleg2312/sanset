package api

import (
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

// The array's latency in "the array answers in X" comes from every array step the VM has (PowerMax
// group, PowerFlex volume, NetApp LUN); before only the PowerMax group counted, so a PowerFlex or
// NetApp VM read "the array answers in unknown".
func TestArrayRTAllPlatforms(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	for _, tc := range []struct {
		name string
		hops []DiagHop
		want *float64
	}{
		{"powermax group", []DiagHop{{Key: "group", Items: []DiagItem{{Checks: []Check{{Now: f(2)}}}}}}, f(2)},
		{"powerflex volume", []DiagHop{{Key: "pf-volume", Items: []DiagItem{{Checks: []Check{{Now: f(3)}}}}}, {Key: "pf-pool", Items: []DiagItem{{Checks: []Check{{Now: f(9)}}}}}}, f(3)},
		{"netapp lun, worst of two", []DiagHop{{Key: "na-lun", Items: []DiagItem{{Checks: []Check{{Now: f(1)}}}, {Checks: []Check{{Now: f(4)}}}}}}, f(4)},
		{"item without checks", []DiagHop{{Key: "pf-volume", Items: []DiagItem{{}}}}, nil},
		{"no array step", []DiagHop{{Key: "vm"}}, nil},
	} {
		got := arrayRT(&Diagnosis{Hops: tc.hops})
		if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

// A NetApp VM whose LUN matches no Harvest LUN is told why its array is "not measured": no first pull will fix it.
func TestNetappUnmatchedWhy(t *testing.T) {
	read := &Diagnosis{Hops: []DiagHop{{Key: "na-lun", Items: []DiagItem{{Checks: []Check{{Now: func() *float64 { v := 1.0; return &v }()}}}}}}}
	for _, tc := range []struct {
		name  string
		paths []topology.PathRow
		out   *Diagnosis
		want  bool
	}{
		{"unmatched netapp", []topology.PathRow{{Platform: "netapp"}}, &Diagnosis{}, true},
		{"matched netapp", []topology.PathRow{{Platform: "netapp", NetApp: &topology.NALUN{}}}, &Diagnosis{}, false},
		{"powermax", []topology.PathRow{{Platform: "powermax"}}, &Diagnosis{}, false},
		{"unmatched but another step reads", []topology.PathRow{{Platform: "netapp"}}, read, false},
	} {
		got := netappUnmatchedWhy(&topology.VMDetail{Paths: tc.paths}, tc.out) != ""
		if got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}
