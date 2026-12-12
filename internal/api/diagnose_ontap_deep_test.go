package api

import (
	"strings"
	"testing"
)

// TestNADeepVerdict: the inside-the-node rules, their order, and that a top
// delay center that disagrees (QoS limit, interconnect, ...) still wins.
func TestNADeepVerdict(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	ck := func(label string, now float64, state, note string) Check {
		return Check{Label: label, Unit: "%", Now: f(now), State: state, Note: note}
	}
	node := func(cs ...Check) DiagItem {
		return DiagItem{Name: "n1", Sub: "node owning the LUN, cluster c1", Checks: cs}
	}
	aggr := func(cs ...Check) DiagItem {
		return DiagItem{Name: "aggr1", Sub: "aggregate of volume v1, node n1", Checks: cs}
	}
	nb := DiagItem{Name: "vol_batch", Sub: "volume on aggregate aggr1, cluster c1",
		Checks: []Check{{Label: "Neighbour volume IOPS", Unit: "iops", Now: f(9000), Normal: f(2000), State: "bad", Note: "×4.5 its normal, on the same aggregate"}}}
	sm := DiagItem{Name: "v1", Sub: "SnapMirror source, cluster c1, aggregate aggr1",
		Checks: []Check{{Label: "SnapMirror transfer running", Unit: "count", Now: f(1), State: "warn", Note: "the LUN's own volume"}}}
	lunIOPS := func(state string) DiagItem {
		return DiagItem{Name: "lun1", Sub: "NetApp c1, SVM s, volume v1", Checks: []Check{
			{Label: "Write latency", Unit: "ms", Now: f(6), Normal: f(0.6), State: "bad"},
			{Label: "IOPS", Unit: "iops", Now: f(1000), Normal: f(900), State: state}}}
	}
	where := func(code string) DiagHop {
		return DiagHop{Key: "na-where", Items: []DiagItem{{Name: code, Link: "#" + code, Checks: []Check{{Label: "Time spent here", Unit: "ms", Now: f(4), State: "bad", Note: "70% of the volume's latency"}}}}}
	}
	for _, c := range []struct {
		name, want string
		items      []DiagItem
		top        string
		lunWarn    bool
	}{
		{"port link errors", "na-fcp-link-errors", []DiagItem{node(ck("FC port link errors (worst minute, last hour)", 12, "bad", "port 0e: CRC"))}, "", false},
		{"port errors, QoS limit on top", "na-throttle", []DiagItem{node(ck("FC port link errors (worst minute, last hour)", 12, "bad", "port 0e: CRC"))}, "throttle", false},
		{"one slow disk", "na-slow-disk", []DiagItem{aggr(ck("Aggregate disk busy (average)", 30, "ok", ""), ck("Busiest disk in the aggregate", 95, "bad", "×3.2 the aggregate's average: one disk lags its peers"))}, "disk", false},
		{"slow disk, CPU on top", "na-data", []DiagItem{aggr(ck("Aggregate disk busy (average)", 30, "ok", ""), ck("Busiest disk in the aggregate", 95, "bad", "×3.2 the aggregate's average: one disk lags its peers"))}, "data", false},
		{"snapmirror with busy disks", "na-snapmirror-transfer", []DiagItem{aggr(ck("Aggregate disk busy (average)", 60, "warn", "")), sm}, "", false},
		{"snapmirror, nothing busy: not named", "na-lun-nodetail", []DiagItem{aggr(ck("Aggregate disk busy (average)", 20, "ok", "")), sm}, "", false},
		{"noisy neighbour", "na-neighbour", []DiagItem{nb}, "", false},
		{"neighbour, own IOPS grew too", "na-lun-load", []DiagItem{nb}, "", true},
		{"back-to-back CPs", "na-back-to-back-cp", []DiagItem{node(ck("Back-to-back consistency points", 35, "bad", "of all CPs: NVRAM filled; 80% of CP time flushing to disk"))}, "suspend", false},
		{"kahuna", "na-cpu-kahuna", []DiagItem{node(ck("Node CPU busy", 60, "ok", ""), ck("Serialized work (kahuna domain)", 85, "bad", ""))}, "", false},
		{"wafl exempt", "na-cpu-wafl", []DiagItem{node(ck("Node CPU busy", 95, "bad", ""), ck("Busiest CPU domain: wafl_exempt", 310, "bad", ""))}, "data", false},
		{"protocol", "na-cpu-protocol", []DiagItem{node(ck("Node CPU busy", 95, "bad", ""), ck("Busiest CPU domain: nwk_exempt", 180, "bad", ""))}, "frontend", false},
		{"raid", "na-cpu-raid", []DiagItem{node(ck("Node CPU busy", 95, "bad", ""), ck("Busiest CPU domain: raid", 120, "bad", ""))}, "", false},
		{"cpu domain, disks on top", "na-disk", []DiagItem{node(ck("Node CPU busy", 95, "bad", ""), ck("Busiest CPU domain: raid", 120, "bad", ""))}, "disk", false},
		{"all disks busy", "na-disks-busy", []DiagItem{aggr(ck("Aggregate disk busy (average)", 85, "bad", ""), ck("Busiest disk in the aggregate", 92, "ok", "the disks are busy together"))}, "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := "ok"
			if c.lunWarn {
				st = "warn"
			}
			hops := []DiagHop{{Key: "na-lun", Items: []DiagItem{lunIOPS(st)}}}
			if c.top != "" {
				hops = append(hops, where(c.top))
			}
			hops = append(hops, DiagHop{Key: "na-inside", Items: c.items})
			d := &Diagnosis{VM: DiagVM{WriteNow: f(7), WriteNormal: f(1), Slow: true}, Hops: hops}
			v := diagVerdict(d)
			if v.Case != c.want {
				t.Fatalf("got %s %q, want %s", v.Case, v.Title, c.want)
			}
			if strings.HasPrefix(c.want, "na-") && v.Where == "" {
				t.Errorf("%s has no place in caseWhere", v.Case)
			}
		})
	}
}

func TestNADomainGroup(t *testing.T) {
	for dom, want := range map[string]string{"kahuna": "kahuna", "wafl_exempt": "wafl", "wafl_xcleaner": "wafl", "nwk_exempt": "protocol",
		"protocol": "protocol", "target": "protocol", "ssan_exempt": "protocol", "raid": "raid", "raid_exempt": "raid", "xor_ex": "raid",
		"storage": "raid", "idle": "", "hostOS": "", "cluster": ""} {
		if got := naDomainGroup(dom); got != want {
			t.Errorf("%s: %q, want %q", dom, got, want)
		}
	}
}

// TestNANodeChecks: the domain that grew most is named, bad only when the CPU is hot.
func TestNANodeChecks(t *testing.T) {
	p := &platformData{deep: naDeep{
		cpuBusy: map[string]float64{"c1/n1": 94},
		dom:     map[string]float64{"c1/n1/wafl_exempt": 320, "c1/n1/nwk_exempt": 90, "c1/n1/kahuna": 30, "c1/n1/idle": 5},
		domNorm: map[string]float64{"c1/n1/wafl_exempt": 140, "c1/n1/nwk_exempt": 85, "c1/n1/kahuna": 25},
		cpCount: map[string]float64{"c1/n1/timer": 2, "c1/n1/back_to_back_CP": 3, "c1/n1/nvlog_full": 5},
		cpFlush: map[string]float64{"c1/n1": 70},
		fcpErr:  map[string]float64{"c1/n1/0e": 0, "c1/n1/0f": 7},
	}}
	cs := p.naNodeChecks("c1/n1")
	get := func(prefix string) *Check {
		for i := range cs {
			if strings.HasPrefix(cs[i].Label, prefix) {
				return &cs[i]
			}
		}
		t.Fatalf("no %s in %+v", prefix, cs)
		return nil
	}
	if d := get("Busiest CPU domain"); d.Label != "Busiest CPU domain: wafl_exempt" || d.State != "bad" {
		t.Errorf("domain: %+v", d)
	}
	if b := get("Back-to-back"); b.State != "bad" || *b.Now != 30 || !strings.Contains(b.Note, "70% of CP time") {
		t.Errorf("b2b: %+v %v", b, *b.Now)
	}
	if e := get("FC port link errors"); e.State != "bad" || !strings.HasPrefix(e.Note, "port 0f") {
		t.Errorf("fcp: %+v", e)
	}
	if k := get("Serialized work"); k.State != "ok" {
		t.Errorf("kahuna: %+v", k)
	}
	x := naDeep{diskAvg: map[string]float64{"c1/a": 30}, diskMax: map[string]float64{"c1/a": 90}}
	if cs := x.aggrChecks("c1/a"); cs[1].State != "bad" || !strings.Contains(cs[1].Note, "lags") {
		t.Errorf("slow disk: %+v", cs)
	}
}

// TestFewDevicesPowerMaxOnly: SAN Analytics' "in the array" time on a
// NetApp-only VM must not become pmax-few-devices ("storage group looks
// normal… check Unisphere"); on a PowerMax VM it still does.
func TestFewDevicesPowerMaxOnly(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	flows := DiagHop{Key: "flows", Items: []DiagItem{{Name: "HBA to 0e", Sub: "seen on mds-a1 fc1/3", Checks: []Check{{Label: "Completion time (ECT)", Unit: "ms", Now: f(7), State: "bad"}, {Label: "Of which in the array (DAL)", Unit: "ms", Now: f(6), State: "bad"}, {Label: "Between host and array", Unit: "ms", Now: f(1), State: "ok"}}}}}
	lun := DiagHop{Key: "na-lun", Items: []DiagItem{{Name: "lun1", Checks: []Check{{Label: "Write latency", Unit: "ms", Now: f(0.5), State: "ok"}}}}}
	d := &Diagnosis{VM: DiagVM{WriteNow: f(7), WriteNormal: f(1), Slow: true}, Hops: []DiagHop{lun, flows}}
	v := diagVerdict(d)
	for _, c := range d.cands {
		if c.code == "pmax-few-devices" {
			t.Fatalf("NetApp-only VM got pmax-few-devices (verdict %s)", v.Case)
		}
	}
	group := DiagHop{Key: "group", Items: []DiagItem{{Name: "sg1", Checks: []Check{{Label: "Write response", Unit: "ms", Now: f(0.5), State: "ok"}, {Label: "IOPS", State: "ok"}}}}}
	d = &Diagnosis{VM: DiagVM{WriteNow: f(7), WriteNormal: f(1), Slow: true}, Hops: []DiagHop{group, flows}}
	diagVerdict(d)
	found := false
	for _, c := range d.cands {
		found = found || c.code == "pmax-few-devices"
	}
	if !found {
		t.Error("PowerMax VM lost pmax-few-devices")
	}
}
