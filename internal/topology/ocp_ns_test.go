package topology

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/ocp"
)

// The largest namespaces are kept per cluster, so a picked cluster lists its
// own even when another cluster's namespaces are all larger.
func TestOpenShiftLargestNamespacesPerCluster(t *testing.T) {
	big := &ocp.Inventory{Cluster: "ocp-big", Collected: time.Now()}
	for i := 0; i < 12; i++ {
		big.PVs = append(big.PVs, ocp.PV{Name: fmt.Sprintf("b%d", i), Claim: fmt.Sprintf("ns%02d/c", i), Phase: "Bound", SizeBytes: int64(100+i) << 30})
	}
	small := &ocp.Inventory{Cluster: "ocp-small", Collected: time.Now(), PVs: []ocp.PV{{Name: "s1", Claim: "tiny/c", Phase: "Bound", SizeBytes: 1 << 30}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, []*kuparashit.Export{}, Inputs{OpenShift: []*ocp.Inventory{big, small}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sum, err := s.OpenShift(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	per := map[string]int{}
	for i, n := range sum.Namespaces {
		per[n.Cluster]++
		if i > 0 && n.SizeBytes > sum.Namespaces[i-1].SizeBytes {
			t.Errorf("not largest first at %d: %+v", i, sum.Namespaces)
		}
	}
	if per["ocp-big"] != ocpNamespacesPerCluster || per["ocp-small"] != 1 {
		t.Errorf("namespaces per cluster %v, want %d of ocp-big and the 1 of ocp-small", per, ocpNamespacesPerCluster)
	}
}
