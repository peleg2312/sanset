package api

import (
	"strings"
	"testing"
)

func naSer(v float64, kv ...string) Series {
	l := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		l[kv[i]] = kv[i+1]
	}
	return Series{Labels: l, Points: [][2]float64{{0, v}}}
}

// TestNABoxFrom: spares per node and type, broken and reconstructing disks,
// aggregate and RAID state, takeover not possible; unread parts say so.
func TestNABoxFrom(t *testing.T) {
	disks := []Series{
		naSer(20, "cluster", "na1", "node", "n1", "container_type", "aggregate", "type", "SSD"),
		naSer(2, "cluster", "na1", "node", "n1", "container_type", "spare", "type", "SSD"),
		naSer(20, "cluster", "na1", "node", "n2", "container_type", "aggregate", "type", "SSD"), // no spare
		naSer(1, "cluster", "na1", "node", "n2", "container_type", "broken", "type", "SSD"),
		naSer(24, "cluster", "na2", "node", "m1", "container_type", "shared", "type", "SSD"), // ADP: not judged
	}
	bad := []Series{
		naSer(1, "cluster", "na1", "node", "n2", "disk", "1.0.5", "container_type", "broken", "shelf", "1", "shelf_bay", "5"),
		naSer(1, "cluster", "na1", "node", "n1", "disk", "1.0.7", "container_type", "aggregate", "state", "reconstructing", "aggr", "aggr1"),
	}
	aggrs := []Series{
		naSer(1, "cluster", "na1", "aggr", "aggr1", "node", "n1", "state", "online"),
		naSer(1, "cluster", "na1", "aggr", "aggr2", "node", "n2", "state", "offline"),
		naSer(1, "cluster", "na2", "aggr", "aggr9", "node", "m1", "state", "online"),
	}
	nodes := []Series{
		naSer(1, "cluster", "na1", "node", "n1", "ha_partner", "n2", "model", "AFF-A800", "serial", "S1"),
		naSer(1, "cluster", "na1", "node", "n2", "ha_partner", "n1"),
	}
	ha := []Series{naSer(1, "cluster", "na1", "node", "n2", "partner", "n1", "takeover_possible", "false", "state_description", "Partner is down")}
	b := naBoxFrom(disks, bad, aggrs, nodes, ha, nil)
	st := b.cluster("na1")
	var text []string
	for _, l := range st.Lines {
		text = append(text, l.Tone+" "+l.Kind+" "+l.Text)
	}
	all := strings.Join(text, "\n")
	for _, want := range []string{"crit disk Disk 1.0.5 (shelf 1 bay 5) on node n2 is broken", "crit spares Node n2 has no spare SSD disk",
		"crit aggr Aggregate aggr2 is offline", "warn raid Aggregate aggr1 is rebuilding onto disk 1.0.7", "crit ha Node n2 cannot be taken over"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in\n%s", want, all)
		}
	}
	if strings.Contains(all, "n1 has no spare") {
		t.Errorf("n1 has spares:\n%s", all)
	}
	if a := b.aggr("na1", "aggr1"); a == nil || a.RAIDStatus != "reconstructing" {
		t.Errorf("aggr1 RAID %+v", a)
	}
	if a := b.aggr("na1", "aggr2"); a == nil || a.RAIDStatus != "" {
		t.Errorf("aggr2 RAID should be not read (stock Harvest has no disk state): %+v", a)
	}
	if nr := strings.Join(st.NotRead, ","); nr != "" {
		// the bad-disk query carried a state, but the per-type counts did not: RAID is read only for aggr1's reconstruct
		t.Logf("na1 not read: %s", nr)
	}
	st2 := b.cluster("na2")
	if len(st2.Lines) != 0 {
		t.Errorf("na2 (ADP) lines %+v", st2.Lines)
	}
	if !strings.Contains(strings.Join(st2.NotRead, ","), "HA partners") || !strings.Contains(strings.Join(st2.NotRead, ","), "RAID state") {
		t.Errorf("na2 not read %v", st2.NotRead)
	}
	var nilBox *naBox
	if nr := nilBox.cluster("x").NotRead; len(nr) != 4 {
		t.Errorf("nil box not read %v", nr)
	}
	f, _ := naNodeBoxFacts(nilBox, "x", "n")
	if len(f) != 1 || f[0].Value != "not read" {
		t.Errorf("nil box facts %+v", f)
	}
}

// TestNAPairs: the partner's load at the common peak, the readiness of the pair.
func TestNAPairs(t *testing.T) {
	nodes := []naNode{{Node: "a1", Partner: "a2"}, {Node: "a2", Partner: "a1"}, {Node: "b1", Partner: "b2"}, {Node: "b2", Partner: "b1", NoTakeover: "Partner is down"}, {Node: "c1"}}
	pts := map[string]map[float64]float64{
		"a1": {1: 60, 2: 30}, "a2": {1: 20, 2: 55}, // peaks 60 and 55, never together: 85 at most
		"b1": {1: 70}, "b2": {1: 50},
	}
	ps := naPairsFrom(nodes, pts, "headroom used", nil)
	if len(ps) != 3 {
		t.Fatalf("pairs %+v", ps)
	}
	if p := ps[0]; p.Sum == nil || *p.Sum != 85 || p.Tone != "ok" || p.Ready != "ready" {
		t.Errorf("a pair %+v", p)
	}
	if p := ps[1]; p.Sum == nil || *p.Sum != 120 || p.Tone != "crit" || p.Ready != "not ready" || !strings.Contains(p.ReadyWhy, "Partner is down") {
		t.Errorf("b pair %+v", p)
	}
	if p := ps[2]; p.B != "" || p.Ready != "not known" {
		t.Errorf("c %+v", p)
	}
}

// TestNAVolFill: the volume rules and the aggregate's subscribed space.
func TestNAVolFill(t *testing.T) {
	const g = 1 << 30
	k := func(v string) string { return "na1\x00svm\x00" + v }
	lab := func(aggr, mode string) map[string]string {
		return map[string]string{"cluster": "na1", "svm": "svm", "aggr": aggr, "autosize_mode": mode, "type": "rw"}
	}
	in := naVolInput{
		LUNs:    map[string]int{k("full_off"): 2, k("full_auto"): 1, k("auto_no_room"): 1, k("fast"): 1, k("fine"): 1},
		Labels:  map[string]map[string]string{k("full_off"): lab("ag1", "off"), k("full_auto"): lab("ag1", "grow"), k("auto_no_room"): lab("ag2", "grow"), k("fast"): lab("ag1", "off"), k("fine"): lab("ag1", "off"), k("nas"): lab("ag1", "off")},
		Size:    map[string]float64{k("full_off"): 100 * g, k("full_auto"): 100 * g, k("auto_no_room"): 100 * g, k("fast"): 100 * g, k("fine"): 100 * g, k("nas"): 500 * g},
		Used:    map[string]float64{k("full_off"): 93 * g, k("full_auto"): 93 * g, k("auto_no_room"): 93 * g, k("fast"): 50 * g, k("fine"): 40 * g},
		Growth:  map[string]float64{k("fast"): 2 * g},
		AutoMax: map[string]float64{k("full_auto"): 200 * g, k("auto_no_room"): 200 * g},
		GuarFP:  map[string]float64{k("nas"): 500 * g, k("fine"): 0},
		ATotal:  map[string]float64{"na1\x00ag1": 1000 * g, "na1\x00ag2": 1000 * g},
		AUsed:   map[string]float64{"na1\x00ag1": 500 * g, "na1\x00ag2": 995 * g},
	}
	f := naVolFillFrom(in)
	got := map[string]string{}
	for _, v := range f.Rows {
		got[v.Volume] = v.Tone
		t.Logf("%s %s: %s", v.Tone, v.Volume, v.Why)
	}
	want := map[string]string{"full_off": "crit", "auto_no_room": "crit", "fast": "warn"}
	for v, tone := range want {
		if got[v] != tone {
			t.Errorf("%s: %q, want %q", v, got[v], tone)
		}
	}
	if _, ok := got["full_auto"]; ok {
		t.Errorf("full_auto has room to grow: %v", got)
	}
	if _, ok := got["fine"]; ok {
		t.Errorf("fine listed")
	}
	if f.Checked != 5 {
		t.Errorf("checked %d", f.Checked)
	}
	if a := f.Aggrs["na1\x00ag1"]; a == nil || a.Subscribed != 900*g || !a.GuarRead || a.Thick != 1 {
		t.Errorf("ag1 %+v", a)
	}
	if n := len(naVolCheckRows(f)); n != 2 {
		t.Errorf("check rows %d", n)
	}
	pools := []Pool{{Platform: "ontap", Array: "na1", Name: "ag1", Total: 1000 * g}, {Platform: "ontap", Array: "na1", Name: "zz", Total: g}}
	applyPoolThin(pools, f)
	if pools[0].Subscribed != 900*g || pools[0].Thin == nil || *pools[0].Thin.Overcommit != 90 {
		t.Errorf("pool %+v %+v", pools[0], pools[0].Thin)
	}
	if pools[1].Subscribed != 0 || pools[1].Thin != nil {
		t.Errorf("unread pool %+v", pools[1])
	}
}

func TestVASTQuotas(t *testing.T) {
	q := vastQuotas(map[string]float64{"v1\x00/a\x00t": 96, "v1\x00/b\x00t": 50, "v1\x00/c\x00": 90}, map[string]float64{"v1\x00/a\x00t": 100, "v1\x00/b\x00t": 100, "v1\x00/c\x00": 100})
	if len(q) != 2 || q[0].Path != "/a" || q[1].Path != "/c" {
		t.Fatalf("%+v", q)
	}
	rows := quotaCapRows(&naVolFill{Quotas: q})
	if rows[0].Tone != "crit" || rows[1].Tone != "warn" || rows[0].Kind != "quota" {
		t.Errorf("%+v", rows)
	}
}
