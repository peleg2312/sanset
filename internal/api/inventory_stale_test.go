package api

import (
	"github.com/peleg2312/sanset/internal/config"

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
		{nil, []string{"vCenter export k"}},
		{[]string{"0001"}, []string{"vCenter export k", "PowerMax 0001"}},
		{[]string{"0002"}, []string{"vCenter export k"}},
		{[]string{"pf1"}, []string{"vCenter export k"}}, // 10 min old: not a removal problem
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
	if !strings.Contains(got, "vc-a") || !strings.Contains(got, "vc-b") || strings.Contains(got, "vc-z") || !strings.Contains(got, "Check first") {
		t.Errorf("hold %q", got)
	}
}

// Gilad 2026-12-10: the LUN page's removal panel ran to ~40 lines of "source
// not current". One short sentence, at most 3 names per kind, no error text;
// an OpenShift cluster never read is left to the topology's own unread hold.
func TestInventoryAgeShort(t *testing.T) {
	old := 5 * 3600.0
	var srcs []SourceAge
	for _, n := range []string{"ocp-1", "ocp-2", "ocp-3", "ocp-4", "ocp-5"} {
		srcs = append(srcs, SourceAge{Type: "openshift", Name: n, Stale: true, AgeSeconds: &old, Reason: strings.Repeat("long error text ", 20)})
	}
	srcs = append(srcs, SourceAge{Type: "openshift", Name: "ocp-never", Stale: true, Note: "OpenShift ocp-never has never answered (401 ...)"})
	got := (&freshnessResp{Sources: srcs}).inventoryAge().text()
	if strings.Count(got, "OpenShift") != 1 || !strings.Contains(got, "ocp-1, 5 h old") || !strings.Contains(got, "and 2 more") ||
		strings.Contains(got, "ocp-4") || strings.Contains(got, "ocp-never") || strings.Contains(got, "long error") || len(got) > 200 {
		t.Errorf("hold %q (%d chars)", got, len(got))
	}
}

// A paused vcenter source's VMs are not in the topology: removal says check first.
func TestInventoryAgePausedVCenter(t *testing.T) {
	a := (&freshnessResp{}).inventoryAge()
	a.addPaused([]config.Source{{Name: "vc-a", Type: config.TypeVCenter, Disabled: true}, {Name: "vc-b", Type: config.TypeVCenter}})
	if got := a.text("x"); !strings.Contains(got, "vc-a, paused") || strings.Contains(got, "vc-b") {
		t.Fatalf("text = %q, want vc-a paused only", got)
	}
}
