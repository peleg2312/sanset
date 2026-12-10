package topology

import (
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

func TestQualifyPFSystems(t *testing.T) {
	inv := func(src, sys string) *powerflex.Inventory { return &powerflex.Inventory{Name: src, System: sys} }
	sites := config.SiteRules{Sites: []config.Site{{Name: "maof"}, {Name: "fn"}}, Sources: map[string]string{"a": "maof", "b": "fn", "c": "fn", "d": "fn"}}
	for _, c := range []struct {
		name  string
		in    []*powerflex.Inventory
		sites SiteRules
		want  []string
	}{
		{"unique names stay", []*powerflex.Inventory{inv("a", "x"), inv("b", "y")}, sites, []string{"x", "y"}},
		{"two sites", []*powerflex.Inventory{inv("a", "x"), inv("b", "x"), inv("d", "z")}, sites, []string{"x@maof", "x@fn", "z"}},
		{"one site twice: source name", []*powerflex.Inventory{inv("b", "x"), inv("c", "x")}, sites, []string{"x@b", "x@c"}},
		{"no sites: source name", []*powerflex.Inventory{inv("a", "x"), inv("b", "x")}, nil, []string{"x@a", "x@b"}},
	} {
		in := Inputs{PowerFlex: c.in, Sites: c.sites}
		out, shared := qualifyPFSystems(in)
		var got []string
		for _, v := range out.PowerFlex {
			got = append(got, v.System)
		}
		if len(got) != len(c.want) {
			t.Fatalf("%s: %v", c.name, got)
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s: %v, want %v", c.name, got, c.want)
				break
			}
		}
		if c.in[0].System != c.want[0] && c.in[0].System != "x" {
			t.Errorf("%s: input changed", c.name)
		}
		if len(shared) != len(PFSharedNames(shared)) {
			t.Errorf("%s: shared %v", c.name, shared)
		}
	}
}
