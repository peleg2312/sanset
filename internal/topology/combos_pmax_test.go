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

// The first server (by name) lacks the device name, size and allocation the
// second reports for the same device: the second fills those gaps.
func TestPowerMaxTwoServersFillGaps(t *testing.T) {
	arr := "000120000001"
	naa := "naa.60000970000120000001533030303031"
	alloc := int64(5 << 20)
	a := &unisphere.Inventory{Source: "a-old", Arrays: []unisphere.ArrayInventory{{Array: arr, Volumes: []unisphere.Volume{{ID: "00031", NAA: naa}}}}}
	b := &unisphere.Inventory{Source: "b-new", Arrays: []unisphere.ArrayInventory{{Array: arr, Volumes: []unisphere.Volume{{ID: "00031", Name: "ds01", NAA: naa, SizeBytes: 1 << 30, AllocBytes: &alloc}}}}}
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{PowerMax: []*unisphere.Inventory{a, b}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var name *string
	var size int64
	var al *int64
	var n int
	if err := s.db.QueryRow("SELECT count(*), max(name), max(size_bytes), max(alloc_bytes) FROM pmax_volumes WHERE array=?", arr).Scan(&n, &name, &size, &al); err != nil {
		t.Fatal(err)
	}
	if n != 1 || name == nil || size != 1<<30 || al == nil {
		t.Errorf("rows %d name %v size %d alloc %v: the second server did not fill the gaps", n, name, size, al)
	}
}

// TestPowerMaxTwoServersFillNAA: the first server lists the device without an
// NAA (older Unisphere), the second has it: the device takes the NAA and
// links to the LUN the ESXi host reports.
func TestPowerMaxTwoServersFillNAA(t *testing.T) {
	arr := "000120000001"
	hex := "60000970000120000001533030303031"
	a := &unisphere.Inventory{Source: "a-old", Arrays: []unisphere.ArrayInventory{{Array: arr, Volumes: []unisphere.Volume{{ID: "00031"}}}}}
	b := &unisphere.Inventory{Source: "b-new", Arrays: []unisphere.ArrayInventory{{Array: arr, Volumes: []unisphere.Volume{{ID: "00031", NAA: "naa." + hex}}}}}
	e, err := kuparashit.Parse([]byte(`{"vc":"vc-a","esx":{"esx1":{"pwwns":["20:00:00:25:b5:00:00:01"],"luns":["naa.`+hex+`"],"cluster":"CL"}},"vms":{},"ds":{}}`), "vc-a")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, []*kuparashit.Export{e}, Inputs{PowerMax: []*unisphere.Inventory{a, b}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var naa *string
	var lun *int64
	if err := s.db.QueryRow("SELECT naa, lun_id FROM pmax_volumes WHERE array=?", arr).Scan(&naa, &lun); err != nil {
		t.Fatal(err)
	}
	if naa == nil || lun == nil {
		t.Errorf("naa %v lun %v: the second server's NAA was not taken", naa, lun)
	}
}
