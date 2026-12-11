package api

import (
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

func TestWithSRPs(t *testing.T) {
	srps := map[string][]string{"0001": {"SRP_1"}, "0002": {"SRP_1", "SRP_2"}}
	paths := []topology.PathRow{
		{Platform: "powermax", Array: "0001", StorageGroups: []string{"sg1"}},
		{Platform: "powermax", Array: "0002"},
		{Platform: "netapp"},
		{Platform: "powermax", Array: "0003"},
	}
	got := withSRPs(paths, srps)
	want := []string{"SRP_1", "", "", ""}
	for i, w := range want {
		if got[i].SRP != w {
			t.Errorf("row %d: SRP %q, want %q", i, got[i].SRP, w)
		}
	}
	if paths[0].SRP != "" {
		t.Error("the shared paths were changed")
	}
	if none := withSRPs(paths[1:], srps); &none[0] != &paths[1] {
		t.Error("no SRP to set: the same slice is returned")
	}
	if withSRPs(paths, nil)[0].SRP != "" {
		t.Error("no SRP numbers: no SRP")
	}
}
