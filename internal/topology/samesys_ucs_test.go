package topology

import (
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/ucs"
)

func TestQualifyUCSDomains(t *testing.T) {
	inv := func(src, dom string) *ucs.Inventory { return &ucs.Inventory{Source: src, Domain: dom} }
	sites := config.SiteRules{Sites: []config.Site{{Name: "maof"}, {Name: "fn"}}, Sources: map[string]string{"a": "maof", "b": "fn", "c": "fn"}}
	for _, c := range []struct {
		name  string
		in    []*ucs.Inventory
		sites SiteRules
		want  []string
	}{
		{"unique names stay", []*ucs.Inventory{inv("a", "x"), inv("b", "y")}, sites, []string{"x", "y"}},
		{"one Central, many domains", []*ucs.Inventory{inv("a", "x"), inv("a", "y")}, sites, []string{"x", "y"}},
		{"two sites", []*ucs.Inventory{inv("a", "x"), inv("b", "x"), inv("a", "z")}, sites, []string{"x@maof", "x@fn", "z"}},
		{"one site twice: source name", []*ucs.Inventory{inv("b", "x"), inv("c", "x")}, sites, []string{"x@b", "x@c"}},
		{"no sites: source name", []*ucs.Inventory{inv("a", "x"), inv("b", "x")}, nil, []string{"x@a", "x@b"}},
	} {
		out, shared := qualifyUCSDomains(Inputs{UCS: c.in, Sites: c.sites})
		var got []string
		for _, v := range out.UCS {
			got = append(got, v.Domain)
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
		if c.in[0].Domain != "x" && c.in[0].Domain != "y" {
			t.Errorf("%s: input changed", c.name)
		}
		if c.name == "unique names stay" && shared != nil {
			t.Errorf("shared %v", shared)
		}
	}
}
