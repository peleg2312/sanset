package api

import (
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/events"
)

// A Dell culprit becomes the verdict's Culprit with the same numbers the
// detail gives (reads + writes for a PowerFlex volume), so diagCulprit keeps
// it and never adds a second number set (case pf-one-loud-volume).
func TestDellCulpritOneNumberSet(t *testing.T) {
	c := &dellCulprit{Kind: "volume", Name: "vol_ds_pf_19", Now: 38000, Norm: 2500, Unit: "IOPS", Share: 51, MB: 605, VM: "pf-app-061", VC: "vcsa-prod-02", Since: 1797115200}
	cu := c.culprit()
	if cu.Kind != "pf-volume" || cu.Now != 38000 || cu.Normal != 2500 || cu.Metric != "IOPS" || cu.VM != "pf-app-061" || cu.Since != c.Since {
		t.Fatalf("culprit %+v", cu)
	}
	d := &Diagnosis{dell: &dellDiag{pfLoud: map[string]*dellCulprit{"pflex-01/SP_ESX": c}}}
	v := &Verdict{State: "cause", Case: "pf-pool-load"}
	dellAfterExplain(d, v)
	if v.Culprit == nil || !strings.Contains(v.Culprit.Text, "38k IOPS") || !strings.Contains(v.Culprit.Text, "since") {
		t.Fatalf("verdict culprit %+v", v.Culprit)
	}
	if l := c.line("the pool's"); !strings.Contains(l, "51% of the pool's IOPS, in") {
		t.Errorf("line %q: want the share's unit before the I/O size", l)
	}
}

// The SRP filled in one step: the runway follows the step, not the 7-day
// pace, and the % uses the capacity of each step (case pm-last-track).
func TestDellSRPRecentJump(t *testing.T) {
	var used, capa [][2]float64
	for i := 0; i < 72; i++ {
		ts := float64(i * 300)
		u, c := 76.0, 100.0
		if i >= 60 {
			u, c = 960, 1000 // the step, and the capacity read anew
		}
		used, capa = append(used, [2]float64{ts, u}), append(capa, [2]float64{ts, c})
	}
	tr := srpTrend{Capacity: 1000, Used: 960, PerDay: 0.08}
	srpRecent(&tr, used, capa)
	if tr.JumpSince != 59*300 || int(tr.JumpFrom) != 76 || tr.JumpSecs != 300 || !tr.JumpHeld {
		t.Errorf("jump %+v, want from 76%% at step 59 within one step, held", tr)
	}
	if tr.Crossed != 60*300 {
		t.Errorf("crossed at %d, want the step's time", tr.Crossed)
	}
	d := &Diagnosis{dell: &dellDiag{srp: map[string]srpTrend{"000197900486/SRP_1": tr}}}
	w := srpTrendWords(d, "PowerMax 000197900486", "SRP_1")
	if !strings.Contains(w, "filled fast: from 76% to 96%") || strings.Contains(w, "at that rate") || !strings.Contains(w, "held at that level") {
		t.Errorf("words %q", w)
	}
	// Slow growth: no jump, the 7-day pace stays.
	tr2 := srpTrend{Capacity: 1000, Used: 960, PerDay: 50}
	srpRecent(&tr2, used[:50], capa[:50])
	if tr2.JumpSince != 0 {
		t.Errorf("no step in the window: %+v", tr2)
	}
}

func TestDellQueueFullLine(t *testing.T) {
	at := time.Date(2026, 12, 12, 22, 26, 0, 0, time.Local)
	evs := []events.Event{
		{Time: at, Kind: events.KQueueFull, NAA: "naa.6000a", Host: "esx-1"},
		{Time: at.Add(time.Minute), Kind: events.KQueueFull, NAA: "naa.6000a", Host: "esx-2"},
		{Time: at, Kind: events.KQueueFull, NAA: "naa.other", Host: "esx-3"},
		{Time: at, Kind: events.KPathDead, NAA: "naa.6000a", Host: "esx-1"},
	}
	hot := 85000.0
	tt := ObjTable{Rows: []ObjRow{{Cells: []ObjCell{{Text: "app-3881"}, {Text: "esx-r84-12"}, {Num: &hot}}}}}
	l, ok := queueFullLine(evs, map[string]bool{"naa.6000a": true}, tt)
	if !ok || !strings.Contains(l.Text, "Hosts logged 2 QUEUE FULL") || !strings.Contains(l.Text, "from 2 hosts, first at 22:26") || !strings.Contains(l.Text, "VM app-3881") {
		t.Errorf("line %+v", l)
	}
	if strings.Contains(l.Text, "not this port") {
		t.Errorf("must not clear the port: %q", l.Text)
	}
	if _, ok := queueFullLine(evs, map[string]bool{"naa.none": true}, tt); ok {
		t.Error("no QUEUE FULL for its devices: no line")
	}
}

func TestDellSRDFFact(t *testing.T) {
	for _, tc := range []struct{ state, group, remote, want string }{
		{"Synchronized", "40", "000197900511", "Synchronized, group 40 to PowerMax 000197900511"},
		{"", "40", "", "group 40 (remote array not reported)"},
		{"Synchronized", "", "", "Synchronized"},
		{"", "", "", "set up (state not reported)"},
	} {
		if got := srdfFactText(tc.state, tc.group, tc.remote); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc, got, tc.want)
		}
	}
}

func TestDellPfVolumeLoadLine(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	ms := []ObjMetric{{Key: "rio", Now: f(4300), Normal: f(300)}, {Key: "wio", Now: f(31700), Normal: f(326)}}
	l, ok := pfVolumeLoadLine(ms, "SP_ESX")
	if !ok || !strings.Contains(l.Text, "36k IOPS, reads + writes") || !strings.Contains(l.Text, "pool SP_ESX") {
		t.Errorf("line %+v %v", l, ok)
	}
	ms[0].Now, ms[1].Now = f(310), f(330)
	if _, ok := pfVolumeLoadLine(ms, "SP_ESX"); ok {
		t.Error("flat volume: no line")
	}
}

// The rebuild verdict names the SDS once, one step to bring it back, and
// the rebuild never begins before the SDS left (case rebuild).
func TestDellAfterCulpritRebuild(t *testing.T) {
	at := time.Date(2026, 12, 12, 22, 30, 0, 0, time.Local).Unix()
	d := &Diagnosis{}
	d.Verdict = Verdict{State: "cause", Case: "pf-rebuild",
		Title:   "PowerFlex is rebuilding data in pool SP_ESX: SDS sds-05 is disconnected; SDS sds-05 is disconnected",
		Detail:  "The pool is rebuilding at 401 MB/s since 22:26 because SDS sds-05 is disconnected.",
		Next:    []string{"Bring SDS sds-05 back (PowerFlex Manager: its node) or replace it.", "Bring SDS sds-05 back (PowerFlex Manager > SDSs) or replace it.", "If users suffer ..."},
		Culprit: &Culprit{Kind: "sds", Name: "sds-05", Detail: "Disconnected", Since: at}}
	dellAfterCulprit(d)
	v := d.Verdict
	if strings.Count(v.Title, "sds-05") != 1 || len(v.Next) != 2 || !strings.Contains(v.Detail, "since 22:30") {
		t.Errorf("verdict %q / %q / %q", v.Title, v.Detail, v.Next)
	}
}

// A PowerFlex client cut off from the MDM: its place is the host, the
// rebalance is the trigger and not the cause, and the step never uses the
// ESXi shell (case pf-out-of-touch).
func TestDellAfterCulpritSDC(t *testing.T) {
	began := time.Date(2026, 12, 12, 22, 30, 0, 0, time.Local).Unix()
	when := "Began at 22:30 (the VM's latency rose from 0.8 to 16 ms); what changed: SDS maintenance mode ended on pflex-01; rebalance started at 22:10 (20 min before)."
	d := &Diagnosis{Hops: []DiagHop{{Key: "pf-pool", Layer: "PowerFlex pool", Status: "suspect", Why: "SP_ESX: Rebalance traffic 70 MB/s"}}}
	d.Verdict = Verdict{State: "cause", Case: "pf-sdc-disconnected", Began: began, When: when, Detail: "Cut off. " + when,
		Also: []string{"PowerFlex pool: SP_ESX: Rebalance traffic 70 MB/s"}}
	dellAfterExplain(d, &d.Verdict)
	dellAfterCulprit(d)
	v := d.Verdict
	if v.Where != whereHost {
		t.Errorf("where %q, want host", v.Where)
	}
	if !strings.Contains(v.When, "the trigger, not the cause") || !strings.Contains(v.When, "not recorded") || !strings.Contains(v.Detail, "At 22:10") {
		t.Errorf("when %q / detail %q", v.When, v.Detail)
	}
	if !strings.Contains(v.Also[0], "not the cause") {
		t.Errorf("also %q", v.Also)
	}
}

func TestDellAlsoTags(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	d := &Diagnosis{Hops: []DiagHop{
		{Key: "fe", Layer: "PowerMax front end", Status: "suspect", Why: "FA-1D: Busy 70%",
			Items: []DiagItem{{Name: "FA-1D", Checks: []Check{{Label: "Busy", Unit: "%", Now: f(70), Normal: f(66), State: "warn"}}}}},
		{Key: "pool", Layer: "PowerMax pool (back end)", Status: "suspect", Why: "SRP: Cache write pending 55%"},
	}}
	v := &Verdict{State: "cause", Case: "pmax-rdf-director", Also: []string{"PowerMax front end: FA-1D: Busy 70%", "PowerMax pool (back end): SRP: Cache write pending 55%", "Who is hurting ..."}}
	dellAlsoTags(d, v)
	if !strings.Contains(v.Also[0], "usual for it (normally 66%)") || !strings.Contains(v.Also[1], "follows from the cause above") || v.Also[2] != "Who is hurting ..." {
		t.Errorf("also %q", v.Also)
	}
}
