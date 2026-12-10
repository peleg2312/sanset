package sim

import (
	"context"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"
)

// Zones made only of fcalias members, which the zoneset does not expand,
// give the same zoned pWWNs as plain pwwn zones ("show fcalias" resolves them).
func TestFaultMDSFCAlias(t *testing.T) {
	read := func(fault string) []string {
		e := New(Small, 1)
		if fault != "" {
			if err := e.SetFaults(fault); err != nil {
				t.Fatal(err)
			}
		}
		srv := httptest.NewServer(e.MDS(0))
		defer srv.Close()
		col := mdsCollector(t, srv.URL)
		r, err := col.Cycle(context.Background(), time.Now())
		if err != nil || r.Inventory == nil || !r.Inventory.ZonesRead {
			t.Fatalf("%s: err %v inventory %v", fault, err, r.Inventory != nil)
		}
		var out []string
		for _, z := range r.Inventory.Zones {
			out = append(out, z.Name+"="+strings.Join(z.Members, ","))
		}
		sort.Strings(out)
		return out
	}
	want, got := read(""), read(FaultMDSFCAlias)
	if len(want) == 0 || strings.Join(got, ";") != strings.Join(want, ";") {
		t.Errorf("fcalias zones %d %v\nwant %d %v", len(got), got[:min(3, len(got))], len(want), want[:min(3, len(want))])
	}
}
