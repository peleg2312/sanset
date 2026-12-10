package metrics

import "testing"

func TestPFSameNameQuery(t *testing.T) {
	SetPFShared(map[string][2]string{"pf-a": {"pflex-01", "pflex-01@maof"}, "pf-b": {"pflex-01", "pflex-01@fn"}})
	defer SetPFShared(nil)
	for _, c := range []struct{ in, want string }{
		{`max by (system, volume) (sanset_powerflex_volume_write_iops)`, `max by (system, volume, instance) (sanset_powerflex_volume_write_iops)`},
		{`max by (instance, system) (sanset_powerflex_x)`, `max by (instance, system) (sanset_powerflex_x)`},
		{`max(sanset_powerflex_x{system="pflex-01@fn"})`, `max(sanset_powerflex_x{system="pflex-01",instance="pf-b"})`},
		{`max(sanset_powerflex_x{system=~"pflex-01@fn|other"})`, `max(sanset_powerflex_x{system=~"pflex-01|other"})`},
		{`max(sanset_powerflex_x{system="pflex-02"})`, `max(sanset_powerflex_x{system="pflex-02"})`},
		{`sum by (system) (node_x)`, `sum by (system) (node_x)`},
	} {
		if got := pfSiteQuery(c.in); got != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.in, got, c.want)
		}
	}
	ser := []Series{{Labels: map[string]string{"system": "pflex-01", "instance": "pf-b"}}, {Labels: map[string]string{"system": "pflex-02", "instance": "pf-c"}},
		{Labels: map[string]string{"system": "pflex-01", "instance": "pf-a"}}}
	qualifyPFSeries(ser)
	if ser[0].Labels["system"] != "pflex-01@fn" || ser[1].Labels["system"] != "pflex-02" || ser[2].Labels["system"] != "pflex-01@maof" {
		t.Errorf("series: %v", ser)
	}
	SetPFShared(nil)
	if got := pfSiteQuery(`max by (system) (sanset_powerflex_x)`); got != `max by (system) (sanset_powerflex_x)` {
		t.Errorf("no shared names must leave queries alone: %s", got)
	}
}
