package api

import (
	"fmt"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

func capRowsForSort(n int) *capIndex {
	ix := &capIndex{}
	for i := 0; i < n; i++ {
		u, d := float64(i%97), float64(i%13)
		r := CapRow{Kind: []string{"datastore", "group", "owner", "pool"}[i%4], Platform: "powermax",
			Name: fmt.Sprintf("DS_%03d", i%300), Array: fmt.Sprintf("00%d", i%3), VC: fmt.Sprintf("vc%d", i%2), Used: &u, Size: int64(i%50) * 1000, Count: i % 7}
		if i%5 == 0 {
			r.DaysLeft = &d
		}
		ix.rows = append(ix.rows, r)
	}
	return ix
}

// Paging the capacity search (sorted on pointers since round 5) gives every
// row once, in the same order as one big page, for every sort and a search.
func TestFindCapPagesCoverEveryRowOnce(t *testing.T) {
	ix := capRowsForSort(480)
	for _, q := range []map[string][]string{
		{}, {"sort": {"name"}}, {"sort": {"-size"}}, {"sort": {"holds"}}, {"sort": {"-growth"}}, {"sort": {"array"}}, {"q": {"ds_01"}},
	} {
		all := findCap(ix, q, topology.Page{Limit: 500, Sort: firstOf(q["sort"])})
		var paged []CapRow
		for off := 0; off < all.Total; off += 37 {
			paged = append(paged, findCap(ix, q, topology.Page{Offset: off, Limit: 37, Sort: firstOf(q["sort"])}).Rows...)
		}
		if len(paged) != len(all.Rows) {
			t.Fatalf("%v: %d paged rows, %d in one page", q, len(paged), len(all.Rows))
		}
		for i := range paged {
			a, b := paged[i], all.Rows[i]
			if a.Name != b.Name || a.Kind != b.Kind || a.Array != b.Array || a.VC != b.VC || a.Size != b.Size {
				t.Fatalf("%v: row %d differs: %+v vs %+v", q, i, a, b)
			}
		}
	}
	// sortCap (overview lists) sorts in place, values intact.
	rows := capRowsForSort(50).rows
	sortCap(rows, "-size")
	for i := 1; i < len(rows); i++ {
		if rows[i-1].Size < rows[i].Size {
			t.Fatalf("sortCap -size: %d before %d", rows[i-1].Size, rows[i].Size)
		}
	}
}

func firstOf(v []string) string {
	if len(v) > 0 {
		return v[0]
	}
	return ""
}

// BenchmarkFindCap: the Capacity page's default list over a site-sized index
// (13k rows): 80 ms per request when rows were sorted by value, ~20 ms now.
func BenchmarkFindCap(b *testing.B) {
	ix := capRowsForSort(13000)
	for i := 0; i < b.N; i++ {
		findCap(ix, map[string][]string{}, topology.Page{Limit: 100})
	}
}
