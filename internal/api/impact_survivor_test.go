package api

import (
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

// The survivor block's verdict: a survivor over the limit (now or at the
// busiest hour) is "bad" and counted in Over, so the Impact page does not
// say Safe; under the limit it is ok. Ports that are down add no capacity.
func TestSurvivorRows(t *testing.T) {
	p := func(sw, port, speed, state string) topology.SurvivorPort {
		return topology.SurvivorPort{Switch: sw, Port: port, Speed: speed, State: state}
	}
	const gb = 1e9 // bytes/s; a 32G port is 3,200 MB/s
	fiB := topology.SurvivorGroup{Lost: "dom FI-B", Survivor: "dom FI-A uplinks", Link: "/fabric/fi/dom/A",
		LostPorts: []topology.SurvivorPort{p("b", "fc1/1", "32G", "up"), p("b", "fc1/2", "32G", "up")},
		KeepPorts: []topology.SurvivorPort{p("a", "fc1/1", "32G", "up"), p("a", "fc1/2", "32G", "up"), p("a", "fc1/3", "32G", "down")}}
	hours := func(vals map[string]float64) map[string]map[float64]float64 {
		out := map[string]map[float64]float64{}
		for k, v := range vals {
			out[k] = map[float64]float64{3600: v * 0.5, 7200: v}
		}
		return out
	}
	for _, tc := range []struct {
		name        string
		tx          map[string]float64
		peakScale   float64
		state       string
		over        int
		after, peak float64
		headline    string
	}{
		// Survivor 2 x 1.6 GB/s plus the moved 2 x 1.8 GB/s on 6.4 GB/s: 106%.
		{name: "over now", tx: map[string]float64{"a/fc1/1": 1.6 * gb, "a/fc1/2": 1.6 * gb, "b/fc1/1": 1.8 * gb, "b/fc1/2": 1.8 * gb}, peakScale: 1,
			state: "bad", over: 1, after: 106.3, peak: 106.3, headline: "dom FI-A uplinks would be 106% busy now"},
		// Under the limit now, over at the busiest hour.
		{name: "over at peak", tx: map[string]float64{"a/fc1/1": 1 * gb, "a/fc1/2": 1 * gb, "b/fc1/1": 1 * gb, "b/fc1/2": 1 * gb}, peakScale: 1.6,
			state: "bad", over: 1, after: 62.5, peak: 100, headline: "at the busiest hour"},
		{name: "fits", tx: map[string]float64{"a/fc1/1": 0.5 * gb, "a/fc1/2": 0.5 * gb, "b/fc1/1": 0.5 * gb, "b/fc1/2": 0.5 * gb}, peakScale: 1,
			state: "ok", over: 0, after: 31.3, peak: 31.3},
	} {
		peak := map[string]float64{}
		for k, v := range tc.tx {
			peak[k] = v * tc.peakScale
		}
		up := map[string]float64{"a/fc1/3": 0}
		sv := survivorRows([]topology.SurvivorGroup{fiB}, nil, tc.tx, up, nil, hours(peak), 70, 90)
		r := sv.Rows[0]
		if r.State != tc.state || sv.Over != tc.over || r.Ports != 2 || r.CapMBps != 6400 || r.AfterPct == nil || *r.AfterPct != tc.after ||
			r.PeakPct == nil || *r.PeakPct != tc.peak || r.PeakAt == "" || !strings.Contains(sv.Headline, tc.headline) || (tc.over == 0) != (sv.Headline == "") {
			t.Errorf("%s: %+v after %v peak %v headline %q", tc.name, r, deref(r.AfterPct), deref(r.PeakPct), sv.Headline)
		}
	}
	// Every surviving port down: nowhere for the load to go.
	dead := fiB
	dead.KeepPorts = []topology.SurvivorPort{p("a", "fc1/1", "32G", "down")}
	if sv := survivorRows([]topology.SurvivorGroup{dead}, nil, nil, nil, nil, nil, 70, 90); sv.Over != 1 || sv.Rows[0].State != "bad" || !strings.Contains(sv.Headline, "no surviving port") {
		t.Errorf("dead survivor %+v", sv)
	}
	// No load stored: no data, not over (the path count stands).
	if sv := survivorRows([]topology.SurvivorGroup{fiB}, nil, nil, nil, nil, nil, 70, 90); sv.Over != 0 || sv.Rows[0].State != "nodata" {
		t.Errorf("no data %+v", sv)
	}
}

func TestPortSpeedMBps(t *testing.T) {
	for in, want := range map[string]float64{"32G": 3200, "64 Gbps": 6400, "16000": 1600, "": 0, "auto": 0, "256G": 25600} {
		if got := portSpeedMBps(in); got != want {
			t.Errorf("%q: %v, want %v", in, got, want)
		}
	}
}

// The ports that go down have no stored rate (their metric is missing): the
// moved load is unknown, not zero, so a quiet survivor is not "ok".
func TestSurvivorRowsLostLoadUnknown(t *testing.T) {
	p := func(sw, port string) topology.SurvivorPort {
		return topology.SurvivorPort{Switch: sw, Port: port, Speed: "32G", State: "up"}
	}
	g := topology.SurvivorGroup{Lost: "dom FI-B", Survivor: "dom FI-A uplinks",
		LostPorts: []topology.SurvivorPort{p("b", "fc1/1")}, KeepPorts: []topology.SurvivorPort{p("a", "fc1/1")}}
	tx := map[string]float64{"a/fc1/1": 0.1e9}
	h := map[string]map[float64]float64{"a/fc1/1": {3600: 0.1e9}}
	sv := survivorRows([]topology.SurvivorGroup{g}, nil, tx, nil, nil, h, 70, 90)
	r := sv.Rows[0]
	if r.State != "nodata" || r.AfterPct != nil || r.MovedMBps != nil || r.NowPct == nil {
		t.Fatalf("lost load unknown: %+v", r)
	}
	// Known (quiet) lost ports: still ok.
	tx["b/fc1/1"] = 0.1e9
	if r := survivorRows([]topology.SurvivorGroup{g}, nil, tx, nil, nil, h, 70, 90).Rows[0]; r.State != "ok" || r.AfterPct == nil {
		t.Fatalf("lost load known: %+v", r)
	}
}
