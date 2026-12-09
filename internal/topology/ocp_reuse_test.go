package topology

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/ocp"
)

// TestPVLinksBoundLast: a claim deleted and made again keeps its old PV
// Released (reclaim policy Retain) with the same claimRef. PVC fullness keys
// PVLinks by claim, last one wins: the Bound PV must come after the
// Released one, whatever the PV names, or the page shows the old device.
func TestPVLinksBoundLast(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ released, bound string }{
		{"pvc-zzz", "pvc-aaa"}, // the old PV sorts last by name
		{"pvc-aaa", "pvc-zzz"},
	} {
		cl := &ocp.Inventory{Cluster: "ocp-prod", Collected: time.Now(), PVs: []ocp.PV{
			{Name: tc.released, Claim: "billing/db-data", Phase: "Released", PFVolume: "1111111100000001", ONTAPVolume: "old"},
			{Name: tc.bound, Claim: "billing/db-data", Phase: "Bound", ONTAPVolume: "trident_new", Protocol: "block"},
		}}
		// As ReadInventory hands them over: sorted by PV name.
		slices.SortFunc(cl.PVs, func(a, b ocp.PV) int { return strings.Compare(a.Name, b.Name) })
		path := filepath.Join(t.TempDir(), "topology.db")
		if _, err := Build(context.Background(), path, ex, Inputs{OpenShift: []*ocp.Inventory{cl}}); err != nil {
			t.Fatal(err)
		}
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		links, err := s.PVLinks(context.Background())
		s.Close()
		if err != nil {
			t.Fatal(err)
		}
		last := map[string]string{}
		for _, l := range links {
			last[l.Cluster+"/"+l.Claim] = l.ONTAPVolume
		}
		if got := last["ocp-prod/billing/db-data"]; got != "trident_new" {
			t.Errorf("released %s bound %s: claim maps to %q, want the Bound PV's trident_new", tc.released, tc.bound, got)
		}
	}
}
