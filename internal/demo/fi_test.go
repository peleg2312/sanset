package demo

import (
	"strings"
	"testing"
)

// Every FI has its uplinks' speed, port-channel, pinning and MDS login, and
// the four FI diagnosis cases are planted at site scale, each on its own FI.
func TestFIDemo(t *testing.T) {
	e := Build(Full)
	logins := map[string]string{}
	for _, inv := range e.Inputs.Fabric {
		for _, l := range inv.Logins {
			logins[l.WWPN] = inv.Switch + " " + l.Port
		}
	}
	for _, inv := range e.Inputs.UCS {
		if !inv.Circuits || len(inv.PortChannels) != 2 {
			t.Fatalf("%s: circuits %t, port-channels %+v", inv.Domain, inv.Circuits, inv.PortChannels)
		}
		for _, u := range inv.Uplinks {
			if u.MaxSpeed != 32 || u.WWPN == "" || u.PortChannel == "" || (u.State == "up") != (u.Speed == 32) {
				t.Fatalf("%s uplink %+v", inv.Domain, u)
			}
			if u.State == "up" && !strings.Contains(logins[u.WWPN], "port-channel") {
				t.Errorf("%s %s %s: logged in at %q", inv.Domain, u.FI, u.Port, logins[u.WWPN])
			}
		}
		for _, v := range inv.VHBAs {
			if v.Pinned != map[string]string{"A": "pc-10", "B": "pc-20"}[v.FI] {
				t.Fatalf("%s vHBA %+v", inv.Domain, v)
			}
		}
	}
	got := map[string]string{}
	for _, sc := range e.Scenarios {
		if strings.HasPrefix(sc.Cause, "fi-") {
			got[sc.Cause] = sc.VM
		}
	}
	for _, c := range []string{"fi-uplink-down", "fi-uplink-busy", "fi-port-errors", "fi-fault"} {
		if got[c] != "app-"+c {
			t.Errorf("%s: VM %q", c, got[c])
		}
	}
	down := 0
	for _, fi := range e.FIs {
		down += len(fi.Ports) - fi.up()
	}
	if down != 2 {
		t.Errorf("%d uplinks down, want 2", down)
	}
}
