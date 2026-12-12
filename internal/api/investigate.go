package api

// The investigation agent (docs/investigations.md). Input: an incident, a
// pasted ticket ("payroll slow since Tuesday, worst at 02:00") or an object
// and a past window. Step 1 (code, investigate_pack.go) builds the context
// pack and SANset's own hypothesis tree. Step 2 (model, when api.ai is set)
// forms hypotheses (array, fabric, host, workload, change) and tests each
// with SANset's read-only tools and the brain's, at most 12 calls. Step 3
// (code) keeps only sentences whose numbers and names are in the evidence.
// The result is saved where incidents are (shared by the api replicas) and
// shown on the Investigations page. Nothing is ever changed anywhere.

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	inv "github.com/peleg2312/sanset/internal/investigate"
	"github.com/peleg2312/sanset/internal/logx"
)

// InvestigateConf is the investigation agent (api.investigations).
type InvestigateConf struct {
	Book *inv.Book
	// DailyAt "07:00" (site time) investigates the top open incidents;
	// "" = off. DailyTop: how many (default 3).
	DailyAt  string
	DailyTop int

	once  sync.Once
	queue chan *inv.Investigation
	mu    sync.Mutex
	live  map[string]*inv.Investigation // queued or running on this replica
}

const (
	invQueueMax   = 10
	invMaxCalls   = 12       // model tool calls per investigation
	invToolBytes  = 8 << 10  // one tool answer as the model reads it
	invToolBudget = 96 << 10 // all tool answers of one investigation
	invPackBytes  = 3 << 10  // one pack answer's raw text in the prompt
	invModelTime  = 5 * time.Minute
	invPackTime   = 2 * time.Minute
)

var errInvBusy = errors.New("too many investigations are waiting; try again in a few minutes")

func (c *InvestigateConf) start(s *Server) {
	c.once.Do(func() {
		c.queue = make(chan *inv.Investigation, invQueueMax)
		c.live = map[string]*inv.Investigation{}
		go func() {
			defer logx.Recover("investigate:63")
			for in := range c.queue {
				s.runInvestigation(context.Background(), in)
			}
		}()
	})
}

// liveCopy is a copy of an investigation running here (nil: none).
func (c *InvestigateConf) liveCopy(id string) *inv.Investigation {
	c.mu.Lock()
	defer c.mu.Unlock()
	if x := c.live[id]; x != nil {
		cp := *x
		cp.Progress = slices.Clone(x.Progress)
		cp.Evidence = slices.Clone(x.Evidence)
		cp.Hypotheses = slices.Clone(x.Hypotheses)
		return &cp
	}
	return nil
}

func newInvID(now time.Time) string {
	b := make([]byte, 2)
	_, _ = rand.Read(b)
	return "INV-" + now.UTC().Format("20060102-1504") + "-" + hex.EncodeToString(b)
}

// invTitle is what was asked, short.
func invTitle(r inv.Request) string {
	switch {
	case r.Incident != "":
		return "Incident " + r.Incident
	case r.Text != "":
		return clipText(strings.Join(strings.Fields(r.Text), " "), 90)
	case r.Name != "":
		return r.Kind + " " + r.Name
	}
	return "Investigation"
}

// StartInvestigation saves a new investigation and queues it (one runs at
// a time on each replica). It returns at once.
func (s *Server) StartInvestigation(ctx context.Context, r inv.Request) (*inv.Investigation, error) {
	c := s.Investigations
	if c == nil {
		return nil, errors.New("investigations are off (api.investigations.disabled)")
	}
	r.Text = strings.TrimSpace(cutUTF8(r.Text, 4000))
	if r.Incident == "" && r.Text == "" && r.Name == "" {
		return nil, errors.New("send an incident, a text or an object")
	}
	c.start(s)
	now := time.Now()
	in := &inv.Investigation{ID: newInvID(now), Request: r, Title: invTitle(r), State: inv.Queued, Created: now,
		Progress: []string{"Queued"}, Hypotheses: []inv.Hypothesis{}, Evidence: []inv.Evidence{}}
	c.mu.Lock()
	if len(c.live) >= invQueueMax {
		c.mu.Unlock()
		return nil, errInvBusy
	}
	c.live[in.ID] = in
	c.mu.Unlock()
	if err := c.Book.Save(ctx, in); err != nil {
		slog.Warn("investigation: save failed", "id", in.ID, "err", err)
	}
	c.queue <- in
	slog.Info("investigation queued", "id", in.ID, "by", r.By, "title", in.Title)
	return in, nil
}

// Investigation returns one investigation: the live copy on the replica
// that runs it, else the saved one. nil when unknown.
func (s *Server) Investigation(ctx context.Context, id string) (*inv.Investigation, error) {
	c := s.Investigations
	if c == nil {
		return nil, nil
	}
	if c.live != nil {
		if x := c.liveCopy(id); x != nil {
			return x, nil
		}
	}
	st, err := c.Book.Get(ctx)
	if err != nil {
		return nil, err
	}
	return st.Find(id), nil
}

func (s *Server) investigationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/investigations", func(w http.ResponseWriter, r *http.Request) {
		c := s.Investigations
		out := map[string]any{"Configured": c != nil, "Model": s.aiModel() != nil, "Rows": []inv.Row{}}
		if c == nil {
			writeJSON(w, out)
			return
		}
		st, err := c.Book.Get(r.Context())
		if err != nil {
			writeErr(w, http.StatusBadGateway, err)
			return
		}
		rows := []inv.Row{}
		seen := map[string]bool{}
		c.mu.Lock()
		for _, x := range c.live {
			rows = append(rows, x.Row())
			seen[x.ID] = true
		}
		c.mu.Unlock()
		for _, x := range st.Items {
			if !seen[x.ID] {
				rows = append(rows, x.Row())
			}
		}
		slices.SortStableFunc(rows, func(a, b inv.Row) int { return b.Created.Compare(a.Created) })
		if q := strings.ToLower(r.URL.Query().Get("incident")); q != "" {
			rows = slices.DeleteFunc(rows, func(x inv.Row) bool { return strings.ToLower(x.Incident) != q })
		}
		out["Rows"], out["Where"], out["DailyAt"] = rows, c.Book.Store.Where(), c.DailyAt
		writeJSON(w, out)
	})
	mux.HandleFunc("GET /api/investigations/{id}", func(w http.ResponseWriter, r *http.Request) {
		x, err := s.Investigation(r.Context(), r.PathValue("id"))
		if err != nil {
			writeErr(w, http.StatusBadGateway, err)
			return
		}
		if x == nil {
			writeErr(w, http.StatusNotFound, fmt.Errorf("no investigation %q", r.PathValue("id")))
			return
		}
		writeJSON(w, x)
	})
	mux.HandleFunc("POST /api/investigations", func(w http.ResponseWriter, r *http.Request) {
		var req inv.Request
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, errors.New("send {Incident} or {Text} or {Kind, Name, VC, From, To}"))
			return
		}
		req.By = "anonymous"
		if s.Auth != nil {
			if ses, ok := s.Auth.Session(r); ok {
				req.By = ses.User
			}
		}
		in, err := s.StartInvestigation(r.Context(), req)
		switch {
		case errors.Is(err, errInvBusy):
			writeErr(w, http.StatusTooManyRequests, err)
		case err != nil:
			writeErr(w, http.StatusBadRequest, err)
		default:
			w.WriteHeader(http.StatusAccepted)
			writeJSON(w, map[string]string{"ID": in.ID})
		}
	})
}

// runInvestigation runs the three steps and saves the result.
func (s *Server) runInvestigation(ctx context.Context, in *inv.Investigation) {
	c := s.Investigations
	defer func() {
		if p := recover(); p != nil {
			slog.Error("investigation panicked", "id", in.ID, "panic", p)
			c.mu.Lock()
			in.State, in.Error = inv.Failed, fmt.Sprint("internal error: ", p)
			c.mu.Unlock()
		}
		// Saved first, then shown as done: a reader never sees "done" here
		// and "running" in the store.
		end := time.Now()
		c.mu.Lock()
		final := *in
		c.mu.Unlock()
		final.Ended = &end
		if final.State != inv.Failed {
			final.State = inv.Done
		}
		sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := c.Book.Save(sctx, &final); err != nil {
			slog.Error("investigation: save failed", "id", in.ID, "err", err)
		}
		c.mu.Lock()
		in.State, in.Ended = final.State, final.Ended
		delete(c.live, in.ID)
		c.mu.Unlock()
		slog.Info("investigation done", "id", in.ID, "state", final.State, "evidence", len(final.Evidence), "calls", final.Calls,
			"flagged", len(final.Flagged), "ms", end.Sub(final.Created).Milliseconds())
	}()
	note := func(msg string) {
		c.mu.Lock()
		in.Progress = append(in.Progress, msg)
		c.mu.Unlock()
	}
	started := time.Now()
	c.mu.Lock()
	in.State, in.Started = inv.Running, &started
	c.mu.Unlock()

	// Step 1: the context pack, SANset's own (no model).
	work := &inv.Investigation{ID: in.ID, Request: in.Request, Created: in.Created}
	p := &packer{s: s, in: work, now: started, loc: time.Local, note: note}
	pctx, cancel := context.WithTimeout(ctx, invPackTime)
	p.build(pctx)
	cancel()
	hyps, lead, conf := p.rulesTree()
	c.mu.Lock()
	in.Window, in.Objects, in.Incidents, in.Evidence = work.Window, work.Objects, uniqStrings(work.Incidents), work.Evidence
	in.Hypotheses, in.LeadingCause, in.Confidence = hyps, lead, conf
	in.Unknowns = invBlindSpots(p)
	in.NextSteps = rulesNext(p)
	c.mu.Unlock()
	note(fmt.Sprintf("Context pack: %d pieces of evidence", len(work.Evidence)))
	{
		sctx, scancel := context.WithTimeout(ctx, 10*time.Second)
		snap := *in
		_ = c.Book.Save(sctx, &snap) // other replicas show the evidence while the model runs
		scancel()
	}

	// Step 2: the model, when there is one.
	asst := s.assistant()
	if asst == nil || asst.Model == nil {
		note("No model set up: SANset's rules only")
		return
	}
	note("Waiting for the model gateway")
	if backgroundBy(in.Request.By) {
		ctx = withBackground(ctx) // SANset started it: background budget, hours and model
	} else if in.Request.By != "" {
		ctx = withAIUser(ctx, in.Request.By)
	}
	if why := s.aiAllowed(isBackground(ctx), time.Now()); why != "" {
		note("No model call: " + why + ". SANset's rules only")
		return
	}
	mctx, mcancel := context.WithTimeout(ctx, invModelTime)
	defer mcancel()
	for !asst.acquire() {
		select {
		case <-mctx.Done():
			c.mu.Lock()
			in.ModelErr = "the model gateway stayed busy"
			c.mu.Unlock()
			return
		case <-time.After(2 * time.Second):
		}
	}
	defer asst.release()
	note("The model forms and tests hypotheses")
	rep, tools, calls, err := s.investigateModel(mctx, asst.Model, in, note)
	c.mu.Lock()
	defer c.mu.Unlock()
	in.Model, in.Calls = modelNameFor(ctx, asst.Model), calls
	in.Evidence = append(in.Evidence, tools...)
	if err != nil {
		in.ModelErr = shortErr(err)
	}
	if rep == nil {
		if in.ModelErr == "" {
			in.ModelErr = "the model gave no report"
		}
		return
	}
	// Step 3: the guardrail.
	applyReport(in, rep, evidenceTexts(in))
	in.Progress = append(in.Progress, fmt.Sprintf("Guardrail: %d sentences removed", len(in.Flagged)))
}

// invBlindSpots is what SANset cannot see for this investigation.
func invBlindSpots(p *packer) []string {
	out := []string{"Per-path I/O: SANset sees each path's state, not the I/O on each path."}
	if !p.isNow {
		out = append(out, "The hop-by-hop diagnosis (host, switch ports, array front end) reads the last 15 minutes only; for a past window SANset compares latency over the window with the same hours a week before.",
			"Odd ones out among peers are computed for now only.")
	}
	if len(p.in.Objects) == 0 {
		out = append(out, "No VM, host, LUN, storage group or switch was found in the request: name one to get its path and diagnosis.")
	}
	return out
}

// rulesNext is read-only advice from the rules: where to look next.
func rulesNext(p *packer) []string {
	var out []string
	for _, d := range p.diag {
		out = append(out, d.Verdict.Next...)
	}
	if p.chg > 0 {
		out = append(out, "Read the changes listed for the window on the History page and ask who made them.")
	}
	for _, c := range p.cont {
		if c.Verdict == "contention" && len(c.Suspects) > 0 {
			out = append(out, "Ask the owner of "+c.Suspects[0].Name+" what ran at the time.")
		}
	}
	return uniqKeep(out)
}

func uniqKeep(s []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, x := range s {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

// evidenceTexts is everything the report may cite: the request, the
// window, every answer's lines and text.
func evidenceTexts(in *inv.Investigation) []string {
	out := []string{in.Request.Text, in.Request.Incident, in.Title}
	for _, o := range in.Objects {
		out = append(out, o.Kind+" "+o.Name+" "+o.VC)
	}
	out = append(out, in.Window.From.In(time.Local).Format("2006-01-02 15:04"), in.Window.To.In(time.Local).Format("2006-01-02 15:04"))
	for _, e := range in.Evidence {
		out = append(out, e.Title, e.Text, e.Error)
		out = append(out, e.Lines...)
	}
	return out
}

// RunInvestigationsDaily investigates the top open incidents at DailyAt
// (site time), once a day, on the replica that computes incidents. Blocks.
func (s *Server) RunInvestigationsDaily(ctx context.Context) {
	c := s.Investigations
	if c == nil || c.DailyAt == "" || s.Incidents == nil {
		return
	}
	at, err := time.Parse("15:04", c.DailyAt)
	if err != nil {
		slog.Error("api.investigations.daily_at: want HH:MM", "value", c.DailyAt)
		return
	}
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	last := ""
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			now = now.In(time.Local)
			day := now.Format("2006-01-02")
			if now.Hour() != at.Hour() || now.Minute() < at.Minute() || last == day {
				continue
			}
			// Only the replica that computes incidents runs them; the others try
			// again each minute of the hour, so a failover at 07:00 still gets
			// its daily run from the new one (and never from three at once).
			if s.dailyInvestigations(ctx, now) {
				last = day
			}
		}
	}
}

func (s *Server) dailyInvestigations(ctx context.Context, now time.Time) bool {
	c := s.Investigations
	st, err := s.Incidents.Engine.Get(ctx)
	if err != nil || st.Owner != s.Incidents.Engine.Self {
		return false // another replica computes incidents (or nobody yet): it runs the daily ones
	}
	book, err := c.Book.Get(ctx)
	if err != nil {
		return false
	}
	done := map[string]bool{}
	for _, x := range book.Items {
		if now.Sub(x.Created) < 12*time.Hour && x.Request.Incident != "" {
			done[x.Request.Incident] = true
		}
	}
	var open []IncidentRow
	for _, x := range st.Incidents {
		if x.Open() && !done[x.ID] {
			open = append(open, incRow(x, now))
		}
	}
	slices.SortStableFunc(open, func(a, b IncidentRow) int {
		if a.Severity != b.Severity {
			return cmp.Compare(sevRank(b.Severity), sevRank(a.Severity))
		}
		return cmp.Compare(b.VMs, a.VMs)
	})
	for _, r := range open[:min(len(open), cmp.Or(c.DailyTop, 3))] {
		if _, err := s.StartInvestigation(ctx, inv.Request{Incident: r.ID, By: "daily " + c.DailyAt}); err != nil {
			slog.Warn("daily investigation", "incident", r.ID, "err", err)
		}
	}
	return true
}

func sevRank(s string) int { return map[string]int{"crit": 3, "warn": 2, "info": 1}[s] }

// invMarkdown is the report as Markdown (MCP tool, Ask).
func invMarkdown(in *inv.Investigation) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Investigation %s: %s\n\nState: %s", in.ID, in.Title, in.State)
	if in.Model != "" {
		fmt.Fprintf(&b, ", model %s, %d tool calls", in.Model, in.Calls)
	} else {
		b.WriteString(", SANset's rules only (no model)")
	}
	fmt.Fprintf(&b, ". Window %s to %s.\n", in.Window.From.In(time.Local).Format("2006-01-02 15:04 MST"), in.Window.To.In(time.Local).Format("2006-01-02 15:04 MST"))
	if in.State == inv.Queued || in.State == inv.Running {
		b.WriteString("\nStill running: " + strings.Join(in.Progress, "; ") + "\n")
	}
	if in.LeadingCause != "" {
		fmt.Fprintf(&b, "\n**Leading cause** (%s confidence): %s\n", in.Confidence, in.LeadingCause)
	}
	if in.Summary != "" {
		b.WriteString("\n" + in.Summary + "\n")
	}
	if len(in.Hypotheses) > 0 {
		b.WriteString("\n## Hypotheses\n")
		for _, h := range in.Hypotheses {
			ind := ""
			if h.Parent != "" {
				ind = "  "
			}
			fmt.Fprintf(&b, "%s- %s %s [%s] %s. %s (evidence %s)\n", ind, h.ID, h.Title, h.Status, h.Area, h.Why, strings.Join(h.Evidence, ", "))
		}
	}
	b.WriteString("\n## Evidence\n")
	for _, e := range in.Evidence {
		fmt.Fprintf(&b, "- %s %s", e.ID, e.Title)
		if e.Error != "" {
			b.WriteString(": failed: " + e.Error)
		}
		if len(e.Lines) > 0 {
			b.WriteString(": " + strings.Join(e.Lines[:min(len(e.Lines), 4)], "; "))
		}
		b.WriteString("\n")
	}
	for _, sec := range []struct {
		h string
		l []string
	}{{"Unknowns", in.Unknowns}, {"Next steps (advice, nothing was changed)", in.NextSteps}} {
		if len(sec.l) > 0 {
			b.WriteString("\n## " + sec.h + "\n")
			for _, x := range sec.l {
				b.WriteString("- " + x + "\n")
			}
		}
	}
	if len(in.Flagged) > 0 {
		fmt.Fprintf(&b, "\n%d sentences of the model's report were removed: their numbers or names are in no evidence.\n", len(in.Flagged))
	}
	b.WriteString("\nPage: /investigations/" + in.ID + "\n")
	return b.String()
}

func investigateRequest(a args) inv.Request {
	return inv.Request{Incident: a.str("incident"), Text: a.str("text"), Kind: a.str("kind"), Name: a.str("name"), VC: a.str("vcenter"),
		From: a.str("from"), To: a.str("to"), By: "tool"}
}

// runInvestigateTool is the MCP tool investigate (set in init: toolList
// cannot refer to the agent, whose model loop runs toolList).
var runInvestigateTool func(ctx context.Context, s *Server, a args) (any, error)

func init() { runInvestigateTool = investigateTool }

// investigateTool starts an investigation (or reads one by id) and waits
// for it while the call lasts (45 s).
func investigateTool(ctx context.Context, s *Server, a args) (any, error) {
	if s.Investigations == nil {
		return nil, toolErr{"investigations are off on this SANset"}
	}
	id := a.str("id")
	if id == "" {
		in, err := s.StartInvestigation(ctx, investigateRequest(a))
		if err != nil {
			return nil, toolErr{err.Error()}
		}
		id = in.ID
	}
	for {
		x, err := s.Investigation(ctx, id)
		if err != nil {
			return nil, err
		}
		if x == nil {
			return nil, toolErr{"no investigation " + strconv.Quote(id)}
		}
		if x.State == "done" || x.State == "failed" {
			return textAnswer(invMarkdown(x)), nil
		}
		select {
		case <-ctx.Done():
			return textAnswer(invMarkdown(x) + "\nStill running: call investigate with id " + id + " in a minute.\n"), nil
		case <-time.After(time.Second):
		}
	}
}

var reAskInvestigate = regexp.MustCompile(`(?i)^\s*(?:please\s+)?(?:investigate|dig into|root[- ]cause)\b[:,]?\s*`)

// investigateAsk reads "investigate <complaint>" on Ask SANset.
func investigateAsk(q string) (string, bool) {
	loc := reAskInvestigate.FindStringIndex(q)
	if loc == nil || strings.TrimSpace(q[loc[1]:]) == "" {
		return "", false
	}
	return strings.TrimSpace(q[loc[1]:]), true
}

// askInvestigate starts an investigation from Ask and answers with its link.
func (s *Server) askInvestigate(w http.ResponseWriter, r *http.Request, text string) {
	req := inv.Request{Text: text, By: "anonymous"}
	if m := reIncidentID.FindString(text); m != "" {
		req.Incident = m
	}
	if s.Auth != nil {
		if ses, ok := s.Auth.Session(r); ok {
			req.By = ses.User
		}
	}
	in, err := s.StartInvestigation(r.Context(), req)
	if err != nil {
		writeJSON(w, askResp{Answer: "Could not start the investigation: " + err.Error(), Steps: []Step{}, By: "SANset"})
		return
	}
	how := "SANset reads the paths, diagnosis, contention, changes, incidents and events for the window"
	if s.aiModel() != nil {
		how += ", then the model tests hypotheses with the tools"
	}
	writeJSON(w, askResp{Answer: "Investigation " + in.ID + " started. " + how + ". It takes up to a few minutes; the page shows the progress.",
		Steps: []Step{{Tool: "investigate", Args: map[string]any{"text": text}}}, By: "SANset", Investigation: in.ID})
}

var reIncidentID = regexp.MustCompile(`\bINC-\d{8}-\d{4}-[0-9a-f]{4}\b`)
