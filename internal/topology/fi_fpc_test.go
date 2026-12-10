package topology

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ucs"
)

// Site shape: the FI reaches the MDS through an F port-channel (TF). Its
// uplink members log in nowhere; the FI logs in on port-channel101 (once per
// trunked VSAN) with a pWWN UCS does not list, and its vHBAs FDISC behind.
// The FI page places its port-channel on the MDS port-channel and the switch
// page names the FI's own login.
func TestFIFPortChannelLanding(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	const fiPC, vh1, vh2 = "24:0a:00:de:fb:00:00:01", "20:00:00:25:b5:aa:00:01", "20:00:00:25:b5:aa:00:02"
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	fab := []*mds.Inventory{{Switch: "mds-a1", Fabric: "A", Collected: at, ISLsRead: true,
		Ports: []mds.Port{{Name: "fc1/1", VSAN: 1, State: "up", Mode: "TF"}, {Name: "fc1/2", VSAN: 1, State: "up", Mode: "TF"},
			{Name: "port-channel101", VSAN: 1, State: "up", Mode: "TF"}},
		PortChannels: []mds.PortChannel{{Name: "port-channel101", Members: []mds.PCMember{{Port: "fc1/1", State: "up"}, {Port: "fc1/2", State: "up"}}}},
		Logins: []mds.Login{{Port: "port-channel101", VSAN: 10, WWPN: fiPC}, {Port: "port-channel101", VSAN: 11, WWPN: fiPC},
			{Port: "port-channel101", VSAN: 10, WWPN: vh1}, {Port: "port-channel101", VSAN: 10, WWPN: vh2}}}}
	dom := &ucs.Inventory{Domain: "ucs-1",
		Uplinks: []ucs.Uplink{{FI: "A", Port: "1/1", State: "up", WWPN: "20:01:00:de:fb:00:00:01", PortChannel: "10", Speed: 32},
			{FI: "A", Port: "1/2", State: "up", WWPN: "20:02:00:de:fb:00:00:01", PortChannel: "10", Speed: 32}},
		VHBAs: []ucs.VHBA{{WWPN: vh1, FI: "A", Name: "fc0"}, {WWPN: vh2, FI: "A", Name: "fc0"}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{Fabric: fab, UCS: []*ucs.Inventory{dom}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p, err := s.FIDetail(context.Background(), "ucs-1", "A")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.PortChannels) != 1 || p.PortChannels[0].Switch != "mds-a1" || p.PortChannels[0].SwitchPort != "port-channel101" {
		t.Errorf("FI port-channel landing %+v", p.PortChannels)
	}
	// The map counts the FI port-channel as one FI uplink, and not as an ISL
	// with no peer read (site: every FI port-channel listed under "unmatched").
	if m, err := s.FabricMap(context.Background()); err != nil || len(m.Switches) != 1 || m.Switches[0].FIs != 1 || len(m.Unmatched) != 0 {
		t.Errorf("map FI uplinks / unmatched ISLs: %+v %v", m, err)
	}
	d, err := s.SwitchPage(context.Background(), "mds-a1")
	if err != nil {
		t.Fatal(err)
	}
	for _, sp := range d.PortList {
		if sp.Port != "port-channel101" {
			continue
		}
		for _, l := range sp.Logins {
			if l.WWPN == fiPC && l.FI != "ucs-1/A" {
				t.Errorf("FI login not named: %+v", l)
			}
			if l.WWPN != fiPC && l.ViaFI != "ucs-1/A" {
				t.Errorf("vHBA %+v", l)
			}
		}
		return
	}
	t.Error("port-channel101 not on the switch page")
}
