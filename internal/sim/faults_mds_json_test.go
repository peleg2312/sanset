package sim

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

// TestFaultMDSCiscoJSON: with every answer in Cisco's real key layouts, the
// collector reads the same inventory as with the default fake: the same
// logins (switch 2's cut FLOGI JSON read again as text), the same zones,
// zoneset names and members, ISLs with their VSAN, port-channel members,
// and the temperatures of 9.4 (the unreadable sensor left out).
func TestFaultMDSCiscoJSON(t *testing.T) {
	run := func(fault string) *mds.Inventory {
		e := New(Small, 1)
		if fault != "" {
			if err := e.SetFaults(fault); err != nil {
				t.Fatal(err)
			}
		}
		srv := httptest.NewServer(e.MDS(MDSFLOGICutSwitch))
		defer srv.Close()
		r, err := mdsCollector(t, srv.URL).Cycle(context.Background(), time.Now())
		if err != nil || r.Inventory == nil {
			t.Fatalf("%s: %v", fault, err)
		}
		return r.Inventory
	}
	base, cisco := run(""), run(FaultMDSCiscoJSON)
	if len(base.Logins) == 0 || len(cisco.Logins) != len(base.Logins) {
		t.Errorf("logins %d, want %d", len(cisco.Logins), len(base.Logins))
	}
	sum := func(inv *mds.Inventory) string {
		m, refs := 0, 0
		sets := map[string]bool{}
		for _, z := range inv.Zones {
			m += len(z.Members)
			refs += len(z.Refs)
			sets[z.Zoneset] = true
		}
		return fmt.Sprintf("zones %d members %d zonesets %v", len(inv.Zones), m, sets)
	}
	if b, c := sum(base), sum(cisco); b != c {
		t.Errorf("cisco layout: %s\nwant %s", c, b)
	}
	for _, z := range cisco.Zones {
		if z.Zoneset == "" || z.VSAN == 0 {
			t.Errorf("zone %s: zoneset %q vsan %d", z.Name, z.Zoneset, z.VSAN)
		}
	}
	if len(cisco.ISLs) == 0 || len(cisco.ISLs) != len(base.ISLs) {
		t.Errorf("ISLs %d, want %d", len(cisco.ISLs), len(base.ISLs))
	}
	for _, p := range cisco.ISLs {
		if p.VSAN == 0 {
			t.Errorf("ISL %s without its VSAN", p.Port)
		}
	}
	if fmt.Sprint(cisco.PortChannels) != fmt.Sprint(base.PortChannels) {
		t.Errorf("port-channels %v, want %v", cisco.PortChannels, base.PortChannels)
	}
	if cisco.Hardware != nil {
		if n := len(cisco.Hardware.Temps); n != 1 || cisco.Hardware.Temps[0].Major != 60 {
			t.Errorf("temps %+v", cisco.Hardware.Temps)
		}
	}
	// Optics: 9.4's interface_sfp rows read as JSON.
	e := New(Small, 1)
	e.SetFaults(FaultMDSCiscoJSON)
	var out struct {
		API struct {
			Outputs struct {
				Output struct{ Body any } `json:"output"`
			} `json:"outputs"`
		} `json:"ins_api"`
	}
	json.Unmarshal(mdsAsk(t, e.MDS(0), "cli_show", mds.OpticsCommand), &out)
	if n := len(mds.ParseOptics(out.API.Outputs.Output.Body)); n == 0 {
		t.Error("no optics read from interface_sfp rows")
	}
}
