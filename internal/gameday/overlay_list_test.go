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

// A rule with labels and no Query applies to a query rolled into one series
// (max(...), sum(...)) when the query's own matchers select the rule's object
// (the LUN latency chart, the storage group page), folds into a max over
// members that hold it, and leaves every other object alone.
func TestOverlayAggregateByMatchers(t *testing.T) {
	start := time.Unix(1_000_000, 0)
	o := &Overlay{Start: start, Rules: []Rule{
		{Metric: "lun_avg_write_latency", Labels: map[string]string{"cluster": "c1", "volume": "v1", "lun": "l1"}, Value: 21},
		{Metric: "sanset_powermax_storage_group_write_response_time", Labels: map[string]string{"array": "000120000003", "id": "SG_CL-003"}, Value: 9},
	}}
	one := func() []metrics.Series {
		return []metrics.Series{{Points: [][2]float64{{float64(start.Unix() + 60), 0.4}}}}
	}
	for _, c := range []struct {
		q    string
		want float64
	}{
		{`max((lun_avg_write_latency{cluster="c1",svm="s",volume="v1",lun="l1" or cluster="c1",vserver="s",volume="v1",lun="l1"} or lun_average_write_latency{cluster="c1",svm="s",volume="v1",lun="l1"})) * 0.001`, 21},
		{`max(sanset_powermax_storage_group_write_response_time{array="000120000003",id="SG_CL-003"})`, 9},
		{`sum(sanset_powermax_storage_group_write_response_time{array="000120000003",id=~"SG_CL-003"})`, 9},
		// a max over members that hold the object (the volume's LUNs, a list
		// of groups) reads at least the object's value (aggCovers)
		{`max(lun_avg_write_latency{cluster="c1",volume="v1"}) * 0.001`, 21},
		{`max(sanset_powermax_storage_group_write_response_time{array="000120000003",id=~"SG_CL-003|SG_CL-004"})`, 9},
		// other objects, a negation: left alone
		{`max(lun_avg_write_latency{cluster="c1",svm="s",volume="v1",lun="l2"}) * 0.001`, 0.4},
		{`max(sanset_powermax_storage_group_write_response_time{array="000120000003",id=~"SG_CL-004|SG_CL-005"})`, 0.4},
		{`max(sanset_powermax_storage_group_write_response_time{array="000120000003",id!="SG_CL-003"})`, 0.4},
		{`max(sanset_powermax_storage_group_write_response_time{array="000120000004",id="SG_CL-003"})`, 0.4},
		{`max(sanset_powermax_storage_group_write_response_time)`, 0.4},
	} {
		if g := o.Apply(c.q, one(), start, start, time.Minute); g[0].Points[0][1] != c.want {
			t.Errorf("%s: %v, want %v", c.q, g[0].Points[0][1], c.want)
		}
	}
}
