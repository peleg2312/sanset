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

// The fcalias fault is smart-zoning style: roles on the fcalias rows, one
// array port left without a role, two planted fcalias mistakes in "show fcalias".
func TestFaultMDSFCAliasRoles(t *testing.T) {
	e := New(Small, 1)
	if err := e.SetFaults(FaultMDSFCAlias); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(e.MDS(0))
	defer srv.Close()
	col := mdsCollector(t, srv.URL)
	r, err := col.Cycle(context.Background(), time.Now())
	if err != nil || r.Inventory == nil {
		t.Fatalf("err %v", err)
	}
	inv := r.Inventory
	roles, names, none := 0, 0, 0
	for _, z := range inv.Zones {
		roles += len(z.Roles)
		names += len(z.FCAliases)
		none += len(z.Members) - len(z.Roles)
	}
	if roles == 0 || names == 0 || none != 1 {
		t.Errorf("roles %d fcalias names %d members without a role %d (want 1)", roles, names, none)
	}
	if _, ok := inv.FCAliasDB["10/FA_EMPTY"]; !ok || len(inv.FCAliasDB) < 3 {
		t.Errorf("fcalias db %d entries, FA_EMPTY %v", len(inv.FCAliasDB), ok)
	}
}
