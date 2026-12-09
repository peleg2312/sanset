package ucs

import (
	"fmt"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/metrics"
)

// The shrink guard counts each domain on its own: a domain that really lost
// its vHBAs is believed after three reads even while the other domains read
// fine every time, and its problems carry the source (the Central), not the
// domain, so the Sources page row of the Central shows them.
func TestCentralGuardPerDomain(t *testing.T) {
	c, _ := New(sourceMode(t, "https://central", "central"), nil)
	dom := func(name string, n int) *Inventory {
		inv := &Inventory{Domain: name, Source: c.src.Name}
		for i := range n {
			inv.VHBAs = append(inv.VHBAs, VHBA{WWPN: fmt.Sprintf("20:00:00:25:b5:%s:00:%02x", name[1:], i), FI: "A"})
		}
		return inv
	}
	col := NewCollector(c, t.TempDir())
	col.guardRead([]*Inventory{dom("d1", 4), dom("d2", 4), dom("d3", 4)})
	for i, want := range []int{4, 4, 0} {
		got := col.guardRead([]*Inventory{dom("d1", 0), dom("d2", 4), dom("d3", 4)})
		if n := len(got[0].VHBAs); got[0].Domain != "d1" || n != want {
			t.Fatalf("read %d: d1 serves %d vHBAs, want %d", i+1, n, want)
		}
	}
	found := false
	for _, n := range metrics.Self.ListMetricNames() {
		if strings.HasPrefix(n, "sanset_source_problems_total") && strings.Contains(n, `source="ucs"`) {
			if strings.Contains(n, `instance="d1"`) {
				t.Errorf("problem labelled with the domain, not the source: %s", n)
			}
			if strings.Contains(n, `instance="`+c.src.Name+`"`) && strings.Contains(n, "shrink_kept_last_good") {
				found = true
			}
		}
	}
	if !found {
		t.Error("no shrink_kept_last_good problem for the source")
	}
}
