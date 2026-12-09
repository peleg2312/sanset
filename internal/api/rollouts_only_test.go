package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/badchange"
)

// An id that matches nothing must answer "Rollouts":[] (the page reads
// Rollouts.length), never null.
func TestRolloutsOnlyNeverNull(t *testing.T) {
	res := &rolloutsResp{Rollouts: []badchange.Rollout{{ID: "a"}, {ID: "b"}}}
	for _, tc := range []struct {
		name, id string
		want     int
	}{
		{"match", "a", 1},
		{"no match", "zzz", 0},
		{"empty id list", "", 0},
	} {
		out := rolloutsOnly(res, tc.id)
		if len(out.Rollouts) != tc.want {
			t.Errorf("%s: %d rollouts, want %d", tc.name, len(out.Rollouts), tc.want)
		}
		b, _ := json.Marshal(out)
		if strings.Contains(string(b), `"Rollouts":null`) {
			t.Errorf("%s: Rollouts is null in %s", tc.name, b)
		}
	}
}
