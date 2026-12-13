package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/incidents"
	inv "github.com/peleg2312/sanset/internal/investigate"
	"github.com/peleg2312/sanset/internal/topology"
)

// scriptModel plays a fixed investigation: it calls the tools in calls,
// then finish_investigation with report.
type scriptModel struct {
	calls []struct {
		name string
		args map[string]any
	}
	report map[string]any
	saw    []string // what each tool answered
	prompt string
	// before, when set, runs after the tool calls and before the report
	// is sent (it may change report, knowing what the tools answered).
	before func(m *scriptModel)
}

func (m *scriptModel) Name() string { return "script" }
func (m *scriptModel) Extract(context.Context, string, string, Tool) (map[string]any, error) {
	return nil, fmt.Errorf("not used")
}
func (m *scriptModel) Agent(ctx context.Context, system string, turns []ChatTurn, tools []Tool, run ToolRunner) (string, []Step, error) {
	m.prompt = turns[len(turns)-1].Text
	for _, t := range tools {
		if t.Name == "investigate" {
			return "", nil, fmt.Errorf("the model must not get the investigate tool")
		}
	}
	for _, c := range m.calls {
		out, _ := run(ctx, c.name, c.args)
		m.saw = append(m.saw, out)
	}
	if m.before != nil {
		m.before(m)
	}
	out, isErr := run(ctx, "finish_investigation", m.report)
	if isErr {
		return "", nil, fmt.Errorf("finish refused: %s", out)
	}
	return "done", nil, nil
}

func scall(name string, a map[string]any) struct {
	name string
	args map[string]any
} {
	return struct {
		name string
		args map[string]any
	}{name, a}
}

func hyp(id, parent, area, status, why string, ev ...string) map[string]any {
	e := []any{}
	for _, x := range ev {
		e = append(e, x)
	}
	return map[string]any{"id": id, "parent": parent, "area": area, "title": area + " side", "status": status, "why": why, "evidence": e}
}

// TestApplyReport: the guardrail keeps what the evidence shows and removes
// what it does not.
func TestApplyReport(t *testing.T) {
	base := func() *inv.Investigation {
		return &inv.Investigation{
			LeadingCause: "rules lead", Confidence: "medium",
			Evidence: []inv.Evidence{
				{ID: "P1", Title: "Diagnosis", Lines: []string{"Director FA-3D is 92% busy (limit 80%)", "SG_ORA_PROD write 10.4 ms, normal 0.7 ms"}},
				{ID: "T1", Title: "who_is_hurting", Text: `{"Suspects":[{"Name":"SG_ORA_RAC","Rise":3.2}]}`},
				{ID: "T2", Title: "failed", Error: "timeout"},
			},
			Hypotheses: []inv.Hypothesis{{ID: "H1", Area: "array", Title: "rules array", Status: inv.Supported, By: "rules"}},
		}
	}
	cases := []struct {
		name     string
		rep      invReport
		lead     string
		conf     string
		flagged  int
		statuses string // status per model hypothesis
		whyHas   string
	}{
		{name: "all supported",
			rep: invReport{LeadingCause: "Director FA-3D at 92% busy holds SG_ORA_PROD at 10.4 ms.", Confidence: "high",
				Hypotheses: []struct {
					ID, Parent, Area, Title, Status, Why string
					Evidence                             []string
				}{{ID: "H1", Area: "array", Title: "Front end", Status: inv.Supported, Why: "FA-3D is 92% busy (P1); SG_ORA_RAC rose 3.2x (T1).", Evidence: []string{"P1", "T1"}}}},
			lead: "Director FA-3D at 92% busy holds SG_ORA_PROD at 10.4 ms.", conf: "high", statuses: "supported", whyHas: "3.2x"},
		{name: "invented number in why",
			rep: invReport{LeadingCause: "Director FA-3D is busy.", Confidence: "medium",
				Hypotheses: []struct {
					ID, Parent, Area, Title, Status, Why string
					Evidence                             []string
				}{{ID: "H1", Area: "fabric", Title: "Fabric", Status: inv.RuledOut, Why: "TxWait on mds-a-02 fc1/3 is 47%. Nothing else.", Evidence: []string{"P1"}}}},
			lead: "Director FA-3D is busy.", conf: "medium", flagged: 1, statuses: "ruled_out", whyHas: "Nothing else."},
		{name: "invented lead",
			rep:  invReport{LeadingCause: "Pool SRP_9 is 97% full.", Confidence: "high"},
			lead: "rules lead", conf: "low", flagged: 1},
		{name: "bad evidence ids",
			rep: invReport{LeadingCause: "The front end.", Confidence: "low",
				Hypotheses: []struct {
					ID, Parent, Area, Title, Status, Why string
					Evidence                             []string
				}{{ID: "H1", Area: "host", Title: "Host", Status: inv.Supported, Why: "Its HBAs are fine.", Evidence: []string{"T9", "T2"}}}},
			lead: "The front end.", conf: "low", flagged: 1, statuses: "unknown", whyHas: "No valid evidence"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := base()
			applyReport(in, &c.rep, evidenceTexts(in))
			if in.LeadingCause != c.lead || in.Confidence != c.conf || len(in.Flagged) != c.flagged {
				t.Errorf("lead %q %s, flagged %+v", in.LeadingCause, in.Confidence, in.Flagged)
			}
			var st []string
			for _, h := range in.Hypotheses {
				if h.By == "model" {
					st = append(st, h.Status)
					if c.whyHas != "" && !strings.Contains(h.Why, c.whyHas) {
						t.Errorf("why %q, want %q in it", h.Why, c.whyHas)
					}
					if strings.Contains(h.Why, "47%") {
						t.Errorf("invented number kept: %q", h.Why)
					}
				}
			}
			if strings.Join(st, ",") != c.statuses {
				t.Errorf("statuses %v, want %s", st, c.statuses)
			}
			if c.statuses != "" && in.Hypotheses[len(in.Hypotheses)-1].ID != "R1" {
				t.Errorf("rules tree not kept under the model's: %+v", in.Hypotheses)
			}
		})
	}
}

// TestInvestigateLoopBudget: at most 12 tool calls, each answer tagged with
// its evidence id, and the report is taken from finish_investigation.
func TestInvestigateLoopBudget(t *testing.T) {
	s := &Server{Snaps: &Snapshots{}}
	s.Handler()
	m := &scriptModel{report: map[string]any{"leading_cause": "x", "confidence": "low", "hypotheses": []any{}}}
	for i := 0; i < 14; i++ {
		m.calls = append(m.calls, scall("sources", map[string]any{}))
	}
	in := &inv.Investigation{ID: "INV-1", Title: "t", Evidence: []inv.Evidence{{ID: "P1", Title: "window"}}}
	rep, tools, calls, err := s.investigateModel(context.Background(), m, in, func(string) {})
	if err != nil || rep == nil || calls != invMaxCalls || len(tools) != invMaxCalls {
		t.Fatalf("rep %v calls %d tools %d err %v", rep, calls, len(tools), err)
	}
	if !strings.HasPrefix(m.saw[0], "[T1] ") || !strings.Contains(m.saw[13], "budget used up") {
		t.Errorf("answers: %q ... %q", m.saw[0], m.saw[13])
	}
	if !strings.Contains(m.prompt, "[P1] window") {
		t.Errorf("prompt has no pack: %s", m.prompt)
	}
}

// TestInvestigationsDemo: on the demo estate, a ticket about the planted
// slow Oracle VM gets the busy front end as leading cause without a model;
// with a scripted model the loop runs, a made-up number is removed, the
// result is saved and the MCP tool returns it.
func TestInvestigationsDemo(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	dm := &demo.Metrics{E: e, NoBaselines: true}
	vm := httptest.NewServer(dm)
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	store := &MemStore{}
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL},
		Incidents:      &IncidentConf{Engine: &incidents.Engine{Store: &MemStore{}, Self: "api-0"}},
		Investigations: &InvestigateConf{Book: &inv.Book{Store: store}}}
	h := srv.Handler()
	wait := func(id string) *inv.Investigation {
		t.Helper()
		for i := 0; i < 600; i++ {
			x, err := srv.Investigation(context.Background(), id)
			if err != nil {
				t.Fatal(err)
			}
			if x != nil && (x.State == inv.Done || x.State == inv.Failed) {
				return x
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("%s did not finish", id)
		return nil
	}
	post := func(body string) string {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/investigations", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		var out struct{ ID string }
		if rec.Code != 202 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("post: %d %s", rec.Code, rec.Body.String())
		}
		return out.ID
	}

	// Without a model: SANset's rules only.
	x := wait(post(`{"Text":"users say ora-prod-db71 is slow, worst in the last hour"}`))
	if x.Model != "" || len(x.Objects) == 0 || x.Objects[0].Name != "ora-prod-db71" || !strings.Contains(x.LeadingCause, "front end") {
		t.Fatalf("rules only: %+v lead %q", x.Objects, x.LeadingCause)
	}
	tools := map[string]bool{}
	for _, ev := range x.Evidence {
		tools[ev.Tool] = true
		if ev.Tool == "recent_changes" && !strings.HasPrefix(ev.Link, "/history?related=vm%3A") || ev.Tool == "peer_outliers" && ev.Link == "/" {
			t.Errorf("%s links %q: want the object's own view", ev.Tool, ev.Link)
		}
	}
	for _, want := range []string{"vm", "diagnose_vm", "who_is_hurting", "recent_changes", "query_range", "list_incidents", "peer_outliers"} {
		if !tools[want] {
			t.Errorf("context pack has no %s: %v", want, tools)
		}
	}
	areas := map[string]string{}
	for _, hy := range x.Hypotheses {
		if hy.Parent == "" {
			areas[hy.Area] = hy.Status
		}
	}
	if areas["array"] != inv.Supported || areas["change"] == "" {
		t.Errorf("rules tree: %+v", areas)
	}
	var list struct{ Rows []inv.Row }
	if get(t, h, "/api/investigations", &list); len(list.Rows) != 1 || list.Rows[0].State != inv.Done {
		t.Fatalf("list: %+v", list.Rows)
	}

	// A past window: no diagnosis (it reads now), latency over the window instead.
	past := wait(post(`{"Kind":"vm","Name":"ora-prod-db71","From":"` + time.Now().Add(-26*time.Hour).UTC().Format(time.RFC3339) +
		`","To":"` + time.Now().Add(-24*time.Hour).UTC().Format(time.RFC3339) + `"}`))
	for _, ev := range past.Evidence {
		if ev.Tool == "diagnose_vm" {
			t.Errorf("past window ran the now diagnosis")
		}
	}
	if len(past.Unknowns) < 2 {
		t.Errorf("past window unknowns: %v", past.Unknowns)
	}

	// With a scripted model that tests two hypotheses and makes up a number.
	m := &scriptModel{
		calls: []struct {
			name string
			args map[string]any
		}{
			scall("who_is_hurting", map[string]any{"kind": "vm", "name": "ora-prod-db71"}),
			scall("fabric_congestion", map[string]any{}),
		},
		report: map[string]any{
			"leading_cause": "The front end of 000197900412 is saturated (see P4).",
			"confidence":    "high",
			"summary":       "The array front end is the cause. Fabric ports show 63% TxWait.",
			"hypotheses": []any{
				hyp("H1", "", "array", inv.Supported, "The diagnosis names the front end (P4).", "P4", "T1"),
				hyp("H2", "", "fabric", inv.RuledOut, "Congestion answer read (T2).", "T2"),
				hyp("H3", "", "host", inv.Supported, "HBA queue at 512 on esx-r99-99.", "T7"),
			},
			"unknowns":   []any{"Per-path I/O."},
			"next_steps": []any{"Ask who ran a backup on SG_ORA_RAC."},
		},
	}
	// The made-up number must be one the evidence does not hold. The tools
	// answer thousands of numbers that change with the clock (port use 0.63
	// at 23:00 supported "63%"), so: two decimals (only an evidence number
	// within 0.005 holds it), and one the answers so far lack.
	madeUp := ""
	m.before = func(m *scriptModel) {
		ev := append([]string{m.prompt}, m.saw...)
		for n := 63; n < 100 && madeUp == ""; n++ {
			if s := fmt.Sprintf("Fabric ports show %d.37%% TxWait.", n); len(inv.Check(s, ev)) > 0 {
				madeUp = fmt.Sprintf("%d.37%%", n)
				m.report["summary"] = "The array front end is the cause. " + s
			}
		}
	}
	srv.AI = NewAssistant(m)
	y := wait(post(`{"Text":"ora-prod-db71 slow"}`))
	if y.Model != "script" || y.Calls != 2 || y.ModelErr != "" {
		t.Fatalf("model run: model %q calls %d err %q", y.Model, y.Calls, y.ModelErr)
	}
	if !strings.Contains(y.LeadingCause, "000197900412") || y.Confidence != "high" {
		t.Errorf("lead %q %s", y.LeadingCause, y.Confidence)
	}
	if madeUp == "" {
		t.Fatal("every percentage tried is in the evidence")
	}
	if strings.Contains(y.Summary, madeUp) || !strings.Contains(y.Summary, "front end") {
		t.Errorf("summary kept a made-up number: %q", y.Summary)
	}
	var h3 *inv.Hypothesis
	for i := range y.Hypotheses {
		if y.Hypotheses[i].ID == "H3" {
			h3 = &y.Hypotheses[i]
		}
	}
	if h3 == nil || h3.Status != inv.Unknown || strings.Contains(h3.Why, "512") {
		t.Errorf("H3: %+v", h3)
	}
	if len(y.Flagged) < 2 {
		t.Errorf("flagged: %+v", y.Flagged)
	}
	// Saved for every replica: a second server on the same store reads it.
	other := &Server{Investigations: &InvestigateConf{Book: &inv.Book{Store: store}}}
	if z, _ := other.Investigation(context.Background(), y.ID); z == nil || z.State != inv.Done || len(z.Flagged) != len(y.Flagged) {
		t.Errorf("not shared: %+v", z)
	}
	// The MCP tool reads it as Markdown.
	srv.AI = nil
	md, isErr, err := srv.RunTool(context.Background(), "investigate", map[string]any{"id": y.ID})
	if err != nil || isErr || !strings.Contains(md, "Leading cause") || !strings.Contains(md, "## Hypotheses") {
		t.Errorf("tool: %v %v %s", err, isErr, md)
	}
	// Ask: "investigate ..." starts one.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/ai/ask", strings.NewReader(`{"Question":"investigate ora-prod-db71 slow since 14:00"}`))
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(rec, req)
	var ask askResp
	if json.Unmarshal(rec.Body.Bytes(), &ask); ask.Investigation == "" {
		t.Fatalf("ask: %s", rec.Body.String())
	}
	wait(ask.Investigation)
}

// TestHistoryLink: "What changed on the path" opens What changed filtered
// the way recent_changes read it.
func TestHistoryLink(t *testing.T) {
	cases := []struct {
		since string
		a     map[string]any
		want  string
	}{
		{"1h", map[string]any{"vm": "db71", "vcenter": "vc1"}, "/history?related=vm%3Avc1%2Fdb71&since=24h"},
		{"7d", map[string]any{"host": "esx1", "vcenter": "vc1"}, "/history?related=host%3Avc1%2Fesx1&since=7d"},
		{"24h", map[string]any{"vm": "db71"}, "/history?q=db71&since=24h"},
		{"30d", map[string]any{"naa": "NAA.600A"}, "/history?related=lun%3Anaa.600a&since=30d"},
		{"6h", map[string]any{"switch": "mds-a1"}, "/history?related=switch%3Amds-a1&since=24h"},
		{"7d", map[string]any{"query": "SG_ORA"}, "/history?q=SG_ORA&since=7d"},
		{"7d", map[string]any{}, "/history?since=7d"},
	}
	for _, c := range cases {
		if got := historyLink(c.since, c.a); got != c.want {
			t.Errorf("%v: %s, want %s", c.a, got, c.want)
		}
	}
}

// The daily run belongs to the replica that computes incidents: not to a
// replica that does not, and not to all of them while nobody does.
func TestDailyInvestigationsOnlyForOwner(t *testing.T) {
	ctx := context.Background()
	eng := &incidents.Engine{Store: &MemStore{}, Self: "api-0"}
	srv := &Server{Incidents: &IncidentConf{Engine: eng}, Investigations: &InvestigateConf{Book: &inv.Book{Store: &MemStore{}}}}
	now := time.Now()
	if srv.dailyInvestigations(ctx, now) {
		t.Error("ran with nobody holding the lease")
	}
	if _, err := eng.Update(ctx, func(st *incidents.State) (bool, error) {
		st.Owner, st.OwnerUntil = "api-1", now.Add(time.Minute)
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if srv.dailyInvestigations(ctx, now) {
		t.Error("ran on a replica that is not the owner")
	}
	if _, err := eng.Update(ctx, func(st *incidents.State) (bool, error) { eng.Claim(st, now); return true, nil }); err != nil {
		t.Fatal(err)
	}
	if !srv.dailyInvestigations(ctx, now) {
		t.Error("the owner did not run it")
	}
}
