package topology

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
)

// The in-memory LUN index must give what the SQL it replaces gives: the
// same LUNs, in the same order, for every text and kind filter and order.
func TestLUNIndexMatchesSQL(t *testing.T) {
	s, _ := buildFixture(t)
	ctx := context.Background()
	filters := []LUNFilter{
		{}, {Q: "naa"}, {Q: "NAA.6"}, {Q: " ds-01 "}, {Q: "%"}, {Q: "_"}, {Q: "nothing-matches"},
		{Kind: "rdm"}, {Kind: "unused"}, {Kind: "stale_rdm"}, {Kind: "datastore", Q: "3"},
	}
	for _, f := range filters {
		if !lunIndexed(f) {
			t.Fatalf("%+v not indexed", f)
		}
		want, err := s.lunKeysSQL(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.LUNKeys(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("keys %+v:\n got %v\nwant %v", f, got, want)
		}
		for _, sort := range []string{"size", "-size", "group", "-group"} {
			col := map[string]string{"size": "l.size_bytes", "group": "l.pm_group"}[strings.TrimPrefix(sort, "-")]
			want, err := s.lunOrderSQL(ctx, f, sort, col)
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.LUNOrder(ctx, f, sort)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, want) {
				t.Errorf("order %s %+v:\n got %v\nwant %v", sort, f, got, want)
			}
		}
	}
	// Filters the index does not hold still go to SQLite.
	for _, f := range []LUNFilter{{Array: "x"}, {Groups: []string{}}, {PFVolume: "a/b"}, {NAA: "n"}, {NAAs: []string{"n"}}, {IDs: []int64{1}}, {Kind: KindOrphan}, {Kind: "anything-new"}, {MinBytes: 1 << 40}, {Q: "x", MinBytes: 1}, {VC: "vc-a"}} {
		if lunIndexed(f) {
			t.Errorf("%+v must not use the index", f)
		}
	}
}

func BenchmarkLUNKeysText(b *testing.B) {
	s, _ := buildFixture(b)
	ctx := context.Background()
	b.Run("index", func(b *testing.B) {
		for range b.N {
			s.LUNKeys(ctx, LUNFilter{Q: "naa"})
		}
	})
	b.Run("sql", func(b *testing.B) {
		for range b.N {
			s.lunKeysSQL(ctx, LUNFilter{Q: "naa"})
		}
	})
}

// TestLUNIndexMatchesSQLSnapshot runs the same comparison on a real snapshot
// (SANSET_LUNIDX_DB=/path/topology.db), with filter texts taken from it.
func TestLUNIndexMatchesSQLSnapshot(t *testing.T) {
	path := os.Getenv("SANSET_LUNIDX_DB")
	if path == "" {
		t.Skip("SANSET_LUNIDX_DB not set")
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	qs := []string{"", " ", "naa", "NAA.6", "%", "_", "\\", "a_b", "Ä", "é", "דב", "0", "00", "sg", "SG_", "ds", "-", "/", " x", "eui", "vol", "lun", "pmax"}
	rows, err := s.db.QueryContext(ctx, "SELECT q FROM luns WHERE id % 15013 = 0")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var q string
		rows.Scan(&q)
		for _, w := range strings.Fields(q) {
			qs = append(qs, strings.ToUpper(w), w[len(w)/2:])
		}
	}
	rows.Close()
	kinds := []string{}
	for k := range lunIndexKinds {
		kinds = append(kinds, k)
	}
	n := 0
	for i, q := range qs {
		ks := kinds
		if i >= 23 { // sampled words: no kind and one other
			ks = []string{"", kinds[i%len(kinds)]}
		}
		for _, k := range ks {
			f := LUNFilter{Q: q, Kind: k}
			want, err := s.lunKeysSQL(ctx, f)
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.LUNKeys(ctx, f)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, want) {
				t.Errorf("keys %+v: got %d want %d", f, len(got), len(want))
			}
			for _, sort := range []string{"size", "-size", "group", "-group"} {
				col := map[string]string{"size": "l.size_bytes", "group": "l.pm_group"}[strings.TrimPrefix(sort, "-")]
				want, err := s.lunOrderSQL(ctx, f, sort, col)
				if err != nil {
					t.Fatal(err)
				}
				got, err := s.LUNOrder(ctx, f, sort)
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(got, want) {
					t.Errorf("order %s %+v: got %d want %d", sort, f, len(got), len(want))
				}
				n++
			}
		}
	}
	t.Logf("%d filter/order combinations compared", n)
}
