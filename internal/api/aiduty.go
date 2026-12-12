package api

// AI on duty (docs/ai-duty.md): the AI that works with nobody asking, and
// the controls over every model call.
//
//   - The governor wraps the gateway's client once (applyAI), so every
//     feature (Ask, investigations, titles, drafts, notes) obeys the same
//     rules: a daily token cap per API pod, a background cap, background
//     hours, a cheaper background model, and the tools the model may not
//     call (what the AI may look at).
//   - Auto investigations: a new incident at the chosen severity gets the
//     investigation agent within minutes, on the replica that computes
//     incidents, at most per_hour an hour. The answer is ready before
//     anyone opens the incident.
//   - Watches: a team view (or an Ask list) marked "watch" is counted every
//     15 minutes by SANset itself (no model, no source call: the lists read
//     the topology snapshot and VictoriaMetrics). What joined or left is kept
//     on the view, shown on Home and Ask, and exported as
//     sanset_watch_rows{view} for Grafana alerting.
//
// Nothing here calls a source or writes anywhere but SANset's own stores.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	inv "github.com/peleg2312/sanset/internal/investigate"
	"github.com/peleg2312/sanset/internal/logx"
	"github.com/peleg2312/sanset/internal/metrics"
)

const (
	aiDutyBy          = "AI on duty" // investigations it starts (Request.By)
	bgTokensDefault   = 400_000
	bgPerHourDefault  = 3
	watchEvery        = 15 * time.Minute
	watchMaxPerPass   = 60 // watched views counted in one pass
	watchNewKept      = 10 // names kept of what joined
	watchRowsSampled  = 500
	autoInvMinAge     = 4 * time.Minute // an incident this old is not a blip
	autoInvMaxAge     = 6 * time.Hour   // older ones are the daily run's
	errAIBudgetPrefix = "AI budget"
)

// Tool groups the Settings screen offers under "What the AI may look at".
// api.ai.denied_tools takes a group name or a tool name.
var aiToolGroups = []struct {
	Key, Label string
	Tools      []string
}{
	{"configs", "Switch running configs and SANset settings backups", []string{"switch_config_diff", "settings_backups"}},
	{"brain", "The team's brain notes and skills (GitLab)", []string{"brain_skill", "brain_search", "brain_read", "brain_tools", "brain_call"}},
	{"live", "Live calls to the brain's MCP servers", []string{"brain_call"}},
	{"metrics", "Free metric queries (query_metrics)", []string{"query_metrics"}},
	{"people", "People's notes and triage (who acked what)", []string{"object_notes", "triage_state"}},
	{"logs", "Event and log text (ONTAP events, new log patterns)", []string{"events", "ontap_events", "new_log_patterns"}},
}

// deniedSet expands api.ai.denied_tools (groups and names) to tool names.
func deniedSet(list []string) map[string]bool {
	out := map[string]bool{}
	for _, x := range list {
		x = strings.TrimSpace(x)
		found := false
		for _, g := range aiToolGroups {
			if g.Key == x {
				found = true
				for _, t := range g.Tools {
					out[t] = true
				}
			}
		}
		if !found && x != "" {
			out[x] = true
		}
	}
	return out
}

// ---- background marker ----

type bgKey struct{}

// withBackground marks model calls made with nobody asking.
func withBackground(ctx context.Context) context.Context {
	return context.WithValue(ctx, bgKey{}, true)
}

func isBackground(ctx context.Context) bool {
	b, _ := ctx.Value(bgKey{}).(bool)
	return b
}

// backgroundBy: an investigation SANset started itself.
func backgroundBy(by string) bool {
	return by == aiDutyBy || strings.HasPrefix(by, "daily ")
}

// ---- the daily ledger (per API pod) ----

type aiLedgerT struct {
	mu     sync.Mutex
	day    string
	fg, bg int64
}

var aiLedger aiLedgerT

func siteDay(t time.Time) string { return t.In(time.Local).Format("2006-01-02") }

func (l *aiLedgerT) add(bg bool, n int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if d := siteDay(time.Now()); d != l.day {
		l.day, l.fg, l.bg = d, 0, 0
	}
	if bg {
		l.bg += n
	} else {
		l.fg += n
	}
	metrics.Self.GetOrCreateGauge(`sanset_ai_tokens_today{tier="background"}`, nil).Set(float64(l.bg))
	metrics.Self.GetOrCreateGauge(`sanset_ai_tokens_today{tier="asked"}`, nil).Set(float64(l.fg))
}

func (l *aiLedgerT) today() (fg, bg int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if siteDay(time.Now()) != l.day {
		return 0, 0
	}
	return l.fg, l.bg
}

// bgCap is the background tokens a day (-1: no cap).
func bgCap(b config.AIBackground) int64 {
	switch {
	case b.TokensPerDay < 0:
		return -1
	case b.TokensPerDay == 0:
		return bgTokensDefault
	}
	return int64(b.TokensPerDay)
}

func (s *Server) aiBackground() (config.AIBackground, int, []string) {
	s.aiMu.RLock()
	defer s.aiMu.RUnlock()
	if s.aiConf == nil {
		return config.AIBackground{}, 0, nil
	}
	return s.aiConf.Background, s.aiConf.TokensPerDay, s.aiConf.DeniedTools
}

// inHours says whether t (site time) is inside "HH:MM-HH:MM" ("" = always;
// a window past midnight such as 22:00-06:00 works).
func inHours(spec string, t time.Time) bool {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return true
	}
	a, b, ok := strings.Cut(spec, "-")
	if !ok {
		return true
	}
	from, e1 := time.Parse("15:04", strings.TrimSpace(a))
	to, e2 := time.Parse("15:04", strings.TrimSpace(b))
	if e1 != nil || e2 != nil {
		return true
	}
	t = t.In(time.Local)
	m := t.Hour()*60 + t.Minute()
	f, e := from.Hour()*60+from.Minute(), to.Hour()*60+to.Minute()
	if f <= e {
		return m >= f && m < e
	}
	return m >= f || m < e
}

// validHours: "" or HH:MM-HH:MM.
func validHours(spec string) bool {
	if strings.TrimSpace(spec) == "" {
		return true
	}
	a, b, ok := strings.Cut(spec, "-")
	if !ok {
		return false
	}
	_, e1 := time.Parse("15:04", strings.TrimSpace(a))
	_, e2 := time.Parse("15:04", strings.TrimSpace(b))
	return e1 == nil && e2 == nil
}

// aiAllowed says why a model call may not run now ("" = it may).
func (s *Server) aiAllowed(bg bool, now time.Time) string {
	b, total, _ := s.aiBackground()
	fg, bgUsed := aiLedger.today()
	if total > 0 && fg+bgUsed >= int64(total) {
		return fmt.Sprintf("%s: today's %d tokens on this pod are spent (Settings > AI gateway)", errAIBudgetPrefix, total)
	}
	if !bg {
		return ""
	}
	if b.Off {
		return "background AI is off (Settings > AI gateway)"
	}
	if c := bgCap(b); c >= 0 && bgUsed >= c {
		return fmt.Sprintf("%s: today's %d background tokens are spent", errAIBudgetPrefix, c)
	}
	if !inHours(b.Hours, now) {
		return "outside the background AI hours " + b.Hours
	}
	return ""
}

// ---- the governor ----

// govModel applies the AI controls to every call of the gateway's client.
type govModel struct {
	s      *Server
	fg, bg ModelClient // bg: the background model; nil = fg
}

func (g *govModel) Name() string { return g.fg.Name() }

// nameFor is the model a call with ctx uses.
func (g *govModel) nameFor(ctx context.Context) string {
	if isBackground(ctx) && g.bg != nil {
		return g.bg.Name()
	}
	return g.fg.Name()
}

func modelNameFor(ctx context.Context, m ModelClient) string {
	if g, ok := m.(*govModel); ok {
		return g.nameFor(ctx)
	}
	return m.Name()
}

func (g *govModel) pick(ctx context.Context) (ModelClient, error) {
	bg := isBackground(ctx)
	if why := g.s.aiAllowed(bg, time.Now()); why != "" {
		return nil, errors.New(why)
	}
	if bg && g.bg != nil {
		return g.bg, nil
	}
	return g.fg, nil
}

func (g *govModel) Extract(ctx context.Context, system, prompt string, tool Tool) (map[string]any, error) {
	m, err := g.pick(ctx)
	if err != nil {
		return nil, err
	}
	return m.Extract(ctx, system, prompt, tool)
}

func (g *govModel) Agent(ctx context.Context, system string, turns []ChatTurn, tools []Tool, run ToolRunner) (string, []Step, error) {
	m, err := g.pick(ctx)
	if err != nil {
		return "", nil, err
	}
	_, _, denied := g.s.aiBackground()
	deny := deniedSet(denied)
	kept := tools
	if len(deny) > 0 {
		kept = make([]Tool, 0, len(tools))
		for _, t := range tools {
			if !deny[t.Name] {
				kept = append(kept, t)
			}
		}
	}
	bg := isBackground(ctx)
	guarded := func(ctx context.Context, name string, args map[string]any) (string, bool) {
		if deny[name] {
			return "The site does not let the AI read " + name + " (Settings > AI gateway > What the AI may look at).", true
		}
		if why := g.s.aiAllowed(bg, time.Now()); why != "" {
			return why + ". Answer now with what you already have.", true
		}
		return run(ctx, name, args)
	}
	return m.Agent(ctx, system, turns, kept, guarded)
}

// governed wraps the assistant's client; bg is the background model's client (nil: none).
func (s *Server) governed(fg, bg ModelClient) ModelClient {
	if fg == nil {
		return nil
	}
	if g, ok := fg.(*govModel); ok {
		fg = g.fg
	}
	return &govModel{s: s, fg: fg, bg: bg}
}

// ---- auto investigations ----

// RunAIDuty runs the background AI and the watches until ctx ends.
func (s *Server) RunAIDuty(ctx context.Context) {
	defer logx.Recover("aiduty")
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	var lastWatch time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			if !s.incidentOwner(ctx) {
				continue
			}
			s.autoInvestigate(ctx, now)
			if now.Sub(lastWatch) >= watchEvery {
				lastWatch = now
				s.checkWatches(ctx, now)
			}
		}
	}
}

// incidentOwner: this replica computes incidents (one replica runs the
// background work; without incidents, every replica is its own owner).
func (s *Server) incidentOwner(ctx context.Context) bool {
	if s.Incidents == nil || s.Incidents.Engine == nil {
		return true
	}
	st, err := s.Incidents.Engine.Get(ctx)
	return err == nil && st.Owner == s.Incidents.Engine.Self
}

func invSevOK(want, sev string) bool {
	switch want {
	case "off":
		return false
	case "warn":
		return sevRank(sev) >= 2
	}
	return sevRank(sev) >= 3
}

// autoInvestigate starts the investigation agent on new incidents. It
// returns the incidents it started on.
func (s *Server) autoInvestigate(ctx context.Context, now time.Time) []string {
	c := s.Investigations
	if c == nil || s.Incidents == nil || s.aiModel() == nil {
		return nil
	}
	b, _, _ := s.aiBackground()
	if b.Investigate == "off" || s.aiAllowed(true, now) != "" {
		return nil
	}
	st, err := s.Incidents.Engine.Get(ctx)
	if err != nil {
		return nil
	}
	book, err := c.Book.Get(ctx)
	if err != nil {
		return nil
	}
	done := map[string]bool{}
	thisHour := 0
	for _, x := range book.Items {
		if x.Request.Incident != "" {
			done[x.Request.Incident] = true
		}
		if x.Request.By == aiDutyBy && now.Sub(x.Created) < time.Hour {
			thisHour++
		}
	}
	c.mu.Lock()
	for _, x := range c.live {
		if x.Request.Incident != "" {
			done[x.Request.Incident] = true
		}
	}
	c.mu.Unlock()
	left := cmp.Or(b.PerHour, bgPerHourDefault) - thisHour
	var pick []IncidentRow
	for _, x := range st.Incidents {
		age := now.Sub(x.Start)
		if x.Open() && !done[x.ID] && age >= autoInvMinAge && age <= autoInvMaxAge && invSevOK(b.Investigate, x.Severity) {
			pick = append(pick, incRow(x, now))
		}
	}
	slices.SortStableFunc(pick, func(a, b IncidentRow) int {
		if a.Severity != b.Severity {
			return cmp.Compare(sevRank(b.Severity), sevRank(a.Severity))
		}
		return cmp.Compare(b.VMs, a.VMs)
	})
	var started []string
	for _, r := range pick {
		if left <= 0 {
			break
		}
		if _, err := s.StartInvestigation(ctx, inv.Request{Incident: r.ID, By: aiDutyBy}); err != nil {
			slog.Warn("AI on duty: investigation not started", "incident", r.ID, "err", err)
			break
		}
		slog.Info("AI on duty: investigating a new incident", "incident", r.ID, "severity", r.Severity)
		started = append(started, r.ID)
		left--
	}
	return started
}

// ---- watches ----

// WatchSeen is what the last background count of a watched view found.
type WatchSeen struct {
	At      time.Time
	Count   int
	Prev    int       `json:",omitempty"`
	Changed time.Time `json:",omitzero"`  // when the count or the names last changed
	New     []string  `json:",omitempty"` // names that joined at that change (at most 10)
	Gone    int       `json:",omitempty"` // how many left at that change
	Names   []string  `json:",omitempty"` // the first rows' names (to tell what joined)
	Err     string    `json:",omitempty"`
}

// watchAPI is the list API a view's page reads, with its filters.
func watchAPI(v SavedView) (string, url.Values, bool) {
	for _, sp := range listSpecs {
		if sp.Page != v.Path {
			continue
		}
		q, err := url.ParseQuery(v.Query)
		if err != nil {
			return "", nil, false
		}
		// Every filter must be one the list API takes: a page-only filter
		// (the VM page's slow=1 reads another API) would count the wrong rows.
		for k := range q {
			if watchDisplayKeys[k] {
				q.Del(k)
				continue
			}
			if !slices.ContainsFunc(sp.Params, func(p listParam) bool { return p.Name == k }) {
				return "", nil, false
			}
		}
		return sp.API, q, true
	}
	return "", nil, false
}

var errWatchable = errors.New("only a list of VMs, LUNs, OpenShift volumes or reclaim candidates, with the list's own filters, can be watched")

// watchDisplayKeys change how a page shows its list, not which rows it holds.
var watchDisplayKeys = map[string]bool{"cols": true, "dir": true, "page": true, "limit": true, "offset": true, "view": true}

// rowNames takes a name from each row of a list answer.
func rowNames(res any) (int, []string) {
	m, _ := res.(map[string]any)
	total := -1
	if n, ok := m["Total"].(float64); ok {
		total = int(n)
	}
	var rows []any
	for _, k := range []string{"Rows", "Items", "VMs", "LUNs", "PVs", "Candidates"} {
		if r, ok := m[k].([]any); ok {
			rows = r
			break
		}
	}
	if rows == nil {
		for _, x := range m {
			if r, ok := x.([]any); ok && len(r) > 0 {
				if _, isMap := r[0].(map[string]any); isMap {
					rows = r
					break
				}
			}
		}
	}
	names := make([]string, 0, len(rows))
	for _, r := range rows {
		row, _ := r.(map[string]any)
		name := ""
		for _, k := range []string{"Name", "NAA", "Claim", "Device", "Key", "ID", "Volume"} {
			if x, ok := row[k].(string); ok && x != "" {
				name = x
				break
			}
		}
		if name == "" {
			continue
		}
		if vc, ok := row["VC"].(string); ok && vc != "" {
			name = vc + "/" + name
		}
		names = append(names, name)
	}
	if total < 0 {
		total = len(names)
	}
	return total, names
}

// nextSeen folds a new count into the last one.
func nextSeen(old *WatchSeen, now time.Time, total int, names []string) *WatchSeen {
	n := &WatchSeen{At: now, Count: total, Names: names}
	if old == nil || old.Err != "" && old.Names == nil {
		n.Changed = now
		return n
	}
	was := map[string]bool{}
	for _, x := range old.Names {
		was[x] = true
	}
	is := map[string]bool{}
	var added []string
	for _, x := range names {
		is[x] = true
		if !was[x] {
			added = append(added, x)
		}
	}
	gone := 0
	for _, x := range old.Names {
		if !is[x] {
			gone++
		}
	}
	if names == nil || old.Names == nil {
		added, gone = nil, 0 // a list past the sample: counts only
	}
	if total == old.Count && len(added) == 0 && gone == 0 {
		n.Prev, n.Changed, n.New, n.Gone = old.Prev, old.Changed, old.New, old.Gone
		return n
	}
	n.Prev, n.Changed, n.Gone = old.Count, now, gone
	n.New = added[:min(len(added), watchNewKept)]
	return n
}

// checkWatches counts every watched view (no model, no source call).
func (s *Server) checkWatches(ctx context.Context, now time.Time) int {
	if s.Views == nil {
		return 0
	}
	views, _, err := s.Views.load(ctx)
	if err != nil {
		return 0
	}
	seen := map[string]*WatchSeen{}
	for _, v := range views {
		if !v.Watch || len(seen) >= watchMaxPerPass {
			continue
		}
		path, q, ok := watchAPI(v)
		if !ok {
			seen[v.ID] = &WatchSeen{At: now, Err: "this page has no list SANset can count"}
			continue
		}
		q.Set("limit", fmt.Sprint(watchRowsSampled))
		q.Del("offset")
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		res, err := s.get(cctx, path, q)
		cancel()
		if err != nil {
			e := &WatchSeen{At: now, Err: shortErr(err)}
			if v.Seen != nil {
				e.Count, e.Prev, e.Changed, e.New, e.Gone, e.Names = v.Seen.Count, v.Seen.Prev, v.Seen.Changed, v.Seen.New, v.Seen.Gone, v.Seen.Names
			}
			seen[v.ID] = e
			continue
		}
		total, names := rowNames(res)
		if total > len(names) {
			// Only the first rows came back: their names shift with the sort
			// (latency moves every pass), so only the count tells a change.
			names = nil
		}
		seen[v.ID] = nextSeen(v.Seen, now, total, names)
		metrics.Self.GetOrCreateGauge(fmt.Sprintf(`sanset_watch_rows{view=%q}`, v.Name), nil).Set(float64(total))
	}
	if len(seen) == 0 {
		return 0
	}
	err = s.Views.update(ctx, func(vs []SavedView) ([]SavedView, error) {
		for i := range vs {
			if w, ok := seen[vs[i].ID]; ok && vs[i].Watch {
				vs[i].Seen = w
			}
		}
		return vs, nil
	})
	if err != nil {
		slog.Warn("watches: could not save the counts", "err", err)
	}
	return len(seen)
}

// ---- the status: GET /api/ai/duty ----

// AIDuty is what the AI did and may do today (Settings, Home, Ask).
type AIDuty struct {
	Model, BackgroundModel string
	On, BackgroundOn       bool
	Why                    string // why background calls do not run now ("" = they may)
	TokensToday, BgToday   int64
	TokensPerDay, BgPerDay int64 // 0 / -1 = no cap
	Investigate            string
	PerHour                int
	Hours                  string
	Denied                 []string
	Groups                 []AIToolGroup
	Recent                 []inv.Row // investigations SANset started itself (newest first)
	Watches                []ViewRow // watched views, changed first
	Replica                string
}

// AIToolGroup is one "What the AI may look at" box.
type AIToolGroup struct {
	Key, Label string
	Tools      []string
}

func (s *Server) aiDuty(ctx context.Context, user string, admin bool) AIDuty {
	b, total, denied := s.aiBackground()
	fg, bgUsed := aiLedger.today()
	d := AIDuty{TokensToday: fg + bgUsed, BgToday: bgUsed, TokensPerDay: int64(total), BgPerDay: bgCap(b),
		Investigate: cmp.Or(b.Investigate, "crit"), PerHour: cmp.Or(b.PerHour, bgPerHourDefault), Hours: b.Hours,
		Denied: append([]string{}, denied...), Recent: []inv.Row{}, Watches: []ViewRow{}}
	d.Replica, _ = os.Hostname()
	for _, g := range aiToolGroups {
		d.Groups = append(d.Groups, AIToolGroup{g.Key, g.Label, g.Tools})
	}
	if m := s.aiModel(); m != nil {
		d.On = true
		d.Model = m.Name()
		d.BackgroundModel = m.Name()
		if g, ok := m.(*govModel); ok && g.bg != nil {
			d.BackgroundModel = g.bg.Name()
		}
		d.Why = s.aiAllowed(true, time.Now())
		d.BackgroundOn = d.Why == ""
	} else {
		d.Why = "no model gateway is set, or AI is off"
	}
	if c := s.Investigations; c != nil {
		if book, err := c.Book.Get(ctx); err == nil {
			for _, x := range book.Items {
				if backgroundBy(x.Request.By) && len(d.Recent) < 10 {
					d.Recent = append(d.Recent, x.Row())
				}
			}
		}
	}
	if s.Views != nil {
		views, _, err := s.Views.load(ctx)
		if err == nil && slices.ContainsFunc(views, func(v SavedView) bool { return v.Watch && v.Seen == nil }) {
			// A new watch (or the demo's): count it now rather than in 15 minutes.
			s.checkWatches(ctx, time.Now().UTC())
			views, _, err = s.Views.load(ctx)
		}
		if err == nil {
			var ws []SavedView
			for _, v := range views {
				if v.Watch {
					ws = append(ws, v)
				}
			}
			d.Watches = viewRows(ws, "", user, admin)
			slices.SortStableFunc(d.Watches, func(a, b ViewRow) int {
				return seenChanged(b.Seen).Compare(seenChanged(a.Seen))
			})
		}
	}
	return d
}

func seenChanged(w *WatchSeen) time.Time {
	if w == nil {
		return time.Time{}
	}
	return w.Changed
}

func (s *Server) aiDutyRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/ai/duty", func(w http.ResponseWriter, r *http.Request) {
		user, admin, _ := s.viewUser(r)
		writeJSON(w, s.aiDuty(r.Context(), user, admin))
	})
	// Count the watches now (anyone signed in: it reads SANset's own lists only).
	mux.HandleFunc("POST /api/ai/watches/check", func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := s.viewUser(r); !ok {
			writeErr(w, http.StatusUnauthorized, errors.New("sign in to check the watches"))
			return
		}
		n := s.checkWatches(r.Context(), time.Now().UTC())
		writeJSON(w, map[string]any{"Checked": n})
	})
	// Start or stop watching a team view (its owner or an admin).
	mux.HandleFunc("POST /api/views/{id}/watch", func(w http.ResponseWriter, r *http.Request) {
		if s.Views == nil {
			writeErr(w, http.StatusNotFound, errors.New("team views are off here"))
			return
		}
		user, admin, ok := s.viewUser(r)
		if !ok {
			writeErr(w, http.StatusUnauthorized, errors.New("sign in to watch a view"))
			return
		}
		var in struct{ Watch bool }
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&in); err != nil {
			writeErr(w, http.StatusBadRequest, errors.New("send {Watch: true|false}"))
			return
		}
		id := r.PathValue("id")
		status := 0
		err := s.Views.update(r.Context(), func(vs []SavedView) ([]SavedView, error) {
			i := slices.IndexFunc(vs, func(v SavedView) bool { return v.ID == id })
			switch {
			case i < 0:
				status = http.StatusNotFound
				return vs, errors.New("no such view")
			case !admin && vs[i].By != user:
				status = http.StatusForbidden
				return vs, errViewDenied
			}
			if _, _, ok := watchAPI(vs[i]); in.Watch && !ok {
				status = http.StatusBadRequest
				return vs, errWatchable
			}
			vs[i].Watch = in.Watch
			if !in.Watch {
				vs[i].Seen = nil
			}
			return vs, nil
		})
		if err != nil {
			writeErr(w, cmp.Or(status, http.StatusInternalServerError), err)
			return
		}
		if in.Watch {
			go s.checkWatches(context.WithoutCancel(r.Context()), time.Now().UTC()) // the first count now, not in 15 minutes
		}
		writeJSON(w, map[string]any{"Watch": in.Watch})
	})
}

// checkAIDuty validates the AI on duty part of Settings > AI gateway.
func checkAIDuty(in *config.AIOverlay) error {
	if in.TokensPerDay < 0 {
		return errors.New("ai: tokens a day must be 0 (no cap) or more")
	}
	known := map[string]bool{}
	for _, g := range aiToolGroups {
		known[g.Key] = true
	}
	for _, t := range append(slices.Clone(toolList), brainToolList...) {
		known[t.Name] = true
	}
	var den []string
	for _, x := range in.DeniedTools {
		x = strings.TrimSpace(x)
		if x == "" || slices.Contains(den, x) {
			continue
		}
		if !known[x] {
			return fmt.Errorf("ai: unknown tool or group %q", x)
		}
		den = append(den, x)
	}
	slices.Sort(den)
	in.DeniedTools = den
	if b := in.Background; b != nil {
		b.Model = strings.TrimSpace(b.Model)
		switch b.Investigate {
		case "", "crit", "warn", "off":
		default:
			return errors.New("ai: auto investigations: crit, warn or off")
		}
		if b.PerHour < 0 || b.PerHour > 30 {
			return errors.New("ai: auto investigations an hour: 0 to 30")
		}
		if b.TokensPerDay < -1 {
			return errors.New("ai: background tokens a day: -1 (no cap), 0 (default) or more")
		}
		b.Hours = strings.ReplaceAll(strings.TrimSpace(b.Hours), " ", "")
		if !validHours(b.Hours) {
			return errors.New("ai: background hours as HH:MM-HH:MM, or empty for always")
		}
	}
	return nil
}
