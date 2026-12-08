package topology

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// A device in a cascaded parent and its child, or in two masking groups,
// counts in each group's Devices, but once in OwnDevices: the array totals
// the Capacity page and the LUN list's array menu show add up exactly. The
// same group name on another array is its own group.
func TestArrayGroupsOwnCountsEachDeviceOnce(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	const tb = int64(1) << 40
	vol := func(id string, sgs ...string) unisphere.Volume {
		return unisphere.Volume{ID: id, SizeBytes: tb, SGs: sgs}
	}
	pm := &unisphere.Inventory{Source: "u1", Arrays: []unisphere.ArrayInventory{
		{Array: "000120000001", Volumes: []unisphere.Volume{
			vol("00001", "SG_PARENT", "SG_GOLD"), vol("00002", "SG_PARENT", "SG_GOLD"), vol("00003", "SG_PARENT", "SG_SILVER"),
			vol("00004", "SG_A", "SG_B"), // two masking groups of one device each: the first by name owns it
			vol("00005"),                 // in no group
		}},
		{Array: "000120000002", Volumes: []unisphere.Volume{vol("00001", "SG_GOLD")}},
	}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{PowerMax: []*unisphere.Inventory{pm}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	gs, err := s.ArrayGroups(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	type want struct{ devices, own int }
	wants := map[string]want{
		"000120000001/SG_A": {1, 1}, "000120000001/SG_B": {1, 0}, "000120000001/SG_GOLD": {2, 0},
		"000120000001/SG_PARENT": {3, 3}, "000120000001/SG_SILVER": {1, 0}, "000120000002/SG_GOLD": {1, 1},
	}
	if len(gs) != len(wants) {
		t.Fatalf("groups %+v", gs)
	}
	own := map[string]int64{}
	for i, g := range gs {
		k := g.Array + "/" + g.Group
		w, ok := wants[k]
		if !ok || g.Devices != w.devices || g.OwnDevices != w.own || g.Bytes != int64(w.devices)*tb || g.OwnBytes != int64(w.own)*tb {
			t.Errorf("%s: %+v, want %+v", k, g, w)
		}
		if i > 0 && k < gs[i-1].Array+"/"+gs[i-1].Group {
			t.Errorf("not in array, group order at %s", k)
		}
		own[g.Array] += g.OwnBytes
	}
	if own["000120000001"] != 4*tb || own["000120000002"] != tb {
		t.Errorf("own bytes per array %v: want each grouped device once", own)
	}
}
