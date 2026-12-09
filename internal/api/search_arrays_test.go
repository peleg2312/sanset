package api

import (
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

// A NetApp cluster known only from Harvest's numbers is found by name and
// opens its array page; an array the topology search already found is not
// listed twice.
func TestArraySearchHits(t *testing.T) {
	set := &arraySet{rows: []ArrayRow{
		{ArrayInv: topology.ArrayInv{Platform: topology.PlatONTAP, Name: "ntap-05"}},
		{ArrayInv: topology.ArrayInv{Platform: topology.PlatONTAP, Name: "ntap-01"}},
		{ArrayInv: topology.ArrayInv{Platform: topology.PlatPowerFlex, Name: "pflex-01"}},
	}}
	have := []topology.Hit{{Kind: "array", Name: "pflex-01", Ref: "/luns?array=pflex-01"}}
	for _, tc := range []struct {
		q    string
		want []string
	}{
		{"NTAP-05", []string{"ntap-05"}},
		{"ntap", []string{"ntap-05", "ntap-01"}},
		{"pflex-01", nil}, // already a topology hit
		{"n", nil},        // too short
		{"ntap 05", nil},  // two words: the topology search's job
		{"vm001", nil},
	} {
		got := arraySearchHits(set, tc.q, have)
		if len(got) != len(tc.want) {
			t.Errorf("%q: %+v, want %v", tc.q, got, tc.want)
			continue
		}
		for i, h := range got {
			if h.Name != tc.want[i] || h.Kind != "array" || h.Ref != "/arrays/"+tc.want[i] || h.Where != "NetApp cluster" {
				t.Errorf("%q: hit %d %+v", tc.q, i, h)
			}
		}
	}
	if arraySearchHits(nil, "ntap", nil) != nil {
		t.Error("no arrays answer yet: hits")
	}
}
