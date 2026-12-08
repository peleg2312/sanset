package api

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestSlowKeysMatching: a filter picks from every slow VM, not from the
// slowest 200. The bad day had a slow-drain cause of 80 slow VMs whose list
// showed "slowest 200 shown · 6 match".
func TestSlowKeysMatching(t *testing.T) {
	var keys []string
	causeOf := map[string]string{}
	for i := range 500 { // slowest first; every 5th VM is under the slow drain
		k := vmKey(fmt.Sprintf("vc%02d", 1+i%2), fmt.Sprintf("vm%03d", i))
		keys = append(keys, k)
		causeOf[k] = "array:1"
		if i%5 == 4 {
			causeOf[k] = "fabric:slow-drain"
		}
	}
	for _, c := range []struct {
		name  string
		f     slowQuery
		n     int
		first string
	}{
		{"no filter", slowQuery{}, 500, "vc01/vm000"},
		{"cause beyond the first 200", slowQuery{cause: "fabric:slow-drain"}, 100, "vc01/vm004"},
		{"vCenter", slowQuery{vc: "vc02"}, 250, "vc02/vm001"},
		{"name", slowQuery{q: "vm49"}, 10, "vc01/vm490"},
		{"cause and vCenter", slowQuery{cause: "fabric:slow-drain", vc: "vc02"}, 50, "vc02/vm009"},
		{"unknown cause", slowQuery{cause: "pool:x"}, 0, ""},
	} {
		got := slowKeysMatching(keys, c.f, causeOf)
		if len(got) != c.n || c.n > 0 && got[0] != c.first {
			t.Errorf("%s: %d keys, first %v; want %d, %s", c.name, len(got), got[:min(1, len(got))], c.n, c.first)
		}
		if !slices.IsSortedFunc(got, func(a, b string) int { return slices.Index(keys, a) - slices.Index(keys, b) }) {
			t.Errorf("%s: order lost", c.name)
		}
	}
}

func TestMatchSlow(t *testing.T) {
	rows := []SlowVM{{VC: "vc01", Name: "a", Cluster: "CL-1"}, {VC: "vc02", Name: "a", Cluster: "CL-2"}, {VC: "vc01", Name: "b", Cluster: "CL-1"}}
	causeOf := map[string]string{"vc01/a": "x", "vc02/a": "y", "vc01/b": "x"}
	for _, c := range []struct {
		f    slowQuery
		want []string
	}{
		{slowQuery{cluster: "CL-1"}, []string{"vc01/a", "vc01/b"}},
		{slowQuery{cause: "y"}, []string{"vc02/a"}},
		{slowQuery{q: "a", vc: "vc01"}, []string{"vc01/a"}},
	} {
		var got []string
		for _, v := range matchSlow(rows, c.f, causeOf) {
			got = append(got, vmKey(v.VC, v.Name))
			if c.f.cause != "" && v.Cause != c.f.cause {
				t.Errorf("%+v: cause not set on %s", c.f, v.Name)
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%+v: %v, want %v", c.f, got, c.want)
		}
	}
}

// TestNodataText: a short series is not "no series" (the investigation of a VM
// with 18 ms average said "No latency series for it in this window").
func TestNodataText(t *testing.T) {
	nan := math.NaN()
	if got, _ := nodataText(nil, 5*time.Minute); got != "No latency series for it in this window" {
		t.Errorf("empty: %q", got)
	}
	if got, _ := nodataText([]float64{nan, nan}, 5*time.Minute); got != "No latency series for it in this window" {
		t.Errorf("all NaN: %q", got)
	}
	got, d := nodataText([]float64{nan, nan, nan, nan, nan, nan, 18, 22, 18}, 5*time.Minute)
	if got != "Too little latency history in this window to find a change" || !strings.HasPrefix(d, "3 of 9 points (every 5 min)") {
		t.Errorf("short: %q %q", got, d)
	}
}

// TestFabricAtSitePorts: a site's fabric counts its own switches' ports, not
// every port ("6 switches · 6,456 ports" on Home with a site picked).
func TestFabricAtSitePorts(t *testing.T) {
	h := &FabricHealth{PortsSeen: 5, Maps: map[string][]PortCell{"mds-a01": {{}, {}, {}}, "mds-a02": {{}, {}}},
		swSite: map[string]string{"mds-a01": "maof", "mds-a02": "fn"}}
	if got := h.atSite("maof").PortsSeen; got != 3 {
		t.Errorf("maof: %d ports, want 3", got)
	}
	if got := h.atSite("").PortsSeen; got != 5 {
		t.Errorf("all sites: %d ports, want 5", got)
	}
}

// TestOpticsAtSite: with a site picked, only that site's switches and their counts.
func TestOpticsAtSite(t *testing.T) {
	v := &opticsResp{
		Ports:    []OpticPort{{Switch: "mds-a01", State: "weak"}, {Switch: "mds-a02", State: "weak"}, {Switch: "mds-a02", State: "bad"}},
		Switches: []OpticSwitch{{Name: "mds-a01", Total: 100, Weak: 1}, {Name: "mds-a02", Total: 90, Weak: 1, Bad: 1}},
		Weak:     2, Bad: 1, Total: 190,
	}
	sw := map[string]string{"mds-a01": "maof", "mds-a02": "fn"}
	got := opticsAtSite(v, sw, "fn")
	if len(got.Ports) != 2 || got.Weak != 1 || got.Bad != 1 || got.Total != 90 || len(got.Switches) != 1 {
		t.Errorf("fn: %+v", got)
	}
	if v.Total != 190 || len(v.Ports) != 3 {
		t.Error("the cached answer changed")
	}
	// One switch's view (no Switches): ports cut, its counts kept.
	one := &opticsResp{Ports: []OpticPort{{Switch: "mds-a01", State: "weak"}}, Weak: 1, Total: 100}
	if got := opticsAtSite(one, sw, "fn"); len(got.Ports) != 0 || got.Total != 100 {
		t.Errorf("one switch at another site: %+v", got)
	}
}
