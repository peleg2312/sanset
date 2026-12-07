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

	p := impactPage(im, "", 0, 100, 50)
	cl := p["Clusters"].([]ImpactCluster)
	if len(cl) != 3 || cl[0].Cluster != "CL-C" || cl[0].LoseAccess != 1 || cl[1].LoseRedundancy != 40 {
		t.Errorf("clusters %+v", cl)
	}
	if r := p["LoseRedundancy"].([]topology.ImpactVM); len(r) != 20 || r[0].Name != "vm100" {
		t.Errorf("page 3: %d rows", len(r))
	}
	p = impactPage(im, "CL-B", 0, 0, 50)
	if p["LoseRedundancyTotal"] != 40 || p["LoseAccessTotal"] != 0 || p["LoseRedundancyCount"] != 120 {
		t.Errorf("cluster filter %v %v %v", p["LoseRedundancyTotal"], p["LoseAccessTotal"], p["LoseRedundancyCount"])
	}
	if r := impactPage(im, "", 0, 999, 50)["LoseRedundancy"].([]topology.ImpactVM); len(r) != 0 {
		t.Error("offset past the end")
	}
}
