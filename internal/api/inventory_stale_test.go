package api

import (
	"strings"
	"testing"
)

func TestInventoryAgeHolds(t *testing.T) {
	old, fresh := 4*3600.0, 600.0
	f := &freshnessResp{Sources: []SourceAge{
		{Type: "kuparashit", Name: "k", Stale: true, AgeSeconds: &old, Note: "vCenter exports k numbers are 4 h old"},
		{Type: "unisphere", Name: "u1", AgeSeconds: &old, Stale: true, Covers: []string{"0001"}, Label: "Unisphere"},
		{Type: "unisphere", Name: "u2", AgeSeconds: &fresh, Covers: []string{"0002"}, Label: "Unisphere"},
		{Type: "powerflex", Name: "p", AgeSeconds: &fresh, Stale: true, Covers: []string{"pf1"}, Label: "PowerFlex gateway"},
	}}
	a := f.inventoryAge()
	for _, c := range []struct {
		objs []string
		want []string
	}{
		{nil, []string{"vCenter exports"}},
		{[]string{"0001"}, []string{"vCenter exports", "PowerMax 0001"}},
		{[]string{"0002"}, []string{"vCenter exports"}},
		{[]string{"pf1"}, []string{"vCenter exports"}}, // 10 min old: not a removal problem
	} {
		got := a.text(c.objs...)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%v: %q lacks %q", c.objs, got, w)
			}
		}
		if len(c.want) == 1 && strings.Contains(got, "PowerMax") {
			t.Errorf("%v: %q names an array that is current", c.objs, got)
		}
	}
	if (&freshnessResp{}).inventoryAge().text("x") != "" {
		t.Error("nothing stale must give no hold")
	}
	var none *invAge
	if none.text("x") != "" {
		t.Error("nil invAge must give no hold")
	}
}

// One vCenter's export that stopped changing (kuparashit SyncResult.Stale)
// holds every removal answer, naming the vCenter, though the source itself
// answers and is not stale.
func TestInventoryAgeStaleVCenterExport(t *testing.T) {
	fresh := 300.0
	f := &freshnessResp{Sources: []SourceAge{{Type: "kuparashit", Name: "k", AgeSeconds: &fresh}}}
	if got := f.inventoryAge().text("x"); got != "" {
		t.Fatalf("current exports hold: %q", got)
	}
	f.setKupStale(map[string][]string{"k": {"vc-b", "vc-a"}, "other": {"vc-z"}})
	got := f.inventoryAge().text("x")
	if !strings.Contains(got, "vc-a, vc-b") || strings.Contains(got, "vc-z") || !strings.Contains(got, "Check first") {
		t.Errorf("hold %q", got)
	}
}
