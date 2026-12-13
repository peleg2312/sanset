package api

import (
	"slices"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/gameday"
)

// whereGameLayers: the game layers a player reading SANset's verdict place
// (Verdict.Where) would pick (gameday.Layers' words).
var whereGameLayers = map[string][]string{
	whereFront: {"array-port"}, whereCPU: {"backend"}, whereCache: {"backend"}, whereBack: {"backend"},
	whereLimit: {"array"}, whereWorkload: {"array"}, whereArray: {"array", "backend"}, whereRepl: {"backend", "array"},
}

// A player who follows SANset's verdict on a NetApp game must not lose the
// place points: the place of the game's cause is the case's Where or one
// of its AcceptWhere.
func TestNetAppCaseWhereMatchesVerdict(t *testing.T) {
	for _, sc := range gameday.All() {
		if !slices.Contains(sc.Platforms, "netapp") || !strings.HasPrefix(sc.Cause, "na-") {
			continue
		}
		want := whereGameLayers[whereOf(sc.Cause)]
		ok := slices.ContainsFunc(want, func(l string) bool { return l == sc.Where || slices.Contains(sc.AcceptWhere, l) })
		if !ok {
			t.Errorf("%s: cause %s sits in %s (game layers %v), case takes %s %v", sc.ID, sc.Cause, whereOf(sc.Cause), want, sc.Where, sc.AcceptWhere)
		}
	}
}
