package sim

import (
	"fmt"
	"testing"
	"time"
)

// A bad day has one hot front-end port per busy array and one hot LIF
// (lif_fc_b2) on a cluster in three, the siblings fine; a normal day none.
func TestHotTargetPorts(t *testing.T) {
	e := New(Small, 1)
	hot := func(a int) (n int) {
		for p := range e.FEPorts[a] {
			if e.hotFEPort(a, fmt.Sprintf("FA-%dD:%d", p/2+1, p%2+4)) {
				n++
			}
		}
		return n
	}
	for a := range e.FEPorts {
		if hot(a) != 0 {
			t.Errorf("normal day: array %d has a hot port", a)
		}
	}
	e.MakeBadDay()
	for a := range e.FEPorts {
		want := 0
		if e.busyArray(a) && len(e.FEPorts[a]) > 1 {
			want = 1
		}
		if got := hot(a); got != want {
			t.Errorf("array %d: %d hot ports, want %d", a, got, want)
		}
	}
	lat := map[string]float64{}
	e.harvestPerf([]SimVol{{Cluster: "ntap-sim-b", Node: "ntap-sim-b-01", Aggr: "aggr1_01"}}, time.Now().Unix(), func(n string, l map[string]string, v float64) {
		if n == "fcp_lif_avg_latency" {
			lat[l["lif"]] = v
		}
	})
	if len(lat) != 4 {
		t.Fatalf("LIFs %v", lat)
	}
	for _, c := range []string{"ntap-sim-a", "ntap-sim-b", "ntap-sim-c", "ntap-sim-d", "ntap-sim-e", "ntap-sim-f"} {
		hots := 0
		e.harvestPerf([]SimVol{{Cluster: c, Node: c + "-01", Aggr: "aggr1_01"}}, time.Now().Unix(), func(n string, l map[string]string, v float64) {
			if n == "fcp_lif_avg_latency" && v > 5000 {
				hots++
				if l["lif"] != "lif_fc_b2" {
					t.Errorf("%s: hot LIF %s", c, l["lif"])
				}
			}
		})
		if hots > 1 {
			t.Errorf("%s: %d hot LIFs", c, hots)
		}
	}
}
