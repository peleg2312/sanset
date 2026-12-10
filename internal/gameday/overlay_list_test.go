package gameday

import (
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// A list of VMs (a datastore's or LUN's VMs) must show the game's VM as slow
// as its own page does, and leave the other VMs alone (the datastore page
// showed the device at 20 ms and every VM on it at 1 ms).
func TestOverlayVMList(t *testing.T) {
	start := time.Unix(1_000_000, 0)
	o := &Overlay{Start: start, Rules: FillRules(vmSlow(22, 14), map[string]string{"vm": "na-sql-01", "vc": "vc1"})}
	pt := func() [][2]float64 { return [][2]float64{{float64(start.Unix() + 60), 1}} }
	list := []metrics.Series{
		{Labels: map[string]string{"vc": "vc1", "vm": "na-sql-01"}, Points: pt()},
		{Labels: map[string]string{"vc": "vc1", "vm": "na-sql-02"}, Points: pt()},
		{Labels: map[string]string{"vc": "vc2", "vm": "na-sql-01"}, Points: pt()}, // same name, other vCenter
	}
	got := o.Apply(`max by (vc, vm) (avg_over_time(sanset_vm_write_latency_ms{vm=~"na-sql-01|na-sql-02"}[15m]))`, list, start, start, time.Minute)
	if got[0].Points[0][1] != 22 || got[1].Points[0][1] != 1 || got[2].Points[0][1] != 1 {
		t.Fatalf("list: only vc1/na-sql-01 slows: %v", got)
	}
	one := []metrics.Series{{Points: pt()}}
	if g := o.Apply(`max(avg_over_time(sanset_vm_write_latency_ms{vm="na-sql-01"}[15m]))`, one, start, start, time.Minute); g[0].Points[0][1] != 22 {
		t.Fatalf("its own page: %v", g)
	}
	if g := o.Apply(`max(avg_over_time(sanset_vm_write_latency_ms{vm="na-sql-02"}[15m]))`, one, start, start, time.Minute); g[0].Points[0][1] != 1 {
		t.Fatalf("another VM's page: %v", g)
	}
}
