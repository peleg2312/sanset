package sim

import (
	"context"
	"strings"
	"testing"
	"time"

	"net/http/httptest"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

// TestFaultMDSSite: the site's shape read by the real collector, on every
// release: FI F port-channel (TF) with the vHBAs behind it, no ISL, two VSANs,
// device-alias zones in enhanced mode.
func TestFaultMDSSite(t *testing.T) {
	for _, rel := range []string{"9.4", "8.2"} {
		e := New(Small, 1)
		e.MDSReleases = rel
		if err := e.SetFaults(FaultMDSSite); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(e.MDS(0))
		r, err := mdsCollector(t, srv.URL).Cycle(context.Background(), time.Now())
		srv.Close()
		if err != nil {
			t.Fatalf("%s: cycle: %v", rel, err)
		}
		inv := r.Inventory
		if inv == nil {
			t.Fatalf("%s: no inventory", rel)
		}
		pc := fiPCName(0)
		var fiPC *mds.PortChannel
		for k := range inv.PortChannels {
			if inv.PortChannels[k].Name == pc {
				fiPC = &inv.PortChannels[k]
			}
			if strings.HasPrefix(inv.PortChannels[k].Name, "port-channel") && inv.PortChannels[k].Name != pc && inv.PortChannels[k].Name < "port-channel100" {
				t.Errorf("%s: ISL port-channel %s on a switch with no ISL", rel, inv.PortChannels[k].Name)
			}
		}
		if fiPC == nil || len(fiPC.Members) != fiUplinks {
			t.Fatalf("%s: FI port-channel %s not read: %+v", rel, pc, inv.PortChannels)
		}
		if len(inv.ISLs) != 0 {
			t.Errorf("%s: ISLs %+v", rel, inv.ISLs)
		}
		vhba, fiLogins, onMember := 0, map[int]bool{}, 0
		members := map[string]bool{}
		for _, m := range fiPC.Members {
			members[m.Port] = true
		}
		for _, l := range inv.Logins {
			switch {
			case l.WWPN == strings.ToLower(FIPCWWPN(0, "A")):
				fiLogins[l.VSAN] = true
			case l.Port == pc:
				vhba++
			case members[l.Port]:
				onMember++
			}
		}
		if vhba == 0 || len(fiLogins) != 2 || onMember != 0 {
			t.Errorf("%s: vHBAs on %s %d, FI logins by VSAN %v, logins on members %d", rel, pc, vhba, fiLogins, onMember)
		}
		var pcPort *mds.Port
		for k := range inv.Ports {
			if inv.Ports[k].Name == pc {
				pcPort = &inv.Ports[k]
			}
		}
		if pcPort == nil || !pcPort.Up() {
			t.Errorf("%s: %s not among the ports or down: %+v", rel, pc, pcPort)
		}
		// Fabric A: members by device-alias, every one in the alias database.
		alias := 0
		for _, z := range inv.Zones {
			for _, ref := range z.Refs {
				if ref.Alias == "" || inv.Aliases[ref.Alias] == "" {
					t.Fatalf("%s: zone %s member %+v not resolvable", rel, z.Name, ref)
				}
				alias++
			}
		}
		if alias == 0 {
			t.Errorf("%s: no device-alias member read", rel)
		}
	}
	e := New(Small, 1)
	if err := e.SetFaults(FaultMDSSite); err != nil {
		t.Fatal(err)
	}
	if b := string(mdsAsk(t, e.MDS(0), "cli_show", "show zoneset active")); strings.Contains(b, `"pwwn"`) && !strings.Contains(b, "ntap") {
		t.Error("fabric A zones not by device-alias")
	}
	if cfg := e.runningConfig(0, "mds-a01", "A", 10, nil, 0); !strings.Contains(cfg, "analytics type fc-scsi") || len(mds.AnalyticsPortsFromConfig(cfg)) == 0 {
		t.Error("no analytics in the running config")
	}
	lp := Small.Switches/2 + min(2, AnalyticsSwitches-1, Small.Switches/2-1)
	if !e.mdsSiteEmptyLP(lp) || e.mdsSiteAnalytics(lp, "show analytics query 'select all from fc-scsi.logical_port'", "{x}") != `{ "values": {} }` {
		t.Error("logical_port not emptied")
	}
}
