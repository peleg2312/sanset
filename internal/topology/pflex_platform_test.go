package topology

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

// A PowerFlex volume that kuparashit lists as bare hex (naa.<hex>) is
// PowerFlex: the platform label follows the volume link, not the eui. prefix.
func TestPlatformFollowsPowerFlexLink(t *testing.T) {
	s2 := pfBareEstate(t)
	var plat string
	if err := s2.db.QueryRowContext(context.Background(), `SELECT `+mpPlatform+` FROM luns l JOIN pflex_volumes f ON f.lun_id = l.id`).Scan(&plat); err != nil {
		t.Fatal(err)
	}
	if plat != "PowerFlex" || !strings.HasPrefix(plat, "P") {
		t.Fatalf("platform %q, want PowerFlex", plat)
	}
	var n int
	s2.db.QueryRowContext(context.Background(), `SELECT count(*) FROM vm_paths WHERE wwpn <> ''`).Scan(&n)
	if n != 0 {
		t.Errorf("%d HBA path rows for an IP-attached PowerFlex device", n)
	}
}

func TestSDSStateRemovePendingIsBad(t *testing.T) {
	for _, st := range []string{"RemovePending", "Removing"} {
		if !powerflex.SDSStateBad(st) {
			t.Errorf("%s not bad", st)
		}
	}
	if powerflex.SDSStateBad("Normal") {
		t.Error("Normal bad")
	}
}

func pfBareEstate(t *testing.T) *Snapshot {
	t.Helper()
	const dev = "7b2f7c3a3fa1e00f4a1b3c2d00000006"
	ex := []*kuparashit.Export{{VC: "vc-x",
		ESX: map[string]kuparashit.Host{"esx1": {LUNs: []string{dev}}},
		DS:  map[string]kuparashit.Datastore{"ds-pf": {NAA: dev}},
		VMs: map[string]kuparashit.VM{"vm-pf": {Hostname: "esx1", Datastore: "ds-pf"}}}}
	pf := &powerflex.Inventory{Name: "pf", SystemID: "7b2f7c3a3fa1e00f", System: "pflex-01",
		PDs:     []powerflex.ProtectionDomain{{ID: "pd1", Name: "PD1", State: "Active"}},
		Pools:   []powerflex.Pool{{ID: "p1", Name: "SP1", PDID: "pd1"}},
		Volumes: []powerflex.Volume{{ID: "4a1b3c2d00000006", Name: "v6", PoolID: "p1"}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{PowerFlex: []*powerflex.Inventory{pf}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// A PowerFlex volume linked to a device named naa.<hex> (not eui.) is still PowerFlex.
func TestPlatformNaaLinkedPowerFlex(t *testing.T) {
	s := pfBareEstate(t)
	ctx := context.Background()
	if _, err := s.db.ExecContext(ctx, `UPDATE luns SET naa = 'naa.' || substr(naa, 5) WHERE naa LIKE 'eui.%'`); err != nil {
		t.Skip(err)
	}
	var plat string
	if err := s.db.QueryRowContext(ctx, `SELECT `+mpPlatform+` FROM luns l JOIN pflex_volumes f ON f.lun_id = l.id`).Scan(&plat); err != nil {
		t.Fatal(err)
	}
	if plat != "PowerFlex" {
		t.Fatalf("platform %q", plat)
	}
}
