package topology

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// TestBuildSameVCOtherCase: two export files naming one vCenter in different
// case ("VC-A", "vc-a") are one vCenter, not two with every host doubled.
func TestBuildSameVCOtherCase(t *testing.T) {
	const naa = "naa.60000970000120000001533030304101"
	mk := func(file, vc string) *kuparashit.Export {
		return &kuparashit.Export{VC: vc, File: file, Hash: file,
			ESX: map[string]kuparashit.Host{"esx1": {PWWNs: []string{"20:00:00:25:b5:00:00:01"}, LUNs: []string{naa}, VC: vc}},
			VMs: map[string]kuparashit.VM{"vm1": {Hostname: "esx1", Datastore: "DS"}},
			DS:  map[string]kuparashit.Datastore{"DS": {NAA: naa, Size: 1 << 40}}}
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	st, err := Build(context.Background(), path, []*kuparashit.Export{mk("/x/a.json", "VC-A"), mk("/x/b.json", "vc-a")}, Inputs{})
	if err != nil {
		t.Fatal(err)
	}
	if st.VCenters != 1 || st.Hosts != 1 || st.VMs != 1 {
		t.Errorf("vcenters %d hosts %d vms %d, want 1 1 1", st.VCenters, st.Hosts, st.VMs)
	}
}
