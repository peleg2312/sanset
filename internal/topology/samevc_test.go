package topology

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// Two export files naming one vCenter failed the whole build on
// vcenters.name UNIQUE. They are read as one, first file winning a name.
func TestBuildSameVCTwoFiles(t *testing.T) {
	const naa = "naa.60000970000120000001533030304101"
	mk := func(file, host, vm string) *kuparashit.Export {
		return &kuparashit.Export{VC: "vc-a", File: file, Hash: file,
			ESX: map[string]kuparashit.Host{host: {PWWNs: []string{"20:00:00:25:b5:00:00:0" + host[len(host)-1:]}, LUNs: []string{naa}, VC: "vc-a"}},
			VMs: map[string]kuparashit.VM{vm: {Hostname: host, Datastore: "DS"}},
			DS:  map[string]kuparashit.Datastore{"DS": {NAA: naa, Size: 1 << 40}}}
	}
	for _, tc := range []struct {
		name         string
		ex           []*kuparashit.Export
		hosts, vms   int
		vcs, joinIss int
	}{
		{"one file", []*kuparashit.Export{mk("/x/a.json", "esx1", "vm1")}, 1, 1, 1, 0},
		{"split per datacenter", []*kuparashit.Export{mk("/x/b.json", "esx2", "vm2"), mk("/x/a.json", "esx1", "vm1")}, 2, 2, 1, 1},
		{"copy of the same file", []*kuparashit.Export{mk("/x/a.json", "esx1", "vm1"), mk("/x/a (1).json", "esx1", "vm1")}, 1, 1, 1, 1},
		{"plus an unread file", []*kuparashit.Export{mk("/x/a.json", "esx1", "vm1"), {VC: "vc-a", File: "/x/c.json", Unread: true}}, 1, 1, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "topology.db")
			st, err := Build(context.Background(), path, tc.ex, Inputs{})
			if err != nil {
				t.Fatal(err)
			}
			if st.Hosts != tc.hosts || st.VMs != tc.vms || st.VCenters != tc.vcs {
				t.Fatalf("hosts %d vms %d vcs %d, want %d %d %d", st.Hosts, st.VMs, st.VCenters, tc.hosts, tc.vms, tc.vcs)
			}
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			iss, _, err := s.IssuesOf(context.Background(), 100, "vcenter_split_export")
			if err != nil {
				t.Fatal(err)
			}
			if n := len(iss); n != tc.joinIss {
				t.Fatalf("split issues %d, want %d", n, tc.joinIss)
			}
		})
	}
	// The loader's copies are not changed.
	a := mk("/x/a.json", "esx1", "vm1")
	mergeSameVC([]*kuparashit.Export{a, mk("/x/b.json", "esx2", "vm2")})
	if len(a.ESX) != 1 || len(a.Problems) != 0 {
		t.Fatal("merge changed its input")
	}
}
