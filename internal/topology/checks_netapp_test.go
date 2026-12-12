package topology

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/ontap"
)

// TestNetAppChecks: an FC LIF away from home, and a LUN map whose reporting
// nodes leave out the node its volume moved to.
func TestNetAppChecks(t *testing.T) {
	for _, tc := range []struct {
		name           string
		lifs           []ontap.LIF
		maps           []ontap.LunMap
		ranLIF, ranMap bool
		lif, mp        []string
	}{
		{name: "nothing read: not run"},
		{name: "home and owner fine",
			lifs:   []ontap.LIF{{Cluster: "na1", SVM: "s1", Name: "lif1", WWPN: "20:01:00:a0:98:00:00:01", HomeNode: "n1", Node: "n1"}},
			maps:   []ontap.LunMap{{Cluster: "na1", SVM: "s1", Volume: "v1", LUN: "l1", Igroup: "ig", Nodes: []string{"n1", "n2"}}},
			ranLIF: true, ranMap: true},
		{name: "LIF away, map on the old pair",
			lifs: []ontap.LIF{{Cluster: "na1", SVM: "s1", Name: "lif1", WWPN: "20:01:00:a0:98:00:00:01", HomeNode: "n1", HomePort: "0e", Node: "n2", Port: "0e"}},
			maps: []ontap.LunMap{{Cluster: "na1", SVM: "s1", Volume: "v2", LUN: "l2", Igroup: "ig", Nodes: []string{"n1", "n2"}},
				{Cluster: "na1", SVM: "s1", Volume: "v2", LUN: "l3", Igroup: "ig", Nodes: []string{"n1", "n2"}}},
			ranLIF: true, ranMap: true, lif: []string{"na1/s1/lif1"}, mp: []string{"na1/s1/v2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := Inputs{ONTAP: &ontap.Inventory{LIFs: tc.lifs, LunMaps: tc.maps,
				Volumes: []ontap.Volume{{Cluster: "na1", SVM: "s1", Name: "v1", Node: "n1"}, {Cluster: "na1", SVM: "s1", Name: "v2", Node: "n3"}}}}
			path := filepath.Join(t.TempDir(), "topology.db")
			ctx := context.Background()
			ex := []*kuparashit.Export{{VC: "vc-x", ESX: map[string]kuparashit.Host{"esx1": {Cluster: "CL1"}}}}
			if _, err := Build(ctx, path, ex, in); err != nil {
				t.Fatal(err)
			}
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			res, err := s.CheckResults(ctx)
			if err != nil {
				t.Fatal(err)
			}
			ran := map[string]bool{}
			for _, r := range res {
				ran[r.ID] = r.Ran
			}
			if ran["ontap_lif_not_home"] != tc.ranLIF || ran["ontap_lunmap_not_owner"] != tc.ranMap {
				t.Fatalf("ran %v %v, want %v %v", ran["ontap_lif_not_home"], ran["ontap_lunmap_not_owner"], tc.ranLIF, tc.ranMap)
			}
			for id, want := range map[string][]string{"ontap_lif_not_home": tc.lif, "ontap_lunmap_not_owner": tc.mp} {
				fs, err := s.Findings(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				var got []string
				for _, f := range fs {
					got = append(got, f.Object)
					t.Logf("%s %s: %s %v", id, f.Object, f.Detail, f.Refs)
				}
				if len(got) != len(want) || (len(got) > 0 && got[0] != want[0]) {
					t.Errorf("%s: %v, want %v", id, got, want)
				}
			}
		})
	}
}
