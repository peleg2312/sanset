package api

import (
	"context"
	"errors"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/incidents"
	inv "github.com/peleg2312/sanset/internal/investigate"
)

func TestInHours(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 12, 12, h, m, 0, 0, time.Local) }
	cases := []struct {
		spec string
		t    time.Time
		want bool
	}{
		{"", at(3, 0), true},
		{"07:00-19:00", at(7, 0), true},
		{"07:00-19:00", at(18, 59), true},
		{"07:00-19:00", at(19, 0), false},
		{"07:00-19:00", at(2, 0), false},
		{"22:00-06:00", at(23, 30), true},
		{"22:00-06:00", at(5, 0), true},
		{"22:00-06:00", at(12, 0), false},
	}
	for _, c := range cases {
		if got := inHours(c.spec, c.t); got != c.want {
			t.Errorf("inHours(%q, %s) = %v", c.spec, c.t.Format("15:04"), got)
		}
	}
	for _, bad := range []string{"7-19", "07:00", "x-y"} {
		if validHours(bad) {
			t.Errorf("validHours(%q) = true", bad)
		}
	}
}

func TestDeniedSet(t *testing.T) {
	d := deniedSet([]string{"brain", "query_metrics"})
	for _, x := range []string{"brain_call", "brain_read", "query_metrics"} {
		if !d[x] {
			t.Errorf("%s not denied", x)
		}
	}
	if d["diagnose_vm"] {
		t.Error("diagnose_vm denied")
	}
}

// countModel counts calls and spends tokens like the real client.
type countModel struct {
	name  string
	calls int
	saw   []string // tool names offered
	ran   []string // tool answers
}

func (m *countModel) Name() string { return m.name }
func (m *countModel) Extract(ctx context.Context, _, _ string, _ Tool) (map[string]any, error) {
	m.calls++
	AddUsage(ctx, 1000, 100)
	return map[string]any{}, nil
}
func (m *countModel) Agent(ctx context.Context, _ string, _ []ChatTurn, tools []Tool, run ToolRunner) (string, []Step, error) {
	m.calls++
	for _, t := range tools {
		m.saw = append(m.saw, t.Name)
	}
	txt, _ := run(ctx, "brain_call", nil)
	m.ran = append(m.ran, txt)
	AddUsage(ctx, 1000, 100)
	return "ok", nil, nil
}

func TestGovernor(t *testing.T) {
	aiLedger = aiLedgerT{}
	defer func() { aiLedger = aiLedgerT{} }()
	fg, bg := &countModel{name: "big"}, &countModel{name: "small"}
	s := &Server{}
	s.aiConf = &config.AI{TokensPerDay: 3000, DeniedTools: []string{"live"}, Background: config.AIBackground{TokensPerDay: 1000}}
	g := s.governed(fg, bg)
	ctx := context.Background()
	tools := []Tool{{Name: "brain_call"}, {Name: "diagnose_vm"}}
	run := func(context.Context, string, map[string]any) (string, bool) { return "ran", false }

	// Asked: the main model, without the denied tool, which is refused if called.
	if _, _, err := g.Agent(ctx, "", nil, tools, run); err != nil {
		t.Fatal(err)
	}
	if fg.calls != 1 || bg.calls != 0 {
		t.Fatalf("asked call went to fg=%d bg=%d", fg.calls, bg.calls)
	}
	if strings.Join(fg.saw, ",") != "diagnose_vm" {
		t.Errorf("tools offered %v, want only diagnose_vm", fg.saw)
	}
	if !strings.Contains(fg.ran[0], "does not let the AI read brain_call") {
		t.Errorf("denied tool ran: %q", fg.ran[0])
	}
	// Background: the small model, until its 1000 tokens are spent.
	bctx := withBackground(ctx)
	if _, _, err := g.Agent(bctx, "", nil, tools, run); err != nil {
		t.Fatal(err)
	}
	if bg.calls != 1 {
		t.Fatalf("background call did not use the background model")
	}
	if _, _, err := g.Agent(bctx, "", nil, tools, run); err == nil || !strings.Contains(err.Error(), "background tokens") {
		t.Fatalf("background cap not applied: %v", err)
	}
	if got := modelNameFor(bctx, g); got != "small" {
		t.Errorf("background model name %q", got)
	}
	// Asked calls go on until the pod's 3000 tokens are spent.
	if _, err := g.Extract(ctx, "", "", Tool{}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Extract(ctx, "", "", Tool{}); err == nil || !strings.HasPrefix(err.Error(), errAIBudgetPrefix) {
		t.Fatalf("daily cap not applied: %v", err)
	}
	s.AI = &Assistant{Model: g}
	if s.aiOn(FeatAsk) {
		t.Error("aiOn with today's tokens spent")
	}
	// Background off.
	aiLedger = aiLedgerT{}
	s.aiConf.Background.Off = true
	if _, _, err := g.Agent(bctx, "", nil, tools, run); err == nil {
		t.Error("background ran while off")
	}
	if _, _, err := g.Agent(ctx, "", nil, tools, run); err != nil {
		t.Errorf("asked call refused while only background is off: %v", err)
	}
}

func TestCheckAIDuty(t *testing.T) {
	ok := &config.AIOverlay{DeniedTools: []string{"brain", "query_metrics", "brain"}, Background: &config.AIBackground{Investigate: "warn", PerHour: 5, Hours: "07:00 - 19:00"}}
	if err := checkAIDuty(ok); err != nil {
		t.Fatal(err)
	}
	if len(ok.DeniedTools) != 2 || ok.Background.Hours != "07:00-19:00" {
		t.Errorf("not cleaned: %+v %+v", ok.DeniedTools, ok.Background)
	}
	for _, bad := range []*config.AIOverlay{
		{DeniedTools: []string{"rm_rf"}},
		{TokensPerDay: -5},
		{Background: &config.AIBackground{Investigate: "all"}},
		{Background: &config.AIBackground{Hours: "morning"}},
		{Background: &config.AIBackground{PerHour: 99}},
	} {
		if checkAIDuty(bad) == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestNextSeen(t *testing.T) {
	t0 := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	a := nextSeen(nil, t0, 2, []string{"vc1/a", "vc1/b"})
	if !a.Changed.Equal(t0) || a.Count != 2 {
		t.Fatalf("first: %+v", a)
	}
	b := nextSeen(a, t0.Add(15*time.Minute), 2, []string{"vc1/a", "vc1/b"})
	if !b.Changed.Equal(t0) {
		t.Errorf("unchanged list marked changed: %+v", b)
	}
	c := nextSeen(b, t0.Add(30*time.Minute), 3, []string{"vc1/a", "vc1/c", "vc1/d"})
	if c.Prev != 2 || c.Gone != 1 || strings.Join(c.New, ",") != "vc1/c,vc1/d" || !c.Changed.Equal(t0.Add(30*time.Minute)) {
		t.Errorf("change: %+v", c)
	}
	d := nextSeen(c, t0.Add(45*time.Minute), 3, []string{"vc1/a", "vc1/c", "vc1/d"})
	if strings.Join(d.New, ",") != "vc1/c,vc1/d" || d.Prev != 2 {
		t.Errorf("the last change is not kept: %+v", d)
	}
}

func TestRowNames(t *testing.T) {
	n, names := rowNames(map[string]any{"Total": float64(7), "Rows": []any{
		map[string]any{"Name": "web-01", "VC": "vc01"}, map[string]any{"NAA": "60000970000197900123533030303141"}, map[string]any{"x": 1},
	}})
	if n != 7 || strings.Join(names, ",") != "vc01/web-01,60000970000197900123533030303141" {
		t.Errorf("got %d %v", n, names)
	}
}

func TestAutoInvestigate(t *testing.T) {
	ctx := context.Background()
	aiLedger = aiLedgerT{}
	now := time.Now()
	eng := &incidents.Engine{Store: &MemStore{}, Self: "api-0"}
	mk := func(id, sev string, age time.Duration) *incidents.Incident {
		return &incidents.Incident{ID: id, Severity: sev, Start: now.Add(-age), Title: id}
	}
	if _, err := eng.Update(ctx, func(st *incidents.State) (bool, error) {
		eng.Claim(st, now)
		st.Incidents = append(st.Incidents,
			mk("INC-crit-new", "crit", 10*time.Minute),
			mk("INC-crit-blip", "crit", time.Minute),
			mk("INC-crit-old", "crit", 9*time.Hour),
			mk("INC-warn", "warn", 20*time.Minute),
			mk("INC-crit-2", "crit", 30*time.Minute),
			mk("INC-crit-3", "crit", 40*time.Minute))
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	book := &inv.Book{Store: &MemStore{}}
	if err := book.Save(ctx, &inv.Investigation{ID: "x", Request: inv.Request{Incident: "INC-crit-3", By: "gilad"}, Created: now}); err != nil {
		t.Fatal(err)
	}
	s := &Server{Incidents: &IncidentConf{Engine: eng}, Investigations: &InvestigateConf{Book: book}}
	s.aiConf = &config.AI{Background: config.AIBackground{PerHour: 1}}
	s.AI = &Assistant{Model: s.governed(&countModel{name: "m"}, nil)}
	// Hold the queue: the test checks the choice, not the run.
	s.Investigations.once.Do(func() {
		s.Investigations.queue = make(chan *inv.Investigation, invQueueMax)
		s.Investigations.live = map[string]*inv.Investigation{}
	})
	got := s.autoInvestigate(ctx, now)
	if strings.Join(got, ",") != "INC-crit-new" && strings.Join(got, ",") != "INC-crit-2" {
		t.Fatalf("started %v, want one new critical incident (per_hour 1)", got)
	}
	// The cap counts what is still queued: nothing more this hour.
	if err := book.Save(ctx, &inv.Investigation{ID: "y", Request: inv.Request{Incident: got[0], By: aiDutyBy}, Created: now}); err != nil {
		t.Fatal(err)
	}
	if more := s.autoInvestigate(ctx, now); len(more) != 0 {
		t.Errorf("past the hourly cap: %v", more)
	}
	s.aiConf.Background = config.AIBackground{Investigate: "warn", PerHour: 10}
	more := s.autoInvestigate(ctx, now)
	want := map[string]bool{"INC-warn": true, "INC-crit-new": true, "INC-crit-2": true}
	delete(want, got[0])
	for _, id := range more {
		if !want[id] {
			t.Errorf("investigated %s", id)
		}
		delete(want, id)
	}
	if len(want) != 0 {
		t.Errorf("not investigated: %v", want)
	}
	s.aiConf.Background.Investigate = "off"
	if x := s.autoInvestigate(ctx, now.Add(time.Hour)); len(x) != 0 {
		t.Errorf("ran while off: %v", x)
	}
}

func TestNextSeenCountsOnly(t *testing.T) {
	t0 := time.Now()
	a := nextSeen(nil, t0, 900, nil)
	b := nextSeen(a, t0.Add(time.Minute), 905, nil)
	if b.Prev != 900 || len(b.New) != 0 || b.Gone != 0 || !b.Changed.Equal(t0.Add(time.Minute)) {
		t.Errorf("count-only change: %+v", b)
	}
}

func TestSettingsAIDuty(t *testing.T) {
	s, _ := settingsServer(t, "everyone")
	s.NewAI = func(config.AI) (*Assistant, error) { return nil, errors.New("no gateway in this test") }
	h := s.Handler()
	var cur settingsResp
	if code := get(t, h, "/api/settings", &cur); code != 200 {
		t.Fatal(code)
	}
	ai := cur.AI
	ai.TokensPerDay, ai.DeniedTools = 200000, []string{"live", "brain"}
	ai.Background = &config.AIBackground{Model: "small", TokensPerDay: 50000, Investigate: "warn", PerHour: 5, Hours: "07:00-19:00"}
	b, _ := json.Marshal(map[string]any{"version": cur.Version, "value": ai})
	rec, got := put(t, h, "PUT", "/api/settings/ai", string(b))
	if rec.Code != 200 || got.AI.TokensPerDay != 200000 || got.AI.Background == nil || got.AI.Background.Investigate != "warn" ||
		strings.Join(got.AI.DeniedTools, ",") != "brain,live" {
		t.Fatalf("put ai: %d %s", rec.Code, rec.Body)
	}
	// Live servers apply it through ApplyLive -> applyAI (sources.go); here, the same call.
	s.applyAI(config.AI{TokensPerDay: got.AI.TokensPerDay, DeniedTools: got.AI.DeniedTools, Background: *got.AI.Background})
	if b, total, den := s.aiBackground(); total != 200000 || b.Model != "small" || b.PerHour != 5 || len(den) != 2 {
		t.Errorf("not applied: %+v %d %v", b, total, den)
	}
	// Saving it again unchanged is not a change.
	b2, _ := json.Marshal(map[string]any{"version": got.Version, "value": got.AI})
	if rec, again := put(t, h, "PUT", "/api/settings/ai", string(b2)); rec.Code != 200 || len(again.History) != len(got.History) {
		t.Errorf("no-op save changed: %d %s", rec.Code, rec.Body)
	}
	bad := got.AI
	bad.Background = &config.AIBackground{Hours: "mornings"}
	b3, _ := json.Marshal(map[string]any{"version": got.Version, "value": bad})
	if rec, _ := put(t, h, "PUT", "/api/settings/ai", string(b3)); rec.Code != http.StatusBadRequest {
		t.Errorf("bad hours: %d", rec.Code)
	}
}
