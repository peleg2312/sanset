package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestArrStateVerdict: the array state rules (diagnose_arrays.go), what
// they need besides their own check, and that they win over the busy-ness
// findings they explain.
func TestArrStateVerdict(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	lunHop := DiagHop{Key: "na-lun", Items: []DiagItem{{Name: "lun1", Sub: "NetApp c1, SVM s, volume v1", Checks: []Check{
		{Label: "Write latency", Unit: "ms", Now: f(6), Normal: f(0.6), State: "bad"},
		{Label: "IOPS", Unit: "iops", Now: f(1000), Normal: f(900), State: "ok"}}}}}
	where := func(code string) DiagHop {
		return DiagHop{Key: "na-where", Items: []DiagItem{{Name: code, Link: "#" + code, Checks: []Check{{Label: "Time spent here", Unit: "ms", Now: f(4), State: "bad", Note: "70% of the volume's latency"}}}}}
	}
	ha := func(items ...DiagItem) DiagHop { return DiagHop{Key: "na-ha", Items: items} }
	to := DiagItem{Name: "n2", Sub: "owns LUN lun1, cluster c1", Checks: []Check{{Label: "Nodes' work it carries (HA takeover)", Unit: "count", Now: f(2), State: "bad", Note: "n1 is taken over"}}}
	whole := DiagItem{Name: "n2", Sub: "owns LUN lun1, cluster c1", Checks: []Check{{Label: "Nodes' work it carries (HA takeover)", Unit: "count", Now: f(1), State: "ok", Note: "HA pair whole"}}}
	full := func(pct float64, state string) DiagItem {
		return DiagItem{Name: "aggr1", Sub: "aggregate of volume v1, cluster c1", Checks: []Check{{Label: "Aggregate space used", Unit: "%", Now: f(pct), State: state}}}
	}
	cpu := DiagHop{Key: "na-inside", Items: []DiagItem{{Name: "n2", Checks: []Check{{Label: "Node CPU busy", Unit: "%", Now: f(95), State: "bad"}, {Label: "Busiest CPU domain: wafl_exempt", Unit: "%", Now: f(310), State: "bad"}}}}}
	cps := DiagHop{Key: "na-inside", Items: []DiagItem{{Name: "n2", Checks: []Check{{Label: "Time in consistency points", Unit: "%", Now: f(95), Normal: f(40), State: "bad"}}}}}
	sdc := func(state string) DiagHop {
		return DiagHop{Key: "pf-sdc", Items: []DiagItem{{Name: "esx01", Sub: "SDC on host esx01, PowerFlex pf1", Checks: []Check{{Label: "Volumes behind a disconnected SDC", Unit: "count", Now: f(1), State: state}}}}}
	}
	pfVol := DiagHop{Key: "pf-volume", Items: []DiagItem{{Name: "vol1", Checks: []Check{{Label: "Write latency", Unit: "ms", Now: f(6), Normal: f(0.5), State: "bad"}, {Label: "Read latency", Unit: "ms", Now: f(5), Normal: f(0.5), State: "bad"}}}}}
	pfPool := DiagHop{Key: "pf-pool", Items: []DiagItem{{Name: "p1", Checks: []Check{{Label: "Rebuild traffic", Unit: "MB/s", Now: f(0), State: "ok"}}}}}
	group := DiagHop{Key: "group", Items: []DiagItem{{Name: "SG_APP", Checks: []Check{
		{Label: "Write response", Unit: "ms", Now: f(5), Normal: f(0.5), State: "bad"}, {Label: "IOPS", Unit: "iops", Now: f(900), Normal: f(900), State: "ok"}}}}}
	pool := func(pct float64, state string) DiagHop {
		return DiagHop{Key: "pool", Items: []DiagItem{{Name: "SRP", Sub: "array 0457", Checks: []Check{
			{Label: "Pool response time", Unit: "ms", Now: f(1), Normal: f(1), State: "ok"},
			{Label: "SRP space used", Unit: "%", Now: f(pct), State: state, Note: "SRP_1: past 95% PowerMax allocates space while each new write waits"}}}}}
	}
	for _, c := range []struct {
		name, want string
		hops       []DiagHop
		slowRead   bool
	}{
		{"takeover", "na-takeover", []DiagHop{lunHop, ha(to)}, false},
		{"takeover over a busy WAFL CPU", "na-takeover", []DiagHop{lunHop, where("data"), ha(to), cpu}, false},
		{"pair whole: the CPU", "na-cpu-wafl", []DiagHop{lunHop, where("data"), ha(whole), cpu}, false},
		{"full aggregate, suspends", "na-aggr-full", []DiagHop{lunHop, where("suspend"), ha(full(93, "bad"))}, false},
		{"full aggregate over CP time", "na-aggr-full", []DiagHop{lunHop, where("suspend"), ha(full(93, "bad")), cps}, false},
		{"full aggregate, no write wait: not named", "na-lun-nodetail", []DiagHop{lunHop, ha(full(93, "bad"))}, false},
		{"full aggregate, QoS on top: the limit", "na-throttle", []DiagHop{lunHop, where("throttle"), ha(full(93, "bad"))}, false},
		{"aggregate 87%: CP time", "na-cp-time", []DiagHop{lunHop, where("suspend"), ha(full(87, "warn")), cps}, false},
		{"full SRP, writes slow", "pmax-srp-full", []DiagHop{group, pool(96, "bad")}, false},
		{"SRP 92%: the group", "pmax-group", []DiagHop{group, pool(92, "warn")}, false},
		{"SDC disconnected", "pf-sdc-disconnected", []DiagHop{sdc("bad"), pfVol, pfPool}, false},
		{"SDC connected: the volume", "pf-volume", []DiagHop{sdc("ok"), pfVol, pfPool}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := &Diagnosis{VM: DiagVM{WriteNow: f(7), WriteNormal: f(1), Slow: true, SlowRead: c.slowRead}, Hops: c.hops}
			v := diagVerdict(d)
			if v.Case != c.want {
				t.Fatalf("got %s %q, want %s", v.Case, v.Title, c.want)
			}
			if v.Where == "" {
				t.Errorf("%s has no place in caseWhere", v.Case)
			}
			if c.want == "na-takeover" && !strings.Contains(v.Title, "n2 runs alone") {
				t.Errorf("title %q", v.Title)
			}
		})
	}
}

func TestNATakeovers(t *testing.T) {
	x := &arrState{haState: map[string]float64{
		"c1\x00n1\x00n2\x00up": 1, "c1\x00n2\x00n1\x00taken_over": 1,
		"c1\x00n3\x00n4\x00waiting_for_giveback": 1,
		"c1\x00n5\x00n6\x00up":                   1, "c1\x00n6\x00n5\x00up": 1,
		"c1\x00n7\x00n8\x00up": 1,
	}, haStatus: map[string]float64{"c1/n8": 0, "c1/n5": 1}}
	got := x.naTakeovers([]naLun{{cluster: "c1", node: "n1"}, {cluster: "c1", node: "n3"}, {cluster: "c1", node: "n5"}, {cluster: "c1", node: "n7"}})
	want := map[string]naTakeover{
		"c1/n1": {cluster: "c1", serving: "n1", down: "n2", state: "taken_over"},
		"c1/n3": {cluster: "c1", serving: "n4", down: "n3", state: "waiting_for_giveback", ownDown: true},
		"c1/n7": {cluster: "c1", serving: "n7", down: "n8", state: "down"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s: got %+v, want %+v", k, got[k], w)
		}
	}
}

func TestSRPSpaceChecks(t *testing.T) {
	p := &pmaxDeep{srpUsed: map[string]float64{"a1/SRP_1": 96, "a2/SRP_1": 97, "a2/SRP_2": 50}, srpCap: map[string]float64{"a1/SRP_1": 100, "a2/SRP_1": 100, "a2/SRP_2": 100}}
	if c := p.srpSpaceChecks("a1"); len(c) != 1 || c[0].State != "bad" || !strings.HasPrefix(c[0].Note, "SRP_1:") {
		t.Errorf("a1: %+v", c)
	}
	// Two SRPs, the group's not known: the least full counts.
	if c := p.srpSpaceChecks("a2"); len(c) != 1 || c[0].State != "ok" {
		t.Errorf("a2: %+v", c)
	}
	if c := p.srpSpaceChecks("a3"); c != nil {
		t.Errorf("a3: %+v", c)
	}
}

func TestHAAlertsOf(t *testing.T) {
	ser := []Series{
		{Labels: map[string]string{"cluster": "c1", "node": "n2", "partner": "n1", "state_description": "HA interconnect error"}, Points: [][2]float64{{1, 1}}},
		{Labels: map[string]string{"cluster": "c1", "node": "n2", "partner": "n1", "state_description": "NVRAM log not synchronized"}, Points: [][2]float64{{1, 1}}},
		{Labels: map[string]string{"cluster": "c0", "node": "n9"}, Points: [][2]float64{{1, 1}}},
		{Labels: map[string]string{"cluster": "c1", "node": "n3"}}, // no sample: gone
	}
	got := haAlertsOf(ser)
	if len(got) != 2 || got[0].Node != "n9" || got[1].Why != "HA interconnect error" {
		t.Fatalf("%+v", got)
	}
	if f := haFinding(got[1]); f.Object != "c1/n2" || !strings.Contains(f.Detail, "cannot be taken over by n1 (HA interconnect error)") || f.Refs[0] != "ontap:c1" {
		t.Errorf("%+v", f)
	}
}

// The demo's takeover case shows in the na_ha_no_takeover check: the node
// left running cannot be taken over while its partner is.
func TestDemoHACheck(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Full)
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	vm := httptest.NewServer(&demo.Metrics{E: e})
	t.Cleanup(vm.Close)
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()
	var ck checksResp
	get(t, h, "/api/checks?area=storage", &ck)
	var row *checkRow
	for i := range ck.Checks {
		if ck.Checks[i].ID == haCheckID {
			row = &ck.Checks[i]
		}
	}
	if row == nil || row.Open != 1 {
		t.Fatalf("HA check %+v", row)
	}
	var f struct{ Rows []findingRow }
	get(t, h, "/api/checks/"+haCheckID, &f)
	if len(f.Rows) != 1 || !strings.Contains(f.Rows[0].Detail, "ntap-01-31 cannot be taken over by ntap-01-32") {
		t.Fatalf("rows %+v", f.Rows)
	}
}
