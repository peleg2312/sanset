package api

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ucs"
	"github.com/peleg2312/sanset/internal/topology"
)

// The FI step of a VM path takes load and CRC from the MDS ports the lane's
// uplinks land on: UCS Central 2.0+ has no port counters, and the path card
// of a 92% busy FI stayed green while the FI page said busy.
func TestFIMDSEnd(t *testing.T) {
	const up1, up2 = "20:01:00:de:fb:01:00:01", "20:02:00:de:fb:01:00:01"
	fab := []*mds.Inventory{{Switch: "mds-a1", Fabric: "A",
		Ports:  []mds.Port{{Name: "fc1/1", VSAN: 10, State: "up"}, {Name: "fc1/2", VSAN: 10, State: "up"}},
		Logins: []mds.Login{{Port: "fc1/1", VSAN: 10, WWPN: up1}, {Port: "fc1/2", VSAN: 10, WWPN: up2}}}}
	dom := &ucs.Inventory{Domain: "ucs-02", Uplinks: []ucs.Uplink{
		{FI: "A", Port: "1/1", State: "up", WWPN: up1, Speed: 32}, {FI: "A", Port: "1/2", State: "up", WWPN: up2, Speed: 32}}}
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, nil, topology.Inputs{Fabric: fab, UCS: []*ucs.Inventory{dom}}); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	s := &Server{Snaps: snaps}
	try := func(q string, key func(map[string]string) string) map[string]float64 {
		switch {
		case strings.Contains(q, "utilization"):
			return map[string]float64{"mds-a1/fc1/1": 0.92, "mds-a1/fc1/2": 0.85}
		case strings.Contains(q, "crc"):
			return map[string]float64{"mds-a1/fc1/1": 3, "mds-a1/fc1/2": 2}
		}
		return nil
	}
	for _, tc := range []struct {
		name    string
		uplinks []string
		util    float64
		crc     float64
	}{
		{"both uplinks", []string{"1/1", "1/2"}, 0.92, 5},
		{"one uplink", []string{"1/2"}, 0.85, 2},
	} {
		fis := []FIHealth{{Domain: "ucs-02", Side: "A", Uplinks: tc.uplinks}, {Domain: "ucs-09", Side: "B", Uplinks: []string{"1/1"}}}
		s.fiMDSEnd(context.Background(), fis, try)
		if fis[0].MDSUtil == nil || *fis[0].MDSUtil != tc.util || fis[0].MDSErrors == nil || *fis[0].MDSErrors != tc.crc {
			t.Errorf("%s: MDS end %v %v, want %v %v", tc.name, fis[0].MDSUtil, fis[0].MDSErrors, tc.util, tc.crc)
		}
		if fis[1].MDSUtil != nil || fis[1].MDSErrors != nil {
			t.Errorf("%s: unknown FI got numbers", tc.name)
		}
	}
}
