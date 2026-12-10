package topology

import (
	"strings"
	"testing"
)

// A NetApp cluster and a PowerFlex system may share a name: Platform picks one.
func TestLUNWhereArrayPlatform(t *testing.T) {
	for _, c := range []struct {
		plat  string
		want  string
		nargs int
	}{
		{PlatONTAP, "ontap_luns", 3},
		{PlatPowerFlex, "pflex_volumes", 3},
		{PlatPowerMax, "pmax_volumes", 1},
		{"", "l.sys = ?", 4}, // bare name: any platform (and name@site of it)
	} {
		w, args, _, _ := lunWhereOf(LUNFilter{Array: "dc1-01", Platform: c.plat})
		if !strings.Contains(w, c.want) || (c.plat != "" && strings.Contains(w, "l.sys")) {
			t.Errorf("%q: where %s", c.plat, w)
		}
		if got := strings.Count(w, "?"); got != c.nargs || len(args) != c.nargs {
			t.Errorf("%q: %d placeholders, %d args, want %d", c.plat, got, len(args), c.nargs)
		}
	}
}
