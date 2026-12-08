package api

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestStepDevIDs(t *testing.T) {
	for _, c := range []struct {
		in   string
		want []string
	}{
		{"Move 12 devices 1FA34-1FA37 from SG_A", []string{"1FA34", "1FA35", "1FA36", "1FA37"}},
		{"devs 00A3F, 00A40 and 00a41", []string{"00A3F", "00A40", "00A41"}},
		{"Reboot ABCDE and FACED", nil}, // words, not device IDs
		{"naa.60000970000197900523534630303031 only", nil},
		{"00A30 to 00A32", []string{"00A30", "00A31", "00A32"}},
	} {
		got := stepDevIDs(c.in)
		if strings.Join(got, ",") != strings.Join(c.want, ",") {
			t.Errorf("%q: %v, want %v", c.in, got, c.want)
		}
	}
}

func TestStepSGs(t *testing.T) {
	sgs := map[string][]string{"sg_fin_01": {"arr1/SG_FIN_01"}, "sg_fin_02": {"arr1/SG_FIN_02"}}
	got := stepSGs("Move 12 LUNs from SG_FIN_01 to SG_FIN_02", sgs)
	if len(got) != 2 || got[0] != (sgMention{"arr1/SG_FIN_01", "from"}) || got[1] != (sgMention{"arr1/SG_FIN_02", "to"}) {
		t.Fatalf("roles: %+v", got)
	}
	if got := stepSGs("Add 2 devices into the group SG_FIN_02", sgs); len(got) != 1 || got[0].Role != "to" {
		t.Fatalf("into: %+v", got)
	}
}

func TestSGVerdict(t *testing.T) {
	from, to := sgMention{"a/SG_1", "from"}, sgMention{"a/SG_2", "to"}
	dev := func(id string, sgs ...string) topology.DevSG { return topology.DevSG{Array: "a", DevID: id, SGs: sgs} }
	for _, c := range []struct {
		name, text string
		sgs        []sgMention
		devs       []topology.DevSG
		missing    []string
		rows       []topology.Change
		verdict    string
		detail     string
	}{
		{"all moved", "move 2 devs from SG_1 to SG_2", []sgMention{from, to}, []topology.DevSG{dev("00A01", "SG_2"), dev("00A02", "SG_2")}, nil, nil, "done", "2 of 2 LUNs moved"},
		{"one left", "move from SG_1 to SG_2", []sgMention{from, to}, []topology.DevSG{dev("00A01", "SG_2"), dev("00A3F", "SG_1")}, nil, nil, "partly", "1 of 2 LUNs moved; 00A3F still in SG_1"},
		{"in both is not moved", "move from SG_1 to SG_2", []sgMention{from, to}, []topology.DevSG{dev("00A01", "SG_1", "SG_2")}, nil, nil, "not done", "0 of 1"},
		{"add keeps source", "add 00A01 to SG_2", []sgMention{{"a/SG_2", "to"}}, []topology.DevSG{dev("00A01", "SG_1", "SG_2")}, nil, nil, "done", "1 of 1 LUNs added"},
		{"missing device", "move from SG_1 to SG_2", []sgMention{from, to}, []topology.DevSG{dev("00A01", "SG_2")}, []string{"00A09"}, nil, "partly", "not in the snapshot: 00A09"},
		{"remove", "remove 00A01 from SG_1", []sgMention{from}, []topology.DevSG{dev("00A01")}, nil, nil, "done", "1 of 1 LUNs removed"},
		{"count from history", "move 12 LUNs from SG_1 to SG_2", []sgMention{from, to}, nil, nil,
			[]topology.Change{{Kind: "sg", Action: "LUNs added", Detail: "11 LUNs added to storage group SG_2 on a: 1, 2"}}, "partly", "11 of 12 LUNs added to SG_2"},
		{"nothing in history", "move 12 LUNs from SG_1 to SG_2", []sgMention{from, to}, nil, nil, nil, "not done", "No LUNs added to SG_2"},
	} {
		v, d := sgVerdict(c.text, c.sgs, c.devs, c.missing, c.rows)
		if v != c.verdict || !strings.Contains(d, c.detail) {
			t.Errorf("%s: %s %q, want %s %q", c.name, v, d, c.verdict, c.detail)
		}
	}
}

func TestRemoveVerdict(t *testing.T) {
	v, d := removeVerdict([]string{"n1", "n2", "n3"}, map[string]int{"n2": 4})
	if v != "partly" || !strings.Contains(d, "2 of 3") || !strings.Contains(d, "n2 still seen by 4 hosts") {
		t.Errorf("%s %s", v, d)
	}
	if v, _ := removeVerdict([]string{"n1"}, map[string]int{}); v != "done" {
		t.Errorf("gone LUN: %s", v)
	}
}

func TestPickQuiet(t *testing.T) {
	var load [168]float64
	for h := range load {
		load[h] = 1
		if hr := h % 24; hr >= 1 && hr < 5 {
			load[h] = 0.3 // quiet every night 01:00-05:00
		}
	}
	load[2*24+2] = 0.1 // Tuesday 02:00 is the quietest hour of all
	load[2*24+3] = 0.1
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.Local) // a Monday
	got := pickQuiet(load, now)
	if len(got) != 3 {
		t.Fatalf("windows: %+v", got)
	}
	if got[0].Start.Weekday() != time.Tuesday || got[0].Start.Hour() < 1 || got[0].End.Hour() > 5 || got[0].LoadPct > 30 {
		t.Errorf("quietest: %+v", got[0])
	}
	for _, w := range got {
		if h := w.End.Sub(w.Start).Hours(); h < 2 || h > 4 || !w.Start.After(now) || w.Start.After(now.Add(7*24*time.Hour)) {
			t.Errorf("window %+v", w)
		}
	}
	var flat [168]float64
	for h := range flat {
		flat[h] = math.NaN()
	}
	if pickQuiet(flat, now) != nil {
		t.Errorf("no data gives no window")
	}
}

func TestPlanGapsText(t *testing.T) {
	n := &topology.PlanNames{Switches: map[string]string{"mds-a-01": "mds-a-01", "mds-b-01": "mds-b-01"},
		Fabric: map[string]string{"mds-a-01": "A", "mds-b-01": "B"}, Fabrics: map[string]string{"a": "A", "b": "B"}}
	for _, c := range []struct {
		name, text string
		want       []string
	}{
		{"a then b, no wait, no rollback", "1. firmware mds-a-01\n2. firmware mds-b-01", []string{"fabric-wait", "rollback"}},
		{"wait line in between", "1. firmware mds-a-01\nWait until all paths are up on fabric A\n2. firmware mds-b-01\nRollback: old image", nil},
		{"same fabric twice", "1. firmware mds-a-01\n2. reload mds-a-01\nback out: old image", nil},
	} {
		steps := parsePlan(c.text, n)
		var got []string
		for _, g := range gapsNoTopo(n, c.text, steps) {
			got = append(got, g.Kind)
		}
		if strings.Join(got, ",") != strings.Join(c.want, ",") {
			t.Errorf("%s: %v, want %v (steps %+v)", c.name, got, c.want, steps)
		}
	}
}

// gapsNoTopo runs the text-only gap checks (fabric wait, rollback).
func gapsNoTopo(n *topology.PlanNames, text string, steps []PlanStep) []PlanGap {
	var out []PlanGap
	lines := strings.Split(text, "\n")
	prev := -1
	for i, st := range steps {
		fb := stepFabrics(st, n)
		if len(fb) == 0 {
			continue
		}
		if prev >= 0 && strings.Join(stepFabrics(steps[prev], n), "") != strings.Join(fb, "") && !waitBetween(lines, steps, prev, i) {
			out = append(out, PlanGap{Kind: "fabric-wait"})
		}
		prev = i
	}
	if !rollbackRe.MatchString(text) {
		out = append(out, PlanGap{Kind: "rollback"})
	}
	return out
}

// followDemo is a demo estate with its week of change history, and the
// demo's saved plans.
func followDemo(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	if testing.Short() {
		t.Skip("builds a demo estate with history")
	}
	sc := demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400}
	db := filepath.Join(t.TempDir(), "topology.db")
	now := time.Now().Truncate(time.Minute)
	ctx := context.Background()
	for _, p := range demo.Past(now) {
		past := demo.Build(sc)
		p.Shape(past)
		past.Inputs.At = p.At
		if _, err := topology.Build(ctx, db, past.Exports, past.Inputs); err != nil {
			t.Fatal(err)
		}
	}
	e := demo.Build(sc)
	e.Inputs.At = now
	if _, err := topology.Build(ctx, db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	dm := &demo.Metrics{E: e}
	s := &Server{Snaps: snaps, Metrics: &VMClient{URL: "http://metrics.test", Direct: dm}}
	s.Plans = &PlanBook{Store: &MemStore{}, Seed: func() []SavedPlan {
		var out []SavedPlan
		for _, p := range e.SamplePlans(now, now) {
			out = append(out, SavedPlan{ID: p.ID, Ticket: p.Ticket, Text: p.Text, From: p.From, To: p.To, By: p.By})
		}
		return out
	}}
	return s, s.Handler()
}

func TestFollowUpDemo(t *testing.T) {
	s, h := followDemo(t)
	ctx := context.Background()
	rep, err := s.VerifyChange(ctx, "CHG0012377")
	if err != nil {
		t.Fatal(err)
	}
	if rep.Status != "ended" || len(rep.Steps) != 2 {
		t.Fatalf("report: %+v", rep)
	}
	if st := rep.Steps[0]; st.Verdict != "partly" || !strings.Contains(st.Detail, "11 of 12 LUNs moved") || !strings.Contains(st.Detail, "1FA3F still in SG_FIN_01") {
		t.Errorf("SG move: %+v", st)
	}
	if st := rep.Steps[1]; st.Verdict != "no trace" {
		t.Errorf("SFP swap: %+v", st)
	}
	zone := false
	for _, c := range rep.Unplanned {
		if c.Kind == topology.ChangeZone && strings.Contains(c.Detail, "z_tmp_fin_migration") {
			zone = true
		}
	}
	if !zone {
		t.Errorf("unplanned zone on fabric A missing: %+v", rep.Unplanned)
	}
	if rep.Worst != "partly" || !strings.Contains(rep.Summary, "1 partly") {
		t.Errorf("summary %q worst %s", rep.Summary, rep.Worst)
	}
	for _, g := range rep.Gaps {
		if g.Kind == "rollback" {
			t.Errorf("the FIN plan has a rollback line: %+v", g)
		}
	}

	// The NX-OS plan has every kind of gap but a rebuild.
	nx, err := s.VerifyChange(ctx, "demo-nxos")
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, g := range nx.Gaps {
		kinds[g.Kind] = g.Text
	}
	for _, k := range []string{"fabric-wait", "rollback", "pf-same-domain", "only-path", "overlap"} {
		if kinds[k] == "" {
			t.Errorf("gap %s missing: %+v", k, nx.Gaps)
		}
	}
	if !strings.Contains(kinds["only-path"], "esx-r07-15") || !strings.Contains(kinds["overlap"], "CHG0012433") {
		t.Errorf("gap texts: %v", kinds)
	}
	if nx.Status != "scheduled" {
		t.Errorf("status %s", nx.Status)
	}

	// The list carries the follow-up of ended plans.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/plans", nil))
	var list struct{ Plans []PlanRow }
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Plans) != 3 {
		t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
	}
	for _, p := range list.Plans {
		if p.Ticket == "CHG0012377" && (p.Worst != "partly" || p.Result == "") {
			t.Errorf("list row: %+v", p)
		}
	}

	// Save a plan through the API, check it, then delete it.
	from := time.Now().Add(72 * time.Hour).Truncate(time.Hour)
	body, _ := json.Marshal(map[string]any{"Ticket": "CHG1", "Text": "1. Reboot mds-a-03\n2. Reboot mds-b-03", "From": from, "To": from.Add(2 * time.Hour)})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/plans", strings.NewReader(string(body))))
	var saved struct {
		Plan  SavedPlan
		Check PlanResp
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &saved); err != nil || rec.Code != 200 || len(saved.Plan.Steps) != 2 {
		t.Fatalf("save: %d %s", rec.Code, rec.Body.String())
	}
	if len(saved.Check.Gaps) == 0 || saved.Check.Quiet == nil || len(saved.Check.Quiet.Windows) == 0 {
		t.Errorf("check on save: gaps %+v quiet %+v", saved.Check.Gaps, saved.Check.Quiet)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("DELETE", "/api/plans/"+saved.Plan.ID, nil))
	if rec.Code != 200 {
		t.Errorf("delete: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/plans", strings.NewReader(`{"Ticket":"","Text":"x"}`)))
	if rec.Code != 400 {
		t.Errorf("no ticket: %d", rec.Code)
	}
}
