package api

import "testing"

// With a site picked, the stale notes cover that site's objects only: a source whose objects are all
// elsewhere drops out, one that covers both keeps its own.
func TestFreshnessAtSite(t *testing.T) {
	names := map[string]string{"A1": "one", "A2": "two", "vc1": "one", "vc2": "two", "sw-two": "two"}
	f := &freshnessResp{
		StaleCount: 4,
		Sources: []SourceAge{
			{Type: "unisphere", Name: "u1", Stale: true, Covers: []string{"A1"}},
			{Type: "unisphere", Name: "u2", Stale: true, Covers: []string{"A2"}},
			{Type: "unisphere", Name: "u3", Stale: true, Covers: []string{"A1", "A2"}},
			{Type: "mds", Name: "sw-two", Stale: true, Covers: []string{"sw-two"}},
			{Type: "aria", Name: "aria", Covers: []string{"vc1", "vc2"}, LateVCs: map[string]float64{"vc2": 900}},
			{Type: "powerflex", Name: "never", Stale: false},
		},
		Arrays: map[string]string{"A1": "u1", "A2": "u2"},
		Aria:   map[string]string{"vc1": "aria", "vc2": "aria"},
	}
	g := f.atSite("one", names)
	var got []string
	for _, s := range g.Sources {
		got = append(got, s.Name)
	}
	if want := "u1 u3 aria never"; join(got) != want {
		t.Fatalf("sources %v, want %s", got, want)
	}
	if g.StaleCount != 2 || len(g.Arrays) != 1 || len(g.Aria) != 1 {
		t.Errorf("count %d arrays %v aria %v", g.StaleCount, g.Arrays, g.Aria)
	}
	if c := g.Sources[1].Covers; len(c) != 1 || c[0] != "A1" {
		t.Errorf("u3 covers %v", c)
	}
	if len(g.Sources[2].LateVCs) != 0 {
		t.Errorf("late vCenters of another site stay: %v", g.Sources[2].LateVCs)
	}
	if len(f.Sources[2].Covers) != 2 || len(f.Arrays) != 2 {
		t.Error("the cached answer was changed")
	}
	if f.atSite("", names) != f {
		t.Error("no site must give the same answer")
	}
}

func join(s []string) string {
	o := ""
	for i, x := range s {
		if i > 0 {
			o += " "
		}
		o += x
	}
	return o
}
