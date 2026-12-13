package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ucs"
	"github.com/peleg2312/sanset/internal/topology"
)

// Site shape: the FI's SAN port-channel lands on an MDS F port-channel
// (TF). The channel row has load but TxWait, CRC and credit loss are per
// member: the FI page takes them from the MDS members (it said "slow drain
// not measured" on a 9.4 switch that reports TxWait).
func TestFIPageMDSPortChannelMembers(t *testing.T) {
	const fiPC, vh = "24:0a:00:de:fb:00:00:01", "20:00:00:25:b5:aa:00:01"
	fab := []*mds.Inventory{{Switch: "mds-a1", Fabric: "A",
		Ports: []mds.Port{{Name: "fc1/1", VSAN: 1, State: "up", Mode: "TF"}, {Name: "fc1/2", VSAN: 1, State: "up", Mode: "TF"},
			{Name: "port-channel101", VSAN: 1, State: "up", Mode: "TF"}},
		PortChannels: []mds.PortChannel{{Name: "port-channel101", Members: []mds.PCMember{{Port: "fc1/1", State: "up"}, {Port: "fc1/2", State: "up"}}}},
		Logins:       []mds.Login{{Port: "port-channel101", VSAN: 10, WWPN: fiPC}, {Port: "port-channel101", VSAN: 10, WWPN: vh}}}}
	dom := &ucs.Inventory{Domain: "ucs-1",
		Uplinks: []ucs.Uplink{{FI: "A", Port: "1/1", State: "up", PortChannel: "10", Speed: 32}, {FI: "A", Port: "1/2", State: "up", PortChannel: "10", Speed: 32}},
		VHBAs:   []ucs.VHBA{{WWPN: vh, FI: "A", Name: "fc0"}}}
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, nil, topology.Inputs{Fabric: fab, UCS: []*ucs.Inventory{dom}}); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	vm := httptest.NewServer(fakeVM{
		"sanset_mds_port_utilization_ratio": {{"instance": "mds-a1", "port": "port-channel101", "value": "0.4"}},
		"sanset_mds_port_txwait_total":      {{"instance": "mds-a1", "port": "fc1/1", "value": "0"}, {"instance": "mds-a1", "port": "fc1/2", "value": "36000"}},
		"sanset_mds_port_crc_errors_total":  {{"instance": "mds-a1", "port": "fc1/1", "value": "2"}, {"instance": "mds-a1", "port": "fc1/2", "value": "3"}},
	})
	defer vm.Close()
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()
	var p FIDetailPage
	if code := get(t, h, "/api/fabric/fi/ucs-1/A", &p); code != 200 {
		t.Fatalf("FI page: %d", code)
	}
	if len(p.PortChannels) != 1 || p.PortChannels[0].SwitchPort != "port-channel101" || len(p.PortChannels[0].MDSMembers) != 2 {
		t.Fatalf("port-channels %+v", p.PortChannels)
	}
	n := p.Numbers["pc-10"]
	if n.MDSUtil == nil || *n.MDSUtil != 0.4 || n.MDSTxWait == nil || *n.MDSTxWait <= 0 || n.MDSCRC == nil || *n.MDSCRC != 5 {
		t.Errorf("pc numbers util %v txwait %v crc %v", n.MDSUtil, n.MDSTxWait, n.MDSCRC)
	}
	// Uplink load: the one port-channel carries the vHBA; one member down leaves 32 of 64 Gb/s.
	if p.Load == nil || len(p.Load.Lanes) != 1 || p.Load.Lanes[0].VHBAs != 1 || p.Load.Lanes[0].DownWhat != "one member" || p.Load.Lanes[0].DownSpeedGbps != 32 {
		t.Errorf("load %+v", p.Load)
	}
	var sl []SwitchFILoad
	if code := get(t, h, "/api/fabric/fi-load?switch=mds-a1", &sl); code != 200 || len(sl) != 1 || sl[0].FI != "ucs-1/A" || len(sl[0].Lanes) != 1 {
		t.Errorf("switch FI load %d %+v", code, sl)
	}
}
