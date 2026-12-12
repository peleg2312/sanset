package gameday

import (
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// A delay center rule adds its series only to reads that select it: a
// Disk rule never shows as QoS throttle (cases 21, 22, 23, 25).
func TestOverlayResourceMatcher(t *testing.T) {
	st := time.Unix(1_000_000, 0)
	l := map[string]string{"cluster": "c1", "svm": "s1", "volume": "v1", "resource": "Disk"}
	o := &Overlay{Start: st, Rules: []Rule{{Metric: "qos_detail", Labels: l, Value: 14, Add: true}}}
	at := st.Add(time.Minute)
	for _, c := range []struct {
		q    string
		want bool
	}{
		{`max(qos_detail_resource_latency{cluster="c1",volume="v1",resource=~"(?i)throttle"})`, false},
		{`max(qos_detail_resource_latency{cluster="c1",volume="v1",resource="Throttle"})`, false},
		{`max by (resource) (qos_detail_resource_latency{cluster="c1",volume="v1"})`, true},
		{`max(qos_detail_resource_latency{cluster="c1",volume="v1",resource=~"(?i)disk|backend"})`, true},
		{`max(qos_detail_resource_latency{cluster="c1",volume="v1",resource!="Disk"})`, false},
		{`max(qos_detail_resource_latency{cluster="c1",volume="v2"})`, false},
	} {
		got := o.Apply(c.q, nil, at, at, time.Minute)
		if (len(got) > 0) != c.want {
			t.Errorf("%s: added %v, want %v", c.q, len(got) > 0, c.want)
		}
	}
}

// Plus adds to the base, Factor scales it, From and Until set the rule's
// own window, Drop stops a series.
func TestOverlayPlusFactorFrom(t *testing.T) {
	st := time.Unix(1_000_000, 0)
	lab := map[string]string{"lun": "l1"}
	pts := func() []metrics.Series {
		var p [][2]float64
		for m := -30; m <= 60; m += 10 {
			p = append(p, [2]float64{float64(st.Add(time.Duration(m) * time.Minute).Unix()), 100})
		}
		return []metrics.Series{{Labels: map[string]string{"lun": "l1"}, Points: p}, {Labels: map[string]string{"lun": "l2"}, Points: p}}
	}
	at := func(ser []metrics.Series, i int, m int) float64 {
		for _, p := range ser[i].Points {
			if p[0] == float64(st.Add(time.Duration(m)*time.Minute).Unix()) {
				return p[1]
			}
		}
		return -1
	}
	o := &Overlay{Start: st, Rules: []Rule{{Metric: "lun_total_ops", Labels: lab, Value: 50, Plus: true}}}
	g := o.Apply(`lun_total_ops{lun=~"l1|l2"}`, pts(), st, st, time.Minute)
	if at(g, 0, -10) != 100 || at(g, 0, 10) != 150 || at(g, 1, 10) != 100 {
		t.Errorf("plus: %v", g)
	}
	o.Rules = []Rule{{Metric: "lun_remote_ops", Labels: lab, Factor: 0.7}}
	if g := o.Apply(`lun_remote_ops{lun="l1"}`, pts(), st, st, time.Minute); at(g, 0, 20) != 70 || at(g, 0, -20) != 100 {
		t.Errorf("factor: %v", g)
	}
	o.Rules = []Rule{{Metric: "lun_total_ops", Labels: lab, Value: 7, From: 25 * time.Minute, Until: 45 * time.Minute}}
	if g := o.Apply(`lun_total_ops{lun="l1"}`, pts(), st, st, time.Minute); at(g, 0, 20) != 100 || at(g, 0, 30) != 7 || at(g, 0, 40) != 7 || at(g, 0, 50) != 100 {
		t.Errorf("from/until: %v", g)
	}
	o.Rules = []Rule{{Metric: "lun_total_ops", Labels: lab, Value: 9, From: -20 * time.Minute}}
	if g := o.Apply(`lun_total_ops{lun="l1"}`, pts(), st, st, time.Minute); at(g, 0, -30) != 100 || at(g, 0, -20) != 9 {
		t.Errorf("earlier from: %v", g)
	}
	o.Rules = []Rule{{Metric: "lun_total_ops", Labels: lab, Drop: true}}
	g = o.Apply(`lun_total_ops{lun=~"l1|l2"}`, pts(), st, st, time.Minute)
	if at(g, 0, -10) != 100 || at(g, 0, 10) != -1 || at(g, 1, 10) != 100 {
		t.Errorf("drop: %v", g)
	}
	// a 24-hour worst never drops below the real worst
	o.Rules = []Rule{{Metric: "lun_total_ops", Labels: lab, Value: 20}}
	if g := o.Apply(`max_over_time(lun_total_ops{lun="l1"}[24h])`, pts(), st, st, time.Minute); at(g, 0, 10) != 100 {
		t.Errorf("peak lowered: %v", g)
	}
}

// Log lines: once, and on several hosts.
func TestEventsHosts(t *testing.T) {
	st := time.Unix(1_000_000, 0)
	e := &Events{Host: "h1", Hosts: nil, Start: st, Lines: []LogLine{
		{App: "vmkernel", Msg: "a", Every: time.Minute, Once: true, Before: 10 * time.Minute},
		{App: "vmkernel", Msg: "b", Every: 10 * time.Minute, Hosts: "h2, h3"},
	}}
	got := e.made(st.Add(-time.Hour), st.Add(25*time.Minute))
	n := map[string]int{}
	for _, l := range got {
		n[l.Msg+"@"+l.Host]++
	}
	if n["a@h1"] != 1 || n["b@h2"] != 3 || n["b@h3"] != 3 || n["b@h1"] != 0 {
		t.Fatalf("%v", n)
	}
	for i := 1; i < len(got); i++ {
		if got[i].Time.After(got[i-1].Time) {
			t.Fatal("not newest first")
		}
	}
}

// A read of alternatives ("total or (read + write)") takes the rules of the
// metric it answers with only: Plus rules on the others would count the load
// twice. A LIF state rule adds its series to a read by cluster.
func TestOverlayAlternativesAndLIFState(t *testing.T) {
	st := time.Unix(1_000_000, 0)
	at := st.Add(time.Minute)
	l := map[string]string{"cluster": "c1", "volume": "v1", "lun": "l1"}
	o := &Overlay{Start: st, Rules: []Rule{
		{Metric: "lun_write_ops", Labels: l, Value: 2400, Plus: true},
		{Metric: "lun_total_ops", Labels: l, Value: 2400, Plus: true},
		{Metric: "fc_lif_labels", Labels: map[string]string{"cluster": "c1", "svm": "s1", "lif": "lif_a2", "state": "down"}, Value: 1, Add: true},
	}}
	ser := []metrics.Series{{Labels: l, Points: [][2]float64{{float64(at.Unix()), 500}}}}
	got := o.Apply(`max by (lun) (lun_total_ops{cluster="c1"} or (lun_read_ops{cluster="c1"} + lun_write_ops{cluster="c1"}))`, ser, at, at, time.Minute)
	if v := got[0].Points[0][1]; v != 2900 {
		t.Errorf("total or (read + write): %v, want 2900", v)
	}
	got = o.Apply(`max by (lun) (lun_write_ops{cluster="c1"})`, ser, at, at, time.Minute)
	if v := got[0].Points[0][1]; v != 2900 {
		t.Errorf("write alone: %v, want 2900", v)
	}
	lif := o.Apply(`max by (cluster, svm, vserver, lif, state) (last_over_time(fc_lif_labels{cluster=~"c1"}[10m]))`, nil, at, at, time.Minute)
	if len(lif) != 1 || lif[0].Labels["state"] != "down" {
		t.Errorf("LIF state: %+v", lif)
	}
	// a made-up disk (no Harvest disk_busy series) still shows in the aggregate's per-disk read
	d := &Overlay{Start: st, Rules: []Rule{{Metric: "disk_busy", Labels: map[string]string{"cluster": "c1", "aggr": "a1", "disk": "1.10.3"}, Value: 93, Add: true}}}
	if got := d.Apply(`max by (disk) (avg_over_time(disk_busy{cluster="c1",aggr="a1"}[15m]))`, nil, at, at, time.Minute); len(got) != 1 || got[0].Points[0][1] != 93 {
		t.Errorf("disk: %+v", got)
	}
}
