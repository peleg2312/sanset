package sim

import (
	"strconv"
	"strings"
	"testing"
)

// The array state faults change only their own object: aggr1_01 at 93 %,
// the HA alert of ntap-01-01, node ntap-01-02 taken over, SRP_1 of the
// first array at 96 %, the first ESXi SDC disconnected.
func TestArrStateFaultModes(t *testing.T) {
	val := func(body, prefix string) float64 {
		for _, l := range strings.Split(body, "\n") {
			if strings.HasPrefix(l, prefix) && strings.Contains(l, `aggr="aggr1_01"`) {
				v, _ := strconv.ParseFloat(l[strings.LastIndex(l, " ")+1:], 64)
				return v
			}
		}
		return 0
	}
	clean := New(Small, 1)
	cb := harvestBody(t, clean, 0)
	if strings.Contains(cb, "health_ha_alerts") || val(cb, "aggr_space_used{")/val(cb, "aggr_space_total{") > 0.9 {
		t.Fatal("clean exporter has a fault")
	}
	if clean.simNodeState(0, "ntap-01", "ntap-01-02") != "up" || clean.simSDCState(0, 0) != "Connected" {
		t.Fatal("clean node or SDC state")
	}
	e := New(Small, 1)
	if err := e.SetFaults(FaultArrAggrFull + "," + FaultArrTakeover + "," + FaultArrSRPFull + "," + FaultArrSDCDisconn); err != nil {
		t.Fatal(err)
	}
	b := harvestBody(t, e, 0)
	if r := val(b, "aggr_space_used{") / val(b, "aggr_space_total{"); r < 0.92 || r > 0.94 {
		t.Errorf("aggr1_01 used %.3f", r)
	}
	if !strings.Contains(b, `health_ha_alerts{cluster="ntap-01",datacenter="sim",node="ntap-01-01",partner="ntap-01-02",`) {
		t.Error("no HA alert")
	}
	if e.simNodeState(0, "ntap-01", "ntap-01-02") != "taken_over" || e.simNodeState(0, "ntap-01", "ntap-01-01") != "up" || e.simNodeState(1, "ntap-02", "ntap-02-02") != "up" {
		t.Error("node states")
	}
	if e.simSDCState(0, 0) != "Disconnected" || e.simSDCState(0, 1) != "Connected" {
		t.Error("SDC states")
	}
}
