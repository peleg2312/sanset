package topology

import (
	"testing"

	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ucs"
)

func TestVSANNameLetter(t *testing.T) {
	for in, want := range map[string]string{
		"VSAN_A_PROD": "A", "FAB-B": "B", "FabricA": "A", "PROD_B": "B", "san-a": "A", "SIDE_B": "B",
		"PROD_10": "", "VSAN0001": "", "BACKUP": "", "DATA": "", "A_TO_B": "", "fab_b_prod": "B",
	} {
		if got := vsanNameLetter(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// TestResolveVSANFabrics: the order of the evidence, and the guards.
func TestResolveVSANFabrics(t *testing.T) {
	login := func(port string, vsan int, w string) mds.Login { return mds.Login{Port: port, VSAN: vsan, WWPN: w} }
	units := []*ucs.Inventory{{VHBAs: []ucs.VHBA{
		{WWPN: "a1", FI: "A"}, {WWPN: "a2", FI: "A"}, {WWPN: "a3", FI: "A"}, {WWPN: "a4", FI: "A"},
		{WWPN: "b1", FI: "B"}, {WWPN: "b2", FI: "B"},
	}}}
	fab := []*mds.Inventory{
		// Both fabrics, no fabric set: UCS decides each VSAN.
		{Switch: "dual", Logins: []mds.Login{login("fc1/1", 10, "a1"), login("fc1/2", 10, "a2"), login("fc2/1", 20, "b1"), login("fc2/2", 20, "b2")}},
		// Fabric A set, one VSAN, its logins all from FI-B (miscabled): stays A.
		{Switch: "oneA", Fabric: "A", Logins: []mds.Login{login("fc1/1", 30, "b1"), login("fc1/2", 30, "b2")}},
		// Fabric A set, two VSANs: 20 is B by UCS, 10 keeps the switch's A (its peers disagree).
		{Switch: "setA", Fabric: "A", Logins: []mds.Login{login("fc1/1", 10, "x1"), login("fc1/2", 20, "b1")}},
		// 4 FI-A and 1 FI-B login in one VSAN: A (one stray vHBA does not flip it).
		{Switch: "stray", Logins: []mds.Login{login("fc1/1", 40, "a1"), login("fc1/2", 40, "a2"), login("fc1/3", 40, "a3"), login("fc1/4", 40, "a4"), login("fc1/5", 40, "b1")}},
		// Names only; then the pair rule.
		{Switch: "named", Logins: []mds.Login{login("fc1/1", 50, "y1"), login("fc1/2", 60, "y2")},
			Hardware: &mds.Hardware{VSANs: []mds.VSAN{{ID: 50, Name: "PROD_FAB_A"}, {ID: 60, Name: "PROD_60"}}}},
		// Config wins over everything.
		{Switch: "cfg", Fabric: "B", Logins: []mds.Login{login("fc1/1", 10, "a1"), login("fc1/2", 20, "b1")}},
	}
	m := resolveVSANFabrics(fab, units, map[string]map[int]string{"cfg": {10: "B", 20: "A"}}, map[string]string{})
	for _, c := range []struct {
		sw       string
		vsan     int
		fab, how string
		label    string
	}{
		{"dual", 10, "A", "ucs", "A+B"}, {"dual", 20, "B", "ucs", "A+B"},
		{"oneA", 30, "A", "switch", "A"},
		{"setA", 10, "A", "switch", "A+B"}, {"setA", 20, "B", "ucs", "A+B"},
		{"stray", 40, "A", "ucs", "A"},
		{"named", 50, "A", "name", "A+B"}, {"named", 60, "B", "pair", "A+B"},
		{"cfg", 10, "B", "config", "A+B"}, {"cfg", 20, "A", "config", "A+B"},
	} {
		got := m.vs[c.sw][c.vsan]
		if got.Fabric != c.fab || got.How != c.how || m.switchLabel(c.sw) != c.label {
			t.Errorf("%s VSAN %d: %q by %q (switch %q), want %q by %q (%q)", c.sw, c.vsan, got.Fabric, got.How, m.switchLabel(c.sw), c.fab, c.how, c.label)
		}
	}
	if f := m.of("oneA", 999); f != "A" {
		t.Errorf("one-fabric switch, unknown VSAN: %q", f)
	}
	if f := m.of("dual", 999); f != "" {
		t.Errorf("two-fabric switch, unknown VSAN: %q, want none", f)
	}
}
