package topology

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

func TestHittingSets(t *testing.T) {
	for _, tc := range []struct {
		name    string
		sets    [][]int32
		singles string
		pairs   string
	}{
		{"nothing", nil, "[]", "[]"},
		{"one set: every unit alone", [][]int32{{1, 2}}, "[1 2]", "[]"},
		{"two disjoint lanes: one from each", [][]int32{{1, 2}, {3, 4}}, "[]", "[[1 3] [1 4] [2 3] [2 4]]"},
		{"shared unit is a single, no pair holds it", [][]int32{{1, 5}, {2, 5}}, "[5]", "[[1 2]]"},
		// Lane A over two array ports (directors 7, 8), lane B over two more on the same directors.
		{"two directors serve both fabrics", [][]int32{{1, 7}, {1, 8}, {2, 7}, {2, 8}}, "[]", "[[1 2] [7 8]]"},
		{"three lanes need three units", [][]int32{{1}, {2}, {3}}, "[]", "[]"},
		{"duplicate sets", [][]int32{{1, 2}, {1, 2}, {3}}, "[]", "[[1 3] [2 3]]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, p := hittingSets(tc.sets)
			if s == nil {
				s = []int32{}
			}
			if p == nil {
				p = [][2]int32{}
			}
			if fmt.Sprint(s) != tc.singles || fmt.Sprint(p) != tc.pairs {
				t.Errorf("singles %v pairs %v, want %s %s", s, p, tc.singles, tc.pairs)
			}
			// Every pair really hits every set, and neither unit alone does.
			for _, pr := range p {
				hitsAll := func(x ...int32) bool {
					for _, set := range tc.sets {
						if !slices.ContainsFunc(set, func(e int32) bool { return slices.Contains(x, e) }) {
							return false
						}
					}
					return true
				}
				if !hitsAll(pr[0], pr[1]) || hitsAll(pr[0]) || hitsAll(pr[1]) {
					t.Errorf("pair %v is not a minimal hitting set", pr)
				}
			}
		})
	}
}

// esx1 reaches its PowerMax device over two HBAs (edge switches mds-a2,
// mds-b2) and four array ports on two directors (core switches mds-a1,
// mds-b1): every pair of one unit per fabric cuts it, and so do the two
// directors. vm-pf on PowerFlex is not an FC device.
func TestFailurePairsImpactEstate(t *testing.T) {
	s := impactEstate(t)
	sw, err := s.FailurePairs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	find := func(a, b string) *FailurePair {
		for i, p := range sw.Pairs {
			x, y := p.A.Kind+" "+p.A.Value, p.B.Kind+" "+p.B.Value
			if x == a && y == b || x == b && y == a {
				return &sw.Pairs[i]
			}
		}
		return nil
	}
	if p := find("switch mds-a1", "switch mds-b1"); p == nil || p.VMs != 2 || p.Hosts != 1 || p.TopClusters[0].Cluster != "CL1" {
		t.Errorf("core switches: %+v", p)
	}
	if p := find("director 000120000001/FA-1D", "director 000120000001/FA-2D"); p == nil || p.VMs != 1 || p.SampleVMs[0].Name != "vm-pm" {
		t.Errorf("both directors: %+v", p)
	}
	if p := find("hba ", "switch mds-b1"); p == nil || p.VMs != 2 {
		t.Errorf("one HBA + the other fabric's core switch: %+v", p)
	}
	for _, x := range [][2]string{{"fabric A", "fabric B"}, {"fabric A", "switch mds-b2"}, {"director 000120000001/FA-1D", "switch mds-b1"}} {
		if p := find(x[0], x[1]); p != nil {
			t.Errorf("%v listed: %+v", x, p)
		}
	}
	for _, p := range sw.Pairs {
		if p.A.Kind == "hba" && p.B.Kind == "hba" {
			t.Errorf("HBA pair listed: %+v", p)
		}
		if p.VMs == 0 && p.PVs == 0 {
			t.Errorf("pair cuts nothing: %+v", p)
		}
	}
	if len(sw.Clusters) != 1 || sw.Clusters[0].Cluster != "CL1" || sw.Clusters[0].OneAwayHosts != 0 || sw.Clusters[0].TwoAwayHosts != 1 || sw.Clusters[0].WorstPairVMs != 2 {
		t.Errorf("clusters %+v", sw.Clusters)
	}
	// A pair the sweep lists cuts those VMs in Impact too.
	im, err := s.ImpactMany(context.Background(), []Element{{"switch", "mds-a1"}, {"switch", "mds-b1"}})
	if err != nil || len(im.LoseAccess) != 2 {
		t.Errorf("impact of the pair: %v %+v", err, im)
	}
}

// A host whose fabric B HBA is logged out is one failure away: every unit
// of fabric A it uses is a single point, and no pair holds one of them (the
// two array ports of fabric A are still a pair).
func TestFailurePairsSinglePoint(t *testing.T) {
	s := impactEstateWith(t, func(f []*mds.Inventory) []*mds.Inventory {
		f[3].Logins = nil // mds-b2: esx1's HBA B logs in nowhere
		return f
	})
	sw, err := s.FailurePairs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	c := sw.Clusters[0]
	if c.OneAwayHosts != 1 || c.OneAwayVMs != 2 || len(c.Singles) == 0 {
		t.Fatalf("cluster %+v", c)
	}
	for _, p := range sw.Pairs {
		for _, e := range []PairElem{p.A, p.B} {
			if e.Value == "mds-a1" || e.Value == "mds-a2" || e.Kind == "fabric" || e.Kind == "hba" {
				t.Errorf("pair holds a single point: %+v", p)
			}
		}
	}
}
