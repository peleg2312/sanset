package api

import (
	"fmt"
	"testing"
)

// On a bad day thousands of VMs are slow on hundreds of hosts: /api/estate
// sends the biggest causes, every cause a listed VM points to, and totals.
func TestEstateCut(t *testing.T) {
	e := &Estate{}
	for i := range 20 {
		e.Causes = append(e.Causes, Cause{Key: fmt.Sprint("group:", i), Kind: "group", Count: 50})
	}
	for i := range 1000 {
		e.Causes = append(e.Causes, Cause{Key: fmt.Sprint("host:", i), Kind: "host", Count: 2})
	}
	for i := range estateGroupsMax + 10 {
		e.Groups = append(e.Groups, GroupHealth{Name: fmt.Sprint(i)})
	}
	e.Slow = []SlowVM{{Name: "a", Cause: "host:999"}, {Name: "b", Cause: "group:3"}}

	out := e.cut()
	if len(out.Causes) != estateCausesMax+1 {
		t.Fatalf("%d causes sent, want %d plus the one a slow VM points to", len(out.Causes), estateCausesMax)
	}
	if last := out.Causes[len(out.Causes)-1]; last.Key != "host:999" {
		t.Errorf("cause of a listed slow VM left out: last sent %s", last.Key)
	}
	if out.CausesTotal != 1020 || out.HostSideHosts != 1000 || out.HostSideVMs != 2000 {
		t.Errorf("totals: causes %d, host side %d hosts %d VMs", out.CausesTotal, out.HostSideHosts, out.HostSideVMs)
	}
	if len(out.Groups) != estateGroupsMax || out.GroupsTotal != estateGroupsMax+10 {
		t.Errorf("groups: %d sent of %d", len(out.Groups), out.GroupsTotal)
	}
	if len(e.Causes) != 1020 || len(e.Groups) != estateGroupsMax+10 || e.CausesTotal != 0 {
		t.Error("cut changed the cached estate (the LUN list's slow filter reads every group)")
	}

	small := (&Estate{Causes: []Cause{{Key: "host:x", Kind: "host", Count: 3}}}).cut()
	if len(small.Causes) != 1 || small.CausesTotal != 1 || small.HostSideVMs != 3 {
		t.Errorf("small estate: %+v", small)
	}
}

func TestCutITL(t *testing.T) {
	for _, n := range []int{0, 5, flowLUNsMax, flowLUNsMax + 1, 20000} {
		out := cutITL(make([]ITLRow, n))
		rows := out["Rows"].([]ITLRow)
		if len(rows) != min(n, flowLUNsMax) || out["Total"] != n || out["Truncated"] != (n > flowLUNsMax) {
			t.Errorf("%d rows: sent %d, total %v, truncated %v", n, len(rows), out["Total"], out["Truncated"])
		}
	}
}
