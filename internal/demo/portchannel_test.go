package demo

import (
	"context"
	"fmt"
	"math"
	"testing"
	"time"
)

// Member ports must not collide with login ports, and the uneven channel is planted.
func TestPCMembers(t *testing.T) {
	for _, sc := range []Scale{{VCenters: 1, Hosts: 32, VMs: 200}, Full} {
		e := Build(sc)
		seen := map[string]bool{}
		for _, p := range e.Ports {
			k := p.Switch + "/" + p.Port
			if seen[k] {
				t.Fatalf("port %s twice", k)
			}
			seen[k] = true
		}
		if e.PCUneven[0] == "" || e.PCUneven[0] == e.ISLCase[0] {
			t.Errorf("uneven port-channel %v (ISL case %v)", e.PCUneven, e.ISLCase)
		}
		n := 0
		for _, inv := range e.Inputs.Fabric {
			for _, pc := range inv.PortChannels {
				if pc.Name == "port-channel1" || pc.Name == "port-channel2" { // the ISL pair; the FI port-channels are fi.go's
					n += len(pc.Members)
				}
			}
		}
		if n != len(e.islPair)*2*pcMembers {
			t.Errorf("%d members on %d switches", n, len(e.MDS))
		}
	}
}

// A port-channel's counters are the sum of its members' (as NX-OS reports
// them) and its busy % is that sum over the members that are up times 32G
// (UX audit F128: port-channel118 showed one member's bytes at the bundle's busy).
func TestPCSumOfMembers(t *testing.T) {
	e := Build(Scale{VCenters: 1, Hosts: 64, VMs: 400})
	m := &Metrics{E: e, Now: func() time.Time { return time.Unix(1_800_000_000, 0) }}
	at := m.Now()
	val := func(metric, sw, port string) float64 {
		ser, _ := m.QueryRange(context.Background(), metric+`{instance="`+sw+`",port="`+port+`"}`, at.Add(-5*time.Minute), at, 5*time.Minute)
		if len(ser) != 1 || len(ser[0].Points) == 0 {
			t.Fatalf("%s %s %s: %d series", metric, sw, port, len(ser))
		}
		return ser[0].Points[len(ser[0].Points)-1][1]
	}
	checked := 0
	for _, inv := range e.Inputs.Fabric {
		for _, pc := range inv.PortChannels {
			up := 0
			var tx, rx float64
			for _, mb := range pc.Members {
				tx += val("sanset_mds_port_tx_bytes_per_second", inv.Switch, mb.Port)
				rx += val("sanset_mds_port_rx_bytes_per_second", inv.Switch, mb.Port)
				if mb.State == "up" {
					up++
				}
			}
			ptx := val("sanset_mds_port_tx_bytes_per_second", inv.Switch, pc.Name)
			prx := val("sanset_mds_port_rx_bytes_per_second", inv.Switch, pc.Name)
			util := val("sanset_mds_port_utilization_ratio", inv.Switch, pc.Name)
			if math.Abs(ptx-tx) > 1e-3*tx+1 || math.Abs(prx-rx) > 1e-3*rx+1 {
				t.Errorf("%s %s: Tx %.0f Rx %.0f, members' sum %.0f %.0f", inv.Switch, pc.Name, ptx, prx, tx, rx)
			}
			if want := tx / (float64(up) * 3.2e9); math.Abs(util-want) > 1e-3 {
				t.Errorf("%s %s: busy %.3f, want %.3f (%d members up)", inv.Switch, pc.Name, util, want, up)
			}
			for _, p := range inv.Ports {
				if p.Name == pc.Name && p.Speed != fmt.Sprintf("%dG", 32*up) {
					t.Errorf("%s %s: speed %s with %d members up", inv.Switch, pc.Name, p.Speed, up)
				}
			}
			checked++
		}
	}
	if checked < 4 {
		t.Fatalf("%d port-channels checked", checked)
	}
}
