package api

import (
	"fmt"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

func TestImpactPage(t *testing.T) {
	im := &topology.Impact{}
	for i := 0; i < 120; i++ {
		im.LoseRedundancy = append(im.LoseRedundancy, topology.ImpactVM{Name: fmt.Sprintf("vm%03d", i), Cluster: []string{"CL-A", "CL-B", "CL-C"}[i%3]})
	}
	im.LoseAccess = []topology.ImpactVM{{Name: "lonely", Cluster: "CL-C"}}

	p := impactPage(im, "", "", 0, 100, 50)
	cl := p["Clusters"].([]ImpactCluster)
	if len(cl) != 3 || cl[0].Cluster != "CL-C" || cl[0].LoseAccess != 1 || cl[1].LoseRedundancy != 40 {
		t.Errorf("clusters %+v", cl)
	}
	if r := p["LoseRedundancy"].([]topology.ImpactVM); len(r) != 20 || r[0].Name != "vm100" {
		t.Errorf("page 3: %d rows", len(r))
	}
	p = impactPage(im, "CL-B", "", 0, 0, 50)
	if p["LoseRedundancyTotal"] != 40 || p["LoseAccessTotal"] != 0 || p["LoseRedundancyCount"] != 120 {
		t.Errorf("cluster filter %v %v %v", p["LoseRedundancyTotal"], p["LoseAccessTotal"], p["LoseRedundancyCount"])
	}
	if r := impactPage(im, "", "", 0, 999, 50)["LoseRedundancy"].([]topology.ImpactVM); len(r) != 0 {
		t.Error("offset past the end")
	}
}

// "Hosts affected" counts the hosts of every VM that loses access, not only
// of the first page; same host name in two vCenters is two hosts.
func TestImpactPageHostsAllPages(t *testing.T) {
	im := &topology.Impact{}
	for i := 0; i < 500; i++ {
		im.LoseAccess = append(im.LoseAccess, topology.ImpactVM{VC: "vc1", Name: fmt.Sprintf("vm%03d", i), Host: fmt.Sprintf("esx%02d", i/10), Cluster: "CL"})
	}
	im.LoseAccess = append(im.LoseAccess, topology.ImpactVM{VC: "vc2", Name: "x", Host: "esx00", Cluster: "CL"})
	p := impactPage(im, "", "", 0, 0, 50)
	if p["LoseAccessHosts"] != 51 {
		t.Errorf("hosts %v, want 51 (50 in vc1 + esx00 in vc2)", p["LoseAccessHosts"])
	}
	if p["LoseAccessHostNames"] != nil && len(p["LoseAccessHostNames"].([]string)) != 0 {
		t.Errorf("names only for 3 hosts or fewer: %v", p["LoseAccessHostNames"])
	}
	im.LoseAccess = im.LoseAccess[:15] // esx00, esx01
	p = impactPage(im, "", "", 0, 0, 5)
	if p["LoseAccessHosts"] != 2 || fmt.Sprint(p["LoseAccessHostNames"]) != "[esx00 esx01]" {
		t.Errorf("hosts %v %v", p["LoseAccessHosts"], p["LoseAccessHostNames"])
	}
}

// Hosts that already had a path down are counted once each and named vc/host.
func TestAlreadyDown(t *testing.T) {
	lose := []topology.ImpactVM{{VC: "vc1", Host: "esx1", Name: "a"}, {VC: "vc1", Host: "esx1", Name: "b"}, {VC: "vc2", Host: "esx1", Name: "c"}, {VC: "vc1", Host: "esx2", Name: "d"}}
	deg := map[[2]string]bool{{"vc1", "esx1"}: true, {"vc2", "esx9"}: true}
	n, refs := alreadyDown(lose, deg)
	if n != 1 || fmt.Sprint(refs) != "[vc1/esx1]" {
		t.Errorf("already down %d %v", n, refs)
	}
	if n, refs := alreadyDown(nil, deg); n != 0 || refs != nil {
		t.Errorf("none: %d %v", n, refs)
	}
}

// Cluster names repeat across vCenters ("Cluster01" in each): a fabric's
// impact lists them apart, and picking one shows only its VMs.
func TestImpactPageSameClusterNameTwoVCenters(t *testing.T) {
	im := &topology.Impact{LoseAccess: []topology.ImpactVM{
		{VC: "vc1", Name: "a", Cluster: "Cluster01"}, {VC: "vc1", Name: "b", Cluster: "Cluster01"},
		{VC: "vc2", Name: "c", Cluster: "Cluster01"},
	}}
	cases := []struct {
		name, cluster, vc string
		total             int
	}{
		{"all", "", "", 3},
		{"name in any vCenter (old links)", "Cluster01", "", 3},
		{"vc1's", "Cluster01", "vc1", 2},
		{"vc2's", "Cluster01", "vc2", 1},
		{"other vCenter", "Cluster01", "vc3", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := impactPage(im, c.cluster, c.vc, 0, 0, 50)
			if p["LoseAccessTotal"] != c.total {
				t.Errorf("total %v, want %d", p["LoseAccessTotal"], c.total)
			}
			cl := p["Clusters"].([]ImpactCluster)
			if len(cl) != 2 || cl[0] != (ImpactCluster{VC: "vc1", Cluster: "Cluster01", LoseAccess: 2}) || cl[1] != (ImpactCluster{VC: "vc2", Cluster: "Cluster01", LoseAccess: 1}) {
				t.Errorf("clusters %+v", cl)
			}
		})
	}
}

// The stale-data note reaches the Impact answer (the UI turns "Safe" into "Check first" on it).
func TestImpactPageCarriesStaleNote(t *testing.T) {
	im := &topology.Impact{Target: "switch mds-a1", StaleSwitches: []string{"mds-a2"}, StaleNote: "Switch mds-a2 old", CheckFirst: true}
	out := impactPage(im, "", "", 0, 0, 50)
	if out["CheckFirst"] != true || out["StaleNote"] != "Switch mds-a2 old" || len(out["StaleSwitches"].([]string)) != 1 {
		t.Errorf("%v", out)
	}
}
