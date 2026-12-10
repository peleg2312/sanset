package sim

import (
	"fmt"
	"strings"
	"testing"
)

// Sites zone an HBA to several ports of an array: 2 to 4 PowerMax FE ports on
// different directors, and 4 FC LIFs (2 per node of the HA pair) of each
// ONTAP cluster the host's LUNs are on.
func TestZonesHoldSeveralTargets(t *testing.T) {
	for name, sc := range map[string]Scale{"small": Small, "full": Full} {
		e := New(sc, 1)
		seen := map[int]int{}
		for _, h := range e.Hosts {
			tt, n := e.FEZone(h)
			if n < 2 || n > 4 || tt+n > len(e.FEPorts[h.Array])/2 {
				t.Fatalf("%s: host %s zoned to %d ports from %d of %d", name, h.Name, n, tt, len(e.FEPorts[h.Array])/2)
			}
			seen[n]++
		}
		if name == "full" && (seen[2] == 0 || seen[3] == 0 || seen[4] == 0) {
			t.Errorf("full: ports per HBA %v, want a mix of 2, 3 and 4", seen)
		}
		for f := 0; f < 2; f++ {
			fab := []string{"A", "B"}[f]
			zones := zonesByName(e, fab)
			for _, h := range e.Hosts {
				short := strings.SplitN(h.Name, ".", 2)[0]
				_, n := e.FEZone(h)
				z := fmt.Sprintf("z_%s_hba%d", short, f)
				if got := strings.Count(zones[z], "pmax"); got != n {
					t.Fatalf("%s %s: zone %s has %d array ports, want %d", name, fab, z, got, n)
				}
				if e.NetAppHosts[h.Name] {
					cl := e.NetAppClusterIdx(h.Cluster)
					if len(cl) == 0 {
						t.Fatalf("%s: NetApp host %s has no ONTAP cluster", name, h.Name)
					}
					if got := strings.Count(zones[z+"_ntap"], "ntap"); got != LIFsPerFabric*len(cl) {
						t.Errorf("%s %s: %s has %d LIFs, want %d (4 per cluster, %d clusters)", name, fab, z+"_ntap", got, LIFsPerFabric*len(cl), len(cl))
					}
				}
			}
		}
	}
}

// zonesByName is the text of every zone of a fabric's active zoneset by name.
func zonesByName(e *Estate, fabric string) map[string]string {
	zs := e.zoneset(fabric, 10).(map[string]any)["TABLE_zoneset"].(map[string]any)["ROW_zoneset"].(map[string]any)["TABLE_zone"].(map[string]any)["ROW_zone"].([]any)
	out := make(map[string]string, len(zs))
	for _, z := range zs {
		m := z.(map[string]any)
		out[m["zone_name"].(string)] = fmt.Sprint(m["TABLE_zone_member"])
	}
	return out
}

// An ONTAP cluster's LIFs: 2 per node of the HA pair, on different ports, with
// distinct WWPNs across clusters and fabrics.
func TestLIFsOnBothNodes(t *testing.T) {
	e := New(Full, 1)
	seen := map[string]bool{}
	for c := 0; c < e.Scale.ONTAPClusters; c++ {
		for f := 0; f < 2; f++ {
			perNode := map[string]map[string]bool{}
			for k := 0; k < LIFsPerFabric; k++ {
				w := NetAppLIF(c, f, k)
				if seen[w] {
					t.Fatalf("LIF WWPN %s of cluster %d fabric %d twice", w, c, f)
				}
				seen[w] = true
				_, node, port := NetAppLIFName(c, f, k)
				if perNode[node] == nil {
					perNode[node] = map[string]bool{}
				}
				perNode[node][port] = true
			}
			if len(perNode) != 2 {
				t.Fatalf("cluster %d fabric %d: LIFs on %d nodes, want 2", c, f, len(perNode))
			}
			for node, ports := range perNode {
				if len(ports) != 2 {
					t.Errorf("%s: LIFs on %d ports, want 2", node, len(ports))
				}
			}
		}
	}
}

// The multipath records list one path per HBA and zoned target: 2 x ports for
// PowerMax, 2 x 4 for NetApp.
func TestMultipathPathsMatchZoning(t *testing.T) {
	m := kupMultipath([]string{"naa.60000970000120000001533030303031", "naa.600a098038304b733030313530303030", "eui.00"}, "", 6, 8)
	if len(m) != 2 || len(m["naa.60000970000120000001533030303031"].PathStates) != 6 || len(m["naa.600a098038304b733030313530303030"].PathStates) != 8 {
		t.Errorf("records %+v", m)
	}
	d := kupMultipath([]string{"naa.60000970000120000001533030303031"}, "mp_paths_down", 8, 8)["naa.60000970000120000001533030303031"]
	dead := 0
	for _, s := range d.PathStates {
		if s == "dead" {
			dead++
		}
	}
	if len(d.PathStates) != 8 || dead != 2 {
		t.Errorf("mp_paths_down: %v", d.PathStates)
	}
}
