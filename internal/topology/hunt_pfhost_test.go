package topology

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

// A host that takes only PowerFlex volumes (SDC over IP) has no FC HBA by design: it must not be a
// crit "fewer than two HBAs" finding.
func TestSingleHBACheckSkipsIPOnlyHost(t *testing.T) {
	const eui = "eui.7b2f7c3a3fa1e00f4a1b3c2d00000006"
	ex := []*kuparashit.Export{{VC: "vc-x",
		ESX: map[string]kuparashit.Host{"esx1": {LUNs: []string{eui}, Cluster: "CL1"}}}}
	pf := &powerflex.Inventory{Name: "pf", SystemID: "7b2f7c3a3fa1e00f", System: "pf",
		Volumes: []powerflex.Volume{{ID: "4a1b3c2d00000006", Name: "v6", AllSDCs: true}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{PowerFlex: []*powerflex.Inventory{pf}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	fs, err := s.Findings(context.Background(), "host_single_hba")
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != 0 {
		t.Fatalf("PowerFlex-only host flagged: %+v", fs)
	}
}
