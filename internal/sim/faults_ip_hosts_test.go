package sim

import (
	"fmt"
	"strings"
	"testing"
)

// ip-hosts: one cluster is masked through PG_ISCSI (Ethernet ports, no FC
// port of the array's list) and has iscsi igroups on NetApp; the others
// stay as they were. Off: nothing changes.
func TestIPHostsFault(t *testing.T) {
	sc := Small
	sc.Hosts = 96 // a NetApp cluster is one in ten
	clean := New(sc, 1)
	if clean.ipCluster() != "" || strings.Contains(fmt.Sprint(clean.buildMasking()), "PG_ISCSI") || strings.Contains(harvestBody(t, clean, 0), `protocol="iscsi"`) {
		t.Fatal("ip-hosts leaks into a clean estate")
	}
	e := New(sc, 1)
	if err := e.SetFaults(FaultIPHosts); err != nil {
		t.Fatal(err)
	}
	cl := e.ipCluster()
	if cl == "" {
		t.Skip("estate has one cluster")
	}
	masks := e.buildMasking()
	iscsi, fc := 0, 0
	for _, m := range masks {
		for _, v := range m.views {
			if v.(map[string]any)["port_group_id"] == "PG_ISCSI" {
				if !strings.HasSuffix(v.(map[string]any)["host_group_id"].(string), cl) {
					t.Errorf("view %v of another cluster is iSCSI", v)
				}
				iscsi++
			} else {
				fc++
			}
		}
	}
	if iscsi == 0 || fc == 0 {
		t.Errorf("views: %d iSCSI, %d FC", iscsi, fc)
	}
	if b := harvestBody(t, e, 0); !strings.Contains(b, `protocol="iscsi"`) || !strings.Contains(b, "iqn.1998-01.com.vmware:") {
		t.Errorf("ntap-01 lists no iscsi igroup with an IQN")
	}
}
