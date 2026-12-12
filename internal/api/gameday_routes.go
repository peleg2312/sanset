package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/gameday"
	"github.com/peleg2312/sanset/internal/logx"
	"github.com/peleg2312/sanset/internal/topology"
)

func (s *Server) gamedayRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/gameday", s.gamedayHome)
	mux.HandleFunc("GET /api/gameday/notes", s.gamedayNotes)
	mux.HandleFunc("GET /api/gameday/plan", s.gamedayPlan)
	mux.HandleFunc("POST /api/gameday/runs", s.gamedayStart)
	mux.HandleFunc("GET /api/gameday/runs/{id}", s.gamedayRun)
	mux.HandleFunc("POST /api/gameday/runs/{id}/hint", s.gamedayHint)
	mux.HandleFunc("POST /api/gameday/runs/{id}/answer", s.gamedayAnswer)
	mux.HandleFunc("POST /api/gameday/runs/{id}/stop", s.gamedayStop)
	mux.HandleFunc("GET /api/gameday/runs/{id}/check", s.gamedayCheck)
	mux.HandleFunc("GET /api/gameday/replay", s.gamedayReplay)
	mux.HandleFunc("GET /api/gameday/runs/{id}/lab", s.gamedayLab)             // lab mode (gamelab.go)
	mux.HandleFunc("POST /api/gameday/runs/{id}/lab/apply", s.gamedayLabApply) // one confirmed change
	mux.HandleFunc("POST /api/gameday/runs/{id}/lab/rollback", s.gamedayLabRollback)
}

// games is the run book: the configured one, else one in memory.
func (s *Server) games() *GameBook {
	if s.Games != nil {
		return s.Games
	}
	s.practice.mu.Lock()
	defer s.practice.mu.Unlock()
	if s.practice.mem == nil {
		s.practice.mem = &GameBook{Store: &MemStore{}}
	}
	return s.practice.mem
}

type practiceNote struct {
	Player  string    `json:"player"`
	Objects []string  `json:"objects"`
	Start   time.Time `json:"start"`
}

// gamedayNotes: lab games running now, for the practice line every user sees.
func (s *Server) gamedayNotes(w http.ResponseWriter, r *http.Request) {
	runs, err := s.games().runs(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	notes := []practiceNote{}
	for _, g := range runs {
		if g.Mode == "lab" && g.End == nil {
			notes = append(notes, practiceNote{Player: g.Player, Objects: g.Objects, Start: g.Start})
		}
	}
	writeJSON(w, map[string]any{"practice": notes})
}

func (s *Server) gamedayHome(w http.ResponseWriter, r *http.Request) {
	user := s.requestUser(r)
	runs, err := s.games().runs(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	var sc []gameday.Scenario
	for _, x := range gameday.All() {
		sc = append(sc, publicScenario(x))
	}
	mine := []gameView{}
	notes := []practiceNote{}
	for _, g := range runs {
		if g.Player == user || g.Master == user {
			if len(mine) < 30 {
				mine = append(mine, s.gameViewOf(g, user))
			}
		} else if g.Mode == "lab" && g.End == nil {
			notes = append(notes, practiceNote{Player: g.Player, Objects: g.Objects, Start: g.Start})
		}
	}
	writeJSON(w, map[string]any{"scenarios": sc, "layers": gameday.Layers, "causes": gameday.Causes, "runs": mine, "practice": notes, "user": user})
}

func vmArg(s string) (vc, name string, ok bool) {
	vc, name, ok = strings.Cut(s, "/")
	return vc, name, ok && vc != "" && name != ""
}

func typedVars(r *http.Request) map[string]string {
	out := map[string]string{}
	for k, v := range r.URL.Query() {
		if k, ok := strings.CutPrefix(k, "var."); ok && len(v) > 0 {
			out[k] = v[0]
		}
	}
	return out
}

func (s *Server) gamedayPlan(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	sc, ok := gameday.Get(q.Get("scenario"))
	if !ok {
		writeErr(w, http.StatusBadRequest, errors.New("unknown scenario"))
		return
	}
	sc.HasSim = len(sc.Sim) > 0 || len(sc.Logs) > 0
	vc, name, ok := vmArg(q.Get("vm"))
	if !ok {
		writeErr(w, http.StatusBadRequest, errors.New("vm must be vc/name"))
		return
	}
	s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		d, err := s.vmDetail(t, vc, name)
		if err != nil {
			return nil, httpErr{http.StatusNotFound, fmt.Errorf("no VM %s in %s", name, vc)}
		}
		mode := cmp.Or(q.Get("mode"), "lab")
		p := s.buildPlan(r.Context(), t, sc, d, q.Get("naa"), q.Get("fabric"), typedVars(r), mode)
		if mode == "sim" { // the player may be the one asking: the values and test objects past the VM point at the answer
			p.Vars = nil
			p.Objects = slices.DeleteFunc(p.Objects, func(o string) bool {
				return !strings.HasPrefix(o, "VM ") && !strings.HasPrefix(o, "host ")
			})
		}
		return p, nil
	})(w, r)
}

type startReq struct {
	Scenario string            `json:"scenario"` // an id, or "random" (one that fits the VM)
	Level    string            `json:"level"`    // for random: easy | medium | hard | ""
	Mode     string            `json:"mode"`     // sim | lab
	VM       string            `json:"vm"`       // vc/name
	NAA      string            `json:"naa"`
	Fabric   string            `json:"fabric"`
	Vars     map[string]string `json:"vars"`
	Player   string            `json:"player"` // a game master sets up for someone else
	Blind    bool              `json:"blind"`  // detective game: SANset's verdict hidden in the practice view
}

func (s *Server) gamedayStart(w http.ResponseWriter, r *http.Request) {
	var req startReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if req.Mode != "sim" && req.Mode != "lab" {
		writeErr(w, http.StatusBadRequest, errors.New("mode must be sim or lab"))
		return
	}
	vc, name, ok := vmArg(req.VM)
	if !ok {
		writeErr(w, http.StatusBadRequest, errors.New("pick the test VM"))
		return
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	t := ref.Snap
	d, err := s.vmDetail(t, vc, name)
	if err != nil {
		writeErr(w, http.StatusNotFound, fmt.Errorf("no VM %s in %s", name, vc))
		return
	}
	user := s.requestUser(r)
	var sc gameday.Scenario
	var plan *gamePlan
	if req.Scenario == "random" || req.Scenario == "" {
		var fit []gameday.Scenario
		for _, x := range gameday.All() {
			if req.Level != "" && x.Level != req.Level {
				continue
			}
			if p := s.buildPlan(r.Context(), t, x, d, req.NAA, req.Fabric, req.Vars, req.Mode); p.Fits && len(p.Missing) == 0 {
				fit = append(fit, x)
			}
		}
		if len(fit) == 0 {
			writeErr(w, http.StatusBadRequest, errors.New("no game fits this VM in this mode: pick another test VM or the other mode"))
			return
		}
		sc = fit[rand.IntN(len(fit))]
	} else if sc, ok = gameday.Get(req.Scenario); !ok {
		writeErr(w, http.StatusBadRequest, errors.New("unknown scenario"))
		return
	}
	plan = s.buildPlan(r.Context(), t, sc, d, req.NAA, req.Fabric, req.Vars, req.Mode)
	if !plan.Fits {
		writeErr(w, http.StatusBadRequest, errors.New(plan.Why))
		return
	}
	if req.Mode == "lab" && len(plan.Missing) > 0 {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("fill in first: %s", strings.Join(plan.Missing, ", ")))
		return
	}
	vars := map[string]string{}
	for _, v := range plan.Vars {
		vars[v.Key] = v.Value
	}
	g := GameRun{ID: newPlanID(), Scenario: sc.ID, Mode: req.Mode, Player: user, VC: vc, VM: name, NAA: plan.NAA, Fabric: plan.Fabric,
		Vars: vars, Objects: plan.Objects, Start: time.Now().Truncate(time.Second), Status: "running", Blind: req.Blind}
	if p := strings.TrimSpace(req.Player); p != "" && p != user {
		g.Player, g.Master = p, user
	}
	if sc.Root != nil {
		pickRoot(&g, sc.Root.Kind, plan.shares, strings.TrimSpace(req.Vars["root"]))
	}
	err = s.games().update(r.Context(), func(runs []GameRun) ([]GameRun, error) {
		for _, x := range runs {
			if x.End == nil && x.Player == g.Player && x.Mode == "sim" && g.Mode == "sim" {
				return nil, errors.New("a simulated game is already running for " + g.Player + ": stop it first")
			}
		}
		return append(runs, g), nil
	})
	if err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, s.gameViewOf(g, user))
}

// gameFor finds a run the user plays or set up.
func (s *Server) gameFor(r *http.Request) (GameRun, string, error) {
	user := s.requestUser(r)
	runs, err := s.games().runs(r.Context())
	if err != nil {
		return GameRun{}, user, err
	}
	for _, g := range runs {
		if g.ID == r.PathValue("id") && (g.Player == user || g.Master == user) {
			return g, user, nil
		}
	}
	return GameRun{}, user, httpErr{http.StatusNotFound, errors.New("no such game of yours")}
}

func writeAnyErr(w http.ResponseWriter, err error) {
	var he httpErr
	if errors.As(err, &he) {
		writeErr(w, he.code, he.err)
		return
	}
	writeErr(w, http.StatusBadGateway, err)
}

func (s *Server) gamedayRun(w http.ResponseWriter, r *http.Request) {
	g, user, err := s.gameFor(r)
	if err != nil {
		writeAnyErr(w, err)
		return
	}
	writeJSON(w, s.gameViewOf(g, user))
}

// changeRun changes the user's run and answers its view.
func (s *Server) changeRun(w http.ResponseWriter, r *http.Request, fn func(g *GameRun, user string) error) {
	g, user, err := s.gameFor(r)
	if err != nil {
		writeAnyErr(w, err)
		return
	}
	err = s.games().update(r.Context(), func(runs []GameRun) ([]GameRun, error) {
		for i := range runs {
			if runs[i].ID == g.ID {
				if err := fn(&runs[i], user); err != nil {
					return nil, err
				}
				g = runs[i]
				return runs, nil
			}
		}
		return nil, errors.New("the game is gone")
	})
	if err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, s.gameViewOf(g, user))
}

func (s *Server) gamedayHint(w http.ResponseWriter, r *http.Request) {
	s.changeRun(w, r, func(g *GameRun, _ string) error {
		sc, _ := gameday.Get(g.Scenario)
		if g.End != nil {
			return errors.New("the game is over")
		}
		if g.Hints >= len(sc.Clues) {
			return errors.New("no more hints")
		}
		g.Hints++
		return nil
	})
}

func (s *Server) gamedayAnswer(w http.ResponseWriter, r *http.Request) {
	var a GameAnswer
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&a); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s.labUndoBeforeEnd(r) // lab mode: put the systems back first
	s.changeRun(w, r, func(g *GameRun, user string) error {
		if g.End != nil {
			return errors.New("the game is over")
		}
		if user != g.Player {
			return errors.New("only the player answers")
		}
		sc, _ := gameday.Get(g.Scenario)
		now := time.Now()
		a.At = now
		g.Answer, g.Score = &a, scoreAnswer(sc, *g, a)
		g.End, g.Status = &now, "solved"
		return nil
	})
}

func (s *Server) gamedayStop(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Status string `json:"status"` // gave-up | stopped
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&body)
	s.labUndoBeforeEnd(r) // lab mode: put the systems back first
	s.changeRun(w, r, func(g *GameRun, _ string) error {
		if g.End != nil {
			return nil
		}
		now := time.Now()
		g.End, g.Status = &now, "stopped"
		if body.Status == "gave-up" {
			g.Status = "gave-up"
		}
		return nil
	})
	s.practice.drop(r.PathValue("id"))
}

// gamePoint is one look at the VM's diagnosis.
type gamePoint struct {
	At    time.Time `json:"at"`
	State string    `json:"state"`
	Case  string    `json:"case"`
	Title string    `json:"title"`
	Hit   bool      `json:"hit"`
}

// gameCheck is SANset's own scorecard: did it see the problem, when, where.
type gameCheck struct {
	Points   []gamePoint `json:"points"`
	Detected bool        `json:"detected"`
	FirstAt  *time.Time  `json:"first_at,omitempty"`
	Minutes  float64     `json:"minutes"`
	Case     string      `json:"case,omitempty"`
	CaseText string      `json:"case_text,omitempty"`
	Lines    []string    `json:"lines"`
	Pages    []gamePage  `json:"pages"`
	// Normal, after the game: the latest look no longer shows the problem.
	Normal *bool `json:"normal,omitempty"`
}

type gamePage struct {
	Label string `json:"label"`
	Path  string `json:"path"`
}

// timeline runs the VM's diagnosis at up to n times between from and to.
func (s *Server) timeline(ctx context.Context, srv *Server, t *topology.Snapshot, d *topology.VMDetail, from, to time.Time, n int, hit func(string) bool) []gamePoint {
	if !to.After(from) {
		to = from.Add(time.Minute)
	}
	step := max(to.Sub(from)/time.Duration(n), time.Minute)
	var times []time.Time
	for at := from.Add(step); !at.After(to) && len(times) < n; at = at.Add(step) {
		times = append(times, at)
	}
	if len(times) == 0 || to.Sub(times[len(times)-1]) > 30*time.Second && len(times) < n {
		times = append(times, to)
	}
	// Each look is independent: a few at a time (timelineParallel), in order.
	out := make([]gamePoint, len(times))
	sem := make(chan struct{}, max(1, timelineParallel))
	var wg sync.WaitGroup
	for i, at := range times {
		sem <- struct{}{}
		wg.Go(func() {
			defer logx.Recover("gameday:timeline")
			defer func() { <-sem }()
			c, cancel := context.WithTimeout(withEvalAt(ctx, at), 20*time.Second)
			dg := srv.loadDiagnosisIn(c, t, d)
			cancel()
			out[i] = gamePoint{At: at, State: dg.Verdict.State, Case: dg.Verdict.Case, Title: dg.Verdict.Title}
		})
	}
	wg.Wait()
	for i := range out {
		out[i].Hit = hit(out[i].Case)
	}
	return out
}

// timelineParallel is how many of a timeline's looks run at once (the
// replay's 12 diagnoses took 1.3 s one after another at full scale).
var timelineParallel = 4

func (s *Server) gamedayCheck(w http.ResponseWriter, r *http.Request) {
	g, user, err := s.gameFor(r)
	if err != nil {
		writeAnyErr(w, err)
		return
	}
	if g.End == nil && g.Master != user && (g.Mode == "sim" || g.Master != "") { // it names the cause: a player sees it at the end
		writeErr(w, http.StatusForbidden, errors.New("SANset's own answer shows when the game is over"))
		return
	}
	sc, _ := gameday.Get(g.Scenario)
	s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		d, err := s.vmDetail(t, g.VC, g.VM)
		if err != nil {
			return nil, httpErr{http.StatusNotFound, errors.New("the test VM is gone")}
		}
		srv := s
		if g.Mode == "sim" {
			srv = s.practice.server(s, g, sc)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		end := time.Now()
		if g.End != nil {
			end = *g.End
		}
		pts := s.timeline(ctx, srv, t, d, g.Start, end, 8, sc.Detected)
		out := checkOf(pts, g.Start, sc, g)
		if g.End != nil && g.Mode == "lab" && time.Since(*g.End) > 2*time.Minute {
			now := s.timeline(ctx, s, t, d, time.Now().Add(-time.Minute), time.Now(), 1, sc.Detected)
			if len(now) == 1 {
				ok := !now[0].Hit
				out.Normal = &ok
				if ok {
					out.Lines = append(out.Lines, "Back to normal: SANset no longer shows "+gameday.CauseName(sc.Cause)+".")
				} else {
					out.Lines = append(out.Lines, "Not back to normal yet: SANset still shows "+gameday.CauseName(now[0].Case)+". Run the undo steps, then check again in 5-10 minutes.")
				}
			}
		}
		return out, nil
	})(w, r)
}

func checkOf(pts []gamePoint, start time.Time, sc gameday.Scenario, g GameRun) gameCheck {
	out := gameCheck{Points: pts}
	seen := map[string]int{}
	for _, p := range pts {
		if p.Hit && out.FirstAt == nil {
			at := p.At
			out.FirstAt, out.Detected, out.Case = &at, true, p.Case
			out.Minutes = at.Sub(start).Minutes()
		}
		seen[cmp.Or(p.Case, p.State)]++
	}
	if out.Detected {
		out.CaseText = gameday.CauseName(out.Case)
		m := int(out.Minutes + 0.5)
		out.Lines = append(out.Lines, fmt.Sprintf("SANset saw it: %s, %d minute%s after the start (checked %d time%s).", out.CaseText, m, plural(m), len(pts), plural(len(pts))))
	} else {
		var got []string
		for k, n := range seen {
			got = append(got, fmt.Sprintf("%s (%d)", cmp.Or(gameday.CauseName(k), k), n))
		}
		slices.Sort(got)
		out.Lines = append(out.Lines, "SANset did not name it. It said: "+strings.Join(got, ", ")+".")
		if sc.Lab != nil && g.Mode == "lab" {
			out.Lines = append(out.Lines, "Why it may be missed: "+sc.Lab.Wait)
		}
	}
	out.Pages = []gamePage{{"VM page: Why is it slow", "/vms/" + g.VC + "/" + g.VM}}
	if sw := g.Vars["switch"]; sw != "" && (strings.HasPrefix(sc.Cause, "fab-") || strings.HasPrefix(sc.Cause, "fi-")) {
		out.Pages = append(out.Pages, gamePage{"Switch " + sw, "/fabric/" + sw}, gamePage{"Congestion", "/congestion"})
	}
	if strings.Contains(sc.Cause, "events") || strings.HasPrefix(sc.Cause, "host-queue-full") || slices.Contains(sc.Accept, "path-dead-events") {
		out.Pages = append(out.Pages, gamePage{"Events on " + g.Vars["host"], "/events?host=" + g.Vars["host"]})
	}
	if slices.Contains([]string{"host-scsi-aborts", "host-thinprov-space", "host-vmfs-heartbeat", "host-reservation-conflict"}, sc.Cause) { // ESXi log causes (diagnose_esxlog.go)
		out.Pages = append(out.Pages, gamePage{"Events on " + g.Vars["host"], "/events?host=" + g.Vars["host"]})
	}
	if strings.HasPrefix(sc.Cause, "host-psp") {
		out.Pages = append(out.Pages, gamePage{"Setup checks", "/checks"})
	}
	if g.Mode == "lab" {
		out.Pages = append(out.Pages, gamePage{"Incidents (tagged practice)", "/incidents"})
	}
	return out
}

// gamedayReplay shows what SANset said about a VM over a past window,
// from stored history: nothing is read from the sources.
func (s *Server) gamedayReplay(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	vc, name, ok := vmArg(q.Get("vm"))
	if !ok {
		writeErr(w, http.StatusBadRequest, errors.New("vm must be vc/name"))
		return
	}
	from, err1 := time.Parse(time.RFC3339, q.Get("from"))
	to, err2 := time.Parse(time.RFC3339, q.Get("to"))
	if err1 != nil || err2 != nil || !to.After(from) {
		writeErr(w, http.StatusBadRequest, errors.New("from and to must be RFC 3339 times, from before to"))
		return
	}
	if to.After(time.Now()) {
		to = time.Now()
	}
	if to.Sub(from) > 7*24*time.Hour {
		from = to.Add(-7 * 24 * time.Hour)
	}
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		d, err := s.vmDetail(t, vc, name)
		if err != nil {
			return nil, httpErr{http.StatusNotFound, fmt.Errorf("no VM %s in %s", name, vc)}
		}
		// Kept a minute per snapshot, VM and window (cache): the replay runs 12 diagnoses.
		key := fmt.Sprintf("%p|%s/%s|%s|%s", t, vc, name, from.Format(time.RFC3339), to.Truncate(time.Minute).Format(time.RFC3339))
		pts, err := s.replayCache.get(key, func() ([]gamePoint, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			return s.timeline(ctx, s, t, d, from, to, 12, func(c string) bool { return c != "" }), nil
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"points": pts, "causes": gameday.Causes, "layers": gameday.Layers}, nil
	})(w, r)
}

// tagPractice marks incidents on a lab game's test objects, during the game.
func (s *Server) tagPractice(ctx context.Context, rows []IncidentRow) {
	if len(rows) == 0 {
		return
	}
	runs, err := s.games().runs(ctx)
	if err != nil {
		return
	}
	for _, g := range runs {
		if g.Mode != "lab" {
			continue
		}
		end := time.Now()
		if g.End != nil {
			end = g.End.Add(30 * time.Minute)
		}
		var names []string
		for _, o := range g.Objects {
			if _, n, ok := strings.Cut(o, " "); ok && len(n) > 2 {
				names = append(names, n)
			}
		}
		for _, k := range []string{"vm", "host", "na_volume", "na_aggr"} {
			if v := g.Vars[k]; len(v) > 2 {
				names = append(names, v)
			}
		}
		if p := g.Vars["port"]; p != "" {
			names = append(names, g.Vars["switch"]+"/"+p, g.Vars["switch"]+" "+p)
		}
		for i := range rows {
			in := rows[i]
			if in.Practice != "" || in.Start.Before(g.Start.Add(-5*time.Minute)) || in.Start.After(end) {
				continue
			}
			text := in.Title + " " + in.Element
			if slices.ContainsFunc(names, func(n string) bool { return strings.Contains(text, n) }) {
				rows[i].Practice = g.Player
			}
		}
	}
}

// practiceSet holds the practice views of simulated games on this replica.
type practiceSet struct {
	mu  sync.Mutex
	m   map[string]*practiceEntry
	mem *GameBook
}

type practiceEntry struct {
	srv  *Server
	h    http.Handler
	used time.Time
}

const practiceMax = 6

func (p *practiceSet) drop(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.m, id)
}

// server is the practice view of a simulated game: a Server with its own
// caches whose metrics and events carry the game's numbers. It is reached
// only by the player's requests carrying the game's header.
func (p *practiceSet) server(s *Server, g GameRun, sc gameday.Scenario) *Server {
	return p.entry(s, g, sc).srv
}

func (p *practiceSet) entry(s *Server, g GameRun, sc gameday.Scenario) *practiceEntry {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e := p.m[g.ID]; e != nil {
		e.used = time.Now()
		return e
	}
	if p.m == nil {
		p.m = map[string]*practiceEntry{}
	}
	for len(p.m) >= practiceMax {
		var old string
		for k, e := range p.m {
			if old == "" || e.used.Before(p.m[old].used) {
				old = k
			}
		}
		delete(p.m, old)
	}
	ps := &Server{}
	sv, pv := reflect.ValueOf(s).Elem(), reflect.ValueOf(ps).Elem()
	for i := 0; i < sv.NumField(); i++ {
		if sv.Type().Field(i).IsExported() {
			pv.Field(i).Set(sv.Field(i))
		}
	}
	var end time.Time
	if g.End != nil {
		end = *g.End
	}
	if s.Metrics != nil && g.Mode == "sim" { // a lab game only hides the verdict: the numbers are the real ones
		mc := *s.Metrics
		ov := &gameday.Overlay{Rules: s.spreadGameRules(gameday.FillRules(sc.Sim, g.Vars), sc, g.Vars), Start: g.Start.Add(-gameday.SimLead), End: end}
		mc.After = ov.Apply
		ps.Metrics = &mc
	}
	if len(sc.Logs) > 0 && g.Mode == "sim" {
		var lines []gameday.LogLine
		for _, l := range sc.Logs {
			m, _ := gameday.Fill(l.Msg, g.Vars)
			l.Msg = m
			lines = append(lines, l)
		}
		ps.Events = &gameday.Events{Base: s.Events, Host: g.Vars["host"], Lines: lines, Start: g.Start.Add(-gameday.SimLead), End: end}
	}
	// Nothing that writes or runs in the background, and no sign-in of its own.
	ps.Auth, ps.UI, ps.MCP, ps.AI, ps.NewAI, ps.Brain = nil, nil, nil, nil, nil, nil
	ps.Plans, ps.Incidents, ps.Memory, ps.Investigations, ps.Games = nil, nil, nil, nil, nil
	ps.gameBlind = g.Blind
	ps.gameSim = g.Mode == "sim"
	ps.Handler()
	e := &practiceEntry{srv: ps, h: ps.siteFilter(ps.routes), used: time.Now()}
	p.m[g.ID] = e
	return e
}

// practiceView sends a player's requests that carry a running simulated
// game's header to that game's practice view. Everyone else, and every
// request without the header, gets the normal SANset.
func (s *Server) practiceView(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(practiceHeader)
		p := r.URL.Path
		if id == "" || !strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/api/gameday") ||
			p == "/api/me" || p == "/api/login" || p == "/api/logout" {
			next.ServeHTTP(w, r)
			return
		}
		user := s.requestUser(r)
		runs, err := s.games().runs(r.Context())
		var g *GameRun
		if err == nil {
			for i := range runs {
				if runs[i].ID == id && (runs[i].Mode == "sim" || runs[i].Blind) && runs[i].End == nil && runs[i].Player == user {
					g = &runs[i]
				}
			}
		}
		if g == nil {
			w.Header().Set(practiceHeader, "ended")
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set(practiceHeader, "on")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeErr(w, http.StatusForbidden, errors.New("game day practice view: changes are off while you play. Stop the game to change things"))
			return
		}
		sc, _ := gameday.Get(g.Scenario)
		s.practice.entry(s, *g, sc).h.ServeHTTP(w, r)
	})
}

// blinded is a diagnosis without its verdict: every step and number stays,
// so the player reads the evidence and names the cause.
func blinded(d *Diagnosis) *Diagnosis {
	c := *d
	v := c.Verdict
	if v.State == "cause" {
		v.Case, v.Layer, v.Detail, v.Next, v.Also = "", "", "Detective game: SANset keeps its answer to itself. Read the steps below and decide.", nil, nil
		v.Title = "Something on this VM's path is off: find it"
		v.Confidence, v.Hypotheses, v.RuledOut, v.Missing = "", nil, nil, nil // the ranked candidates name the answer
		v.Where, v.WhereText, v.Evidence = "", "", nil
		v.Budget = nil     // its parts are named after the delay centers: the steps below keep the same numbers
		v.State = "nodata" // the page then says SANset has not tied it to one cause (no team, no culprit)
	}
	c.Verdict = v
	c.Contention = nil
	// The steps keep every number, but not which one SANset blames: a step
	// it calls the cause reads as one to check, and its own summary goes.
	c.Hops = slices.Clone(c.Hops)
	for i := range c.Hops {
		// the notes under the numbers explain them ("slow drain", "reads miss the cache"): numbers and limits only
		c.Hops[i].Items = slices.Clone(c.Hops[i].Items)
		for j := range c.Hops[i].Items {
			it := &c.Hops[i].Items[j]
			it.Checks = slices.Clone(it.Checks)
			for k := range it.Checks {
				it.Checks[k].Note = ""
			}
		}
		if c.Hops[i].Status == "cause" {
			c.Hops[i].Status = "suspect"
		}
		if c.Hops[i].Status == "suspect" {
			c.Hops[i].Why = ""
		}
	}
	return &c
}

// spreadGameRules: a game whose cause sits in the storage (a QoS limit, a busy
// aggregate, an I/O limit on the group) slows every VM on the game's device,
// not only the player's VM. Without this the datastore's page showed the
// device at 20 ms and every other VM on it at its usual 1 ms. The game's VM
// rules are copied to the other VMs on the same device (at most 200).
func (s *Server) spreadGameRules(rules []gameday.Rule, sc gameday.Scenario, vars map[string]string) []gameday.Rule {
	rules = s.spreadAggrVolRules(rules)
	switch sc.Where {
	case "array", "backend", "array-port":
	default:
		return rules // a host, switch, FI or guest cause stays with the player's VM
	}
	naa := vars["naa"]
	if naa == "" || s.Snaps == nil {
		return rules
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return rules
	}
	defer ref.Release()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	vms, err := vmsOnDevices(ctx, ref.Snap, []string{naa})
	if err != nil {
		return rules
	}
	out := rules
	n := 0
	for _, r := range rules {
		if r.Labels["vm"] != vars["vm"] || !strings.HasPrefix(r.Metric, "sanset_vm_") {
			continue
		}
		for _, v := range vms {
			if v.Name == vars["vm"] && v.VC == vars["vc"] || n >= 200 {
				continue
			}
			c := r
			c.Query = []string{`vm="` + v.Name + `"`}
			c.Labels = map[string]string{"vm": v.Name, "vc": v.VC}
			out = append(out, c)
			n++
		}
	}
	return out
}

// spreadAggrVolRules: a volume_ rule labelled by aggregate (gameday
// aggrVolLatency) becomes one rule per volume on that aggregate, in its
// place (so the rules after it still win). The pages read volumes by name
// (max by volume, or one volume's max): no series carries the aggr label,
// and a rule on cluster alone would slow every volume of the cluster.
func (s *Server) spreadAggrVolRules(rules []gameday.Rule) []gameday.Rule {
	if !slices.ContainsFunc(rules, isAggrVolRule) {
		return rules
	}
	vols := map[string][]string{} // cluster/aggr -> volumes
	if s.Snaps != nil {
		if ref, err := s.Snaps.Acquire(); err == nil {
			defer ref.Release()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			for _, r := range rules {
				k := r.Labels["cluster"] + "/" + r.Labels["aggr"]
				if !isAggrVolRule(r) || vols[k] != nil {
					continue
				}
				vols[k] = []string{}
				rows, err := ref.Snap.Rows(ctx, `SELECT DISTINCT name FROM ontap_volumes WHERE cluster = ? AND aggr = ? ORDER BY name LIMIT 300`, r.Labels["cluster"], r.Labels["aggr"])
				if err != nil {
					continue
				}
				for _, row := range rows {
					vols[k] = append(vols[k], rowStr(row, "name"))
				}
			}
		}
	}
	var out []gameday.Rule
	for _, r := range rules {
		if !isAggrVolRule(r) {
			out = append(out, r)
			continue
		}
		for _, v := range vols[r.Labels["cluster"]+"/"+r.Labels["aggr"]] {
			c := r
			c.Labels = map[string]string{"cluster": r.Labels["cluster"], "volume": v}
			c.Query = append(slices.Clone(r.Query), `volume="`+v+`"`) // one volume's own page
			out = append(out, c)
		}
	}
	return out
}

func isAggrVolRule(r gameday.Rule) bool {
	return strings.HasPrefix(r.Metric, "volume_") && r.Labels["aggr"] != "" && r.Labels["volume"] == ""
}
