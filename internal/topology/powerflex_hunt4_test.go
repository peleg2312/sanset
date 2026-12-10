package topology

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

// A bare-hex device id (no eui.) links to its volume; an NVMe host with no
// osType makes the delete check "check_first", not "in_use" and not ESXi.
func TestPowerFlexBareHexAndNVMeUnknownOS(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	const bare = "naa.4a1b3c2d000000057b2f7c3a3fa1e00f"
	for _, e := range ex {
		if h, ok := e.ESX["esx-a1"]; ok {
			h.LUNs = append(h.LUNs, bare) // as NormNAA writes a bare id
			e.ESX["esx-a1"] = h
		}
	}
	pf := &powerflex.Inventory{Name: "pflex-dc1", SystemID: "7b2f7c3a3fa1e00f", System: "pflex-dc1",
		Pools:   []powerflex.Pool{{ID: "p1", Name: "SP"}},
		SDCs:    []powerflex.SDC{{ID: "n1", Name: "nvme-host", HostType: "NVMeHost"}},
		Volumes: []powerflex.Volume{{ID: "4a1b3c2d00000005", Name: "v5", PoolID: "p1", SizeInKb: 1024, SDCs: []string{"n1"}}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	st, err := Build(context.Background(), path, ex, Inputs{PowerFlex: []*powerflex.Inventory{pf}})
	if err != nil {
		t.Fatal(err)
	}
	if st.PFMatched != 1 {
		t.Fatalf("bare hex device not linked: %+v", st)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d, err := s.LUN(context.Background(), "eui."+bare[4:]) // stored in its eui. form (canonPFDevices)
	if err != nil || d.PowerFlex == nil || d.PowerFlex.Name != "v5" {
		t.Fatalf("%v %+v", err, d)
	}
	if d.Delete.Verdict != "check_first" {
		t.Errorf("verdict %s (%s)", d.Delete.Verdict, d.Delete.Reason)
	}
	if len(d.PowerFlex.NonVMware()) != 0 || len(d.PowerFlex.UnknownOS()) != 1 {
		t.Errorf("non-vmware %v unknown %v", d.PowerFlex.NonVMware(), d.PowerFlex.UnknownOS())
	}
}

func TestPowerFlexNodeStateDown(t *testing.T) {
	for state, want := range map[string]bool{"Normal": false, "": false, "Active": false, "Online": false, "SomethingNew": false,
		"Disconnected": true, "Failed": true, "Error": true, "NodeDown": true} {
		if got := (pfSDS{state: state}).down(); got != want {
			t.Errorf("state %q: down=%v want %v", state, got, want)
		}
	}
	if !(pfSDS{conn: "Disconnected"}).down() {
		t.Error("disconnected mdm connection is down")
	}
	if powerflex.SDSStateKnown("SomethingNew") || !powerflex.SDSStateKnown("Normal") {
		t.Error("known states")
	}
}
