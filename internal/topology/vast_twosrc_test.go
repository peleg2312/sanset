package topology

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/vast"
)

// TestVASTSameClusterTwoSources: one VAST cluster reached by two sources (two
// VMS addresses, same GUID) is one cluster: capacity, nodes, views and
// volumes are counted once; the second source only adds what the first lacks.
func TestVASTSameClusterTwoSources(t *testing.T) {
	mk := func(src, cl string, extra bool) *vast.Inventory {
		inv := &vast.Inventory{Name: src, Cluster: cl, GUID: "guid-1", Mapping: "blockmappings",
			Capacity: vast.Capacity{PhysicalBytes: 1 << 40, PhysicalUsedBytes: 1 << 39},
			CNodes:   []vast.Node{{ID: "1", Name: "cn-1", State: "ACTIVE"}},
			Views:    []vast.View{{ID: "3", Path: "/nfs/home", Name: "home"}},
			Volumes:  []vast.Volume{{ID: "1", Name: "v1", NGUID: "d1112233445566778899aabbccddeeff", SizeBytes: 1000}}}
		if extra {
			inv.Volumes = append(inv.Volumes, vast.Volume{ID: "2", Name: "v2", NGUID: "d2000000000000000000000000000002", SizeBytes: 10})
		}
		return inv
	}
	e, err := kuparashit.Parse([]byte(`{"vc":"vc-a","esx":{},"vms":{},"ds":{}}`), "vc-a")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	st, err := Build(context.Background(), path, []*kuparashit.Export{e}, Inputs{VAST: []*vast.Inventory{mk("a-vms1", "vast-dc1", false), mk("b-vms2", "vast-dc1-b", true)}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	count := func(q string) int {
		var n int
		if err := s.db.QueryRowContext(context.Background(), q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for q, want := range map[string]int{
		`SELECT count(*) FROM vast_clusters`: 1,
		`SELECT count(*) FROM vast_nodes`:    1,
		`SELECT count(*) FROM vast_views`:    1,
		`SELECT count(*) FROM vast_volumes`:  2,
	} {
		if got := count(q); got != want {
			t.Errorf("%s = %d, want %d", q, got, want)
		}
	}
	if st.VASTVolumes != 2 {
		t.Errorf("VASTVolumes %d, want 2", st.VASTVolumes)
	}
}
