package gameday

import (
	"slices"
	"testing"
)

// Every case says what it teaches and which technologies it works through,
// and every technology is one the case list knows.
func TestTeaches(t *testing.T) {
	for _, sc := range All() {
		if sc.Teaches == "" || len(sc.Techs) == 0 {
			t.Errorf("%s: no teaches or techs (teaches.go)", sc.ID)
		}
		for _, x := range sc.Techs {
			if !slices.Contains(TechOrder, x) {
				t.Errorf("%s: tech %q not in TechOrder", sc.ID, x)
			}
		}
	}
	for id := range teaches {
		if _, ok := Get(id); !ok {
			t.Errorf("teaches.go names %q, no such case", id)
		}
	}
}
