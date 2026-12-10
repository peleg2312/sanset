package sim

import (
	"testing"
	"time"
)

// The combo mode plants its groups and rows, and its truth names slow VMs
// for the causes and fast ones for the warning array.
func TestComboFault(t *testing.T) {
	e := New(Full, 1)
	if err := e.SetFaults(FaultCombo); err != nil {
		t.Fatal(err)
	}
	p := e.combo()
	if p == nil || p.xcopySG == "" || p.drivesSG == "" {
		t.Fatalf("plan %+v", p)
	}
	now := time.Now()
	if v := e.comboRow(p.xcopyA, "FEDirector", "FA-1D", now, map[string]any{})["QueueDepthUtilization"].(float64); v < 88 {
		t.Errorf("fe queue %v", v)
	}
	if v := e.comboRow(p.drivesA, "BEDirector", "DN-1C", now, map[string]any{})["PercentBusy"].(float64); v < 86 {
		t.Errorf("be busy %v", v)
	}
	if _, ok := e.comboRow(p.warnA+1, "BEDirector", "DN-1C", now, map[string]any{})["PercentBusy"]; ok && p.warnA+1 != p.drivesA {
		t.Error("another array's BE row changed")
	}
	n := map[string]int{}
	rows := e.ComboTruth(20, 200)
	for _, r := range rows {
		switch {
		case r.Cause != "":
			n[r.Cause]++
		case r.Healthy:
			n["healthy"]++
		}
	}
	t.Logf("%d rows: %v; plan %+v", len(rows), n, *p)
	for _, c := range []string{"pmax-xcopy", "pmax-drives", "clean"} {
		if n[c] == 0 {
			t.Errorf("no %s VMs in the truth", c)
		}
	}
}
