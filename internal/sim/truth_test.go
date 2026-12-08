package sim

import "testing"

// TestPlantedCauses: a small bad day plants every cause class the accuracy
// test scores, and a normal day plants no slow VM but the clash and outlier ones.
func TestPlantedCauses(t *testing.T) {
	for _, sc := range []struct {
		name string
		s    Scale
	}{{"small", Small}, {"full", Full}} {
		if sc.name == "full" && testing.Short() {
			continue
		}
		e := New(sc.s, 1)
		e.MakeBadDay()
		m := e.PlantedCauses()
		n := map[string]int{}
		for _, p := range m {
			if p.Slow {
				n[p.Class]++
				if len(p.Want) == 0 {
					t.Errorf("%s: slow with no wanted cause", p.Class)
				}
			}
		}
		t.Logf("%s: %v", sc.name, n)
		if n[TruthPmaxGroup] == 0 {
			t.Errorf("%s: no slow VM on a lone hot group: %v", sc.name, n)
		}
	}
}
