package api

import (
	"strings"
	"testing"

	mdssrc "github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestFIOneDown(t *testing.T) {
	lr := func(gbps float64) float64 { return mdssrc.FCLineRateBytes(gbps) }
	// FI A: pc-10 (2 x 32G members on MDS port-channel101) and a single 16G uplink 1/5.
	page := func(pinned bool) *topology.FIPage {
		p := &topology.FIPage{Domain: "ucs-1", Side: "A", PinningKnown: pinned,
			Uplinks: []topology.FIUplink{{Port: "1/1", PortChannel: "10", State: "up", Speed: 32}, {Port: "1/2", PortChannel: "10", State: "up", Speed: 32},
				{Port: "1/5", State: "up", Speed: 16, Switch: "mds-a1", SwitchPort: "fc1/9"}},
			PortChannels: []topology.FIPortChannel{{ID: "10", State: "up", Speed: 64, Members: 2, MembersUp: 2, Switch: "mds-a1", SwitchPort: "port-channel101", MDSMembers: []string{"fc1/1", "fc1/2"}}}}
		for i, at := range []string{"port-channel101", "port-channel101", "port-channel101", "fc1/9"} {
			v := topology.FIVHBA{WWPN: string(rune('a' + i)), Host: "esx" + string(rune('0'+i/2)), VC: "vc", Switch: "mds-a1", SwitchPort: at}
			if pinned {
				v.Pinned = map[bool]string{true: "1/5", false: "pc-10"}[at == "fc1/9"]
			}
			p.VHBAs = append(p.VHBAs, v)
		}
		return p
	}
	cases := []struct {
		name    string
		pinned  bool
		peak    []float64
		ok      []bool
		fiPeak  float64
		fiOK    bool
		by      string
		pcVHBAs int
		pcDown  int     // Gb/s left after one member
		pcUtil  float64 // after one member down; -1 not known
		upDown  int     // after 1/5 down: the FI's other lanes
		upUtil  float64
		issues  int
	}{
		{"pinned, calm", true, []float64{lr(64) * 0.3, lr(16) * 0.2}, []bool{true, true}, lr(64)*0.3 + lr(16)*0.1, true, "ucs", 3, 32, 0.6, 64, (0.3*64 + 0.1*16) / 64, 0},
		{"by logins, member down too hot", false, []float64{lr(64) * 0.45, lr(16) * 0.2}, []bool{true, true}, lr(64) * 0.5, true, "logins", 3, 32, 0.9, 64, 0.5, 1},
		{"no load read: not known, no issue", false, []float64{0, 0}, []bool{false, false}, 0, false, "logins", 3, 32, -1, 64, -1, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := page(c.pinned)
			lanes, match := fiLanes(p)
			fiLoadCount(p, lanes, match)
			issues := fiOneDown(p, lanes, c.peak, c.ok, c.fiPeak, c.fiOK)
			pc, up := lanes[0], lanes[1]
			if pc.Lane != "pc-10" || up.Lane != "1/5" || pc.CountedBy != c.by || pc.VHBAs != c.pcVHBAs || pc.Hosts != 2 || up.VHBAs != 1 {
				t.Fatalf("lanes %+v", lanes)
			}
			if pc.Ratio != float64(3*fiVHBAGbps)/64 || pc.DownWhat != "one member" || pc.DownSpeedGbps != c.pcDown || up.DownWhat != "the lane" || up.DownSpeedGbps != c.upDown {
				t.Errorf("down %+v / %+v", pc, up)
			}
			chk := func(name string, got *float64, want float64) {
				if want < 0 {
					if got != nil {
						t.Errorf("%s: %v, want not known", name, *got)
					}
					return
				}
				if got == nil || *got < want-0.001 || *got > want+0.001 {
					t.Errorf("%s: %v, want %v", name, got, want)
				}
			}
			chk("pc one member", pc.DownUtil, c.pcUtil)
			chk("1/5 down", up.DownUtil, c.upUtil)
			if len(issues) != c.issues || (c.issues > 0 && !strings.Contains(issues[0], "one member of pc-10")) {
				t.Errorf("issues %v", issues)
			}
		})
	}
	// The FI's only lane: losing it is not a load question.
	p := &topology.FIPage{Domain: "d", Side: "B", Uplinks: []topology.FIUplink{{Port: "1/1", State: "up", Speed: 32, Switch: "s", SwitchPort: "fc1/1"}},
		VHBAs: []topology.FIVHBA{{WWPN: "x"}}}
	lanes, match := fiLanes(p)
	fiLoadCount(p, lanes, match)
	fiOneDown(p, lanes, []float64{lr(32)}, []bool{true}, lr(32), true)
	if lanes[0].CountedBy != "only" || lanes[0].VHBAs != 1 || lanes[0].Over || !strings.Contains(lanes[0].DownNote, "only uplink") {
		t.Errorf("only lane %+v", lanes[0])
	}
}
