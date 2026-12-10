package topology

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

func TestOverlappingArrayTakesFreshestServer(t *testing.T) {
	now := time.Now()
	arr := func(devs ...string) []unisphere.ArrayInventory {
		a := unisphere.ArrayInventory{Array: "000120000001"}
		for _, d := range devs {
			a.Volumes = append(a.Volumes, unisphere.Volume{ID: d, NAA: "naa.6000097000012000000153" + d})
		}
		return []unisphere.ArrayInventory{a}
	}
	for _, tc := range []struct {
		name         string
		aAt, bAt     time.Duration // age of server a / b file
		want         int
		wantStaleMin int
	}{
		{"b fresher, a stale", 72 * time.Hour, time.Minute, 1, 1},
		{"a fresher", time.Minute, 72 * time.Hour, 2, 1},
		{"both fresh: merged, a first", time.Minute, time.Minute, 2, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := Inputs{At: now, PowerMax: []*unisphere.Inventory{
				{Source: "a", Collected: now.Add(-tc.aAt), Arrays: arr("0A", "0B")},
				{Source: "b", Collected: now.Add(-tc.bAt), Arrays: arr("0A")},
			}, PowerFlex: []*powerflex.Inventory{{Name: "pf1", SystemID: "x"}}}
			p := filepath.Join(t.TempDir(), "t.db")
			if _, err := Build(t.Context(), p, nil, in); err != nil {
				t.Fatal(err)
			}
			s, err := Open(p)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			var n, stale int
			s.db.QueryRow("SELECT count(*) FROM pmax_volumes").Scan(&n)
			s.db.QueryRow("SELECT count(*) FROM issues WHERE kind='inventory_stale'").Scan(&stale)
			if n != tc.want {
				t.Errorf("devices %d, want %d", n, tc.want)
			}
			if stale != tc.wantStaleMin {
				t.Errorf("stale issues %d, want %d", stale, tc.wantStaleMin)
			}
		})
	}
}
