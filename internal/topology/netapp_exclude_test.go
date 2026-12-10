package topology

import (
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/ontap"
)

func TestWithoutExcluded(t *testing.T) {
	e := &kuparashit.Export{VC: "vc",
		ESX: map[string]kuparashit.Host{"h1": {LUNs: []string{"naa.a", "naa.x"}, MP: make([]kuparashit.PathInfo, 2)}},
		VMs: map[string]kuparashit.VM{"vm1": {Datastore: "ds-x", Datastores: []string{"ds-x", "ds-a"}, NAAs: []string{"naa.x", "naa.a"}}},
		DS:  map[string]kuparashit.Datastore{"ds-x": {NAA: "naa.x"}, "ds-a": {NAA: "naa.a"}, "ds-mix": {NAA: "naa.x", Extents: []string{"naa.x", "naa.a"}}},
	}
	in := Inputs{ONTAP: &ontap.Inventory{Excluded: []ontap.ExcludedLUN{{Cluster: "c", SVM: "s", NAA: "naa.x"}}}}
	got := withoutExcluded([]*kuparashit.Export{e}, in)[0]
	h := got.ESX["h1"]
	if len(h.LUNs) != 1 || h.LUNs[0] != "naa.a" || len(h.MP) != 1 {
		t.Errorf("host %+v", h)
	}
	if _, ok := got.DS["ds-x"]; ok || len(got.DS) != 2 {
		t.Errorf("ds %v", got.DS)
	}
	v := got.VMs["vm1"]
	if v.Datastore != "" || len(v.Datastores) != 1 || len(v.NAAs) != 1 || v.NAAs[0] != "naa.a" {
		t.Errorf("vm %+v", v)
	}
	if len(e.ESX["h1"].LUNs) != 2 || len(e.DS) != 3 || len(e.VMs["vm1"].NAAs) != 2 {
		t.Error("input export changed")
	}
	if withoutExcluded([]*kuparashit.Export{e}, Inputs{})[0] != e {
		t.Error("nothing excluded: not the same export")
	}
}
