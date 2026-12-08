package api

import (
	"fmt"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/analysis"
	"github.com/peleg2312/sanset/internal/topology"
)

// Five hosts on one storage group, three VMs each; esx4's VMs are slow. A
// host with one VM on the group is left out (one slow guest is not a slow host).
func TestHostPeerGroups(t *testing.T) {
	b := analysis.NewAttrBuilder()
	lat := map[string]float64{}
	for h := 0; h < 5; h++ {
		for v := 0; v < 3; v++ {
			k := fmt.Sprintf("vc/vm%d-%d", h, v)
			id := b.Item(k)
			b.Add(id, topology.AttrHost, fmt.Sprintf("vc/esx%d", h))
			b.Add(id, topology.AttrSG, "000197900123/SG_A")
			lat[k] = 1 + 0.1*float64(v)
			if h == 4 {
				lat[k] = 8 + float64(v)
			}
		}
	}
	lone := b.Item("vc/lone")
	b.Add(lone, topology.AttrHost, "vc/esx9")
	b.Add(lone, topology.AttrSG, "000197900123/SG_A")
	lat["vc/lone"] = 40
	ix := b.Build()
	gs := hostPeerGroups(ix, lat, nil)
	if len(gs) != 1 || len(gs[0].Members) != 5 {
		t.Fatalf("groups: %+v", gs)
	}
	rows := hostOutliers(analysis.FindOutliers(gs, hostRule()))
	if len(rows) != 1 || rows[0].Member != "vc/esx4" || rows[0].N != 3 || rows[0].Value != 9 {
		t.Fatalf("outliers: %+v", rows)
	}
	if !strings.Contains(rows[0].What, "storage group SG_A on PowerMax 0") || rows[0].Link != "/hosts/vc/esx4" {
		t.Errorf("row: %+v", rows[0])
	}
	if gs := hostPeerGroups(ix, lat, map[string]bool{"sg|000197900123/SG_B": true}); len(gs) != 0 {
		t.Errorf("only another group: %+v", gs)
	}
}

func TestSharedOf(t *testing.T) {
	b := analysis.NewAttrBuilder()
	var slow []string
	for i := 0; i < 50; i++ {
		k := fmt.Sprint("vc/vm", i)
		id := b.Item(k)
		dir := "FA-2D"
		if i < 6 {
			dir = "FA-1D"
			slow = append(slow, k)
		}
		b.Add(id, topology.AttrDirector, "000197900123 "+dir)
	}
	r := sharedOf(b.Build(), slow)
	if len(r.Shared) != 1 || r.Shared[0].Name != "FA-1D on PowerMax 000197900123" || r.Shared[0].Text != "100% of slow VMs use director FA-1D on PowerMax 000197900123; 12% of all VMs do" {
		t.Fatalf("%+v", r.Shared)
	}
	if !strings.HasPrefix(r.Verdict, "Most slow VMs share director FA-1D") {
		t.Errorf("verdict: %s", r.Verdict)
	}
	if r := sharedOf(b.Build(), slow[:2]); r.Verdict != "" {
		t.Errorf("two slow VMs: %q", r.Verdict)
	}
}
