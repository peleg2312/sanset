package topology

import (
	"context"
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
	for _, f := range []LUNFilter{{Array: "x"}, {Groups: []string{}}, {PFVolume: "a/b"}, {NAA: "n"}, {NAAs: []string{"n"}}, {IDs: []int64{1}}, {Kind: KindOrphan}, {Kind: "anything-new"}, {MinBytes: 1 << 40}, {Q: "x", MinBytes: 1}} {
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
