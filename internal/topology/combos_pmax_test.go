package topology

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// One array seen by two Unisphere servers (local, and a remote one that
// reaches it through SRDF with a masking read but no port list). The extra
// server must not blank what the main one has: its port group rows carry no
// WWPN, and whichever server sorted first used to win (INSERT OR IGNORE).
func TestPowerMaxTwoServersMaskingKeepsPortWWPN(t *testing.T) {
	arr := "000120000001"
	mask := func() *unisphere.Masking {
		return &unisphere.Masking{
			Views:      []unisphere.MaskingView{{ID: "MV1", SG: "SG1", PG: "PG1", IG: "IG1"}},
			PortGroups: []unisphere.PortGroup{{ID: "PG1", Ports: []string{"FA-1D:4"}}},
			Initiators: []unisphere.InitiatorGroup{{ID: "IG1", WWPNs: []string{"20:00:00:25:b5:0a:00:01"}}},
		}
	}
	vols := []unisphere.Volume{{ID: "00031", NAA: "naa.60000970000120000001533030303031", SizeBytes: 1 << 30, SGs: []string{"SG1"}}}
	main := &unisphere.Inventory{Source: "zz-local", Arrays: []unisphere.ArrayInventory{{Array: arr, Volumes: vols,
		Ports: []unisphere.Port{{ID: "FA-1D:4", WWPN: "50:00:09:73:00:00:90:00"}}, Masking: mask()}}}
	extra := &unisphere.Inventory{Source: "aa-remote", Arrays: []unisphere.ArrayInventory{{Array: arr, Volumes: vols, Masking: mask()}}}
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{PowerMax: []*unisphere.Inventory{main, extra}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n int
	if err := s.db.QueryRow("SELECT count(*) FROM pmax_pg_ports WHERE array=? AND pg='PG1' AND wwpn IS NOT NULL", arr).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("port group port lost its WWPN: %d rows with a WWPN, want 1", n)
	}
}
