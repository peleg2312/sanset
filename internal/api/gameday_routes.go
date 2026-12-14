package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/gameday"
	"github.com/peleg2312/sanset/internal/logx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/vcenter"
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

// clientHeader: a browser tab's own id (sessionStorage), sent with every
// game day call. Without sign-in everyone is the same "anonymous" (or
// "demo"): the tab id keeps their games apart (one simulated game per tab,
// My games lists the tab's own runs, a practice view answers its own tab).
const clientHeader = "X-SANset-Client"

// gamePlayer is who plays: the signed-in user; without sign-in, the
// anonymous user and the start of the tab's client id ("anonymous#3f2a9c1d",
// GameRun.Client keeps the whole id); without
// that header, the anonymous user alone (as before).
func (s *Server) gamePlayer(r *http.Request) string {
	user := s.requestUser(r)
	if s.Auth != nil {
		if _, ok := s.Auth.Session(r); ok {
			return user
		}
	}
	if c := cleanClientID(r.Header.Get(clientHeader)); c != "" {
		return user + "#" + c[:min(len(c), 8)]
	}
	return user
}

// cleanClientID keeps letters, digits, - and _, at most 64 of them.
func cleanClientID(c string) string {
	var b strings.Builder
	for _, ch := range c {
		if b.Len() >= 64 {
			break
		}
		if ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_' {
			b.WriteRune(ch)
		}
	}
	return b.String()
}

func (s *Server) gamedayHome(w http.ResponseWriter, r *http.Request) {
	s.warmQuiet(pickWhere{}) // the player picks a case next: know quiet VMs by then (gameday_quiet.go)
	user := s.gamePlayer(r)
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
	// vCenters with their site: the page lets the player narrow where
	// SANset picks the test VM (optional).
	var vcs []topology.VCenterSite
	if ref, err := s.Snaps.Acquire(); err == nil {
		vcs, _ = ref.Snap.VCenterSites(r.Context())
		ref.Release()
	}
	writeJSON(w, map[string]any{"scenarios": sc, "layers": gameday.Layers, "causes": causesByLayer(), "runs": mine, "practice": notes, "user": user, "vcenters": vcs})
}

// causeOut is a cause with the layer it belongs to (the page groups the
// cause list by it).
type causeOut struct {
	Value string `json:"value"`
	Label string `json:"label"`
	Layer string `json:"layer,omitempty"`
}

// causesByLayer: every cause, with the layer of the scenarios that have it
// as their cause (the commonest, the first in the catalogue on a tie).
func causesByLayer() []causeOut {
	n := map[string]map[string]int{}
	order := map[string][]string{}
	for _, x := range gameday.All() {
		for _, c := range append([]string{x.Cause}, x.Accept...) {
			if n[c] == nil {
				n[c] = map[string]int{}
			}
			if n[c][x.Where] == 0 {
				order[c] = append(order[c], x.Where)
			}
			n[c][x.Where]++
			if c != x.Cause {
				n[c][x.Where]-- // an accepted code only names a layer when nothing else does
				n[c][x.Where+"\x00"]++
			}
		}
	}
	out := make([]causeOut, 0, len(gameday.Causes))
	for _, c := range gameday.Causes {
		o := causeOut{Value: c.Value, Label: c.Label}
		best := -1
		for _, l := range order[c.Value] {
			if v := n[c.Value][l]*100 + n[c.Value][l+"\x00"]; v > best {
				o.Layer, best = l, v
			}
		}
		out = append(out, o)
	}
	return out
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
	sc.HasSim = sc.Simulated()
	vc, name, ok := vmArg(q.Get("vm"))
	if !ok && q.Get("vm") != "" {
		writeErr(w, http.StatusBadRequest, errors.New("vm must be vc/name"))
		return
	}
	s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		mode := cmp.Or(q.Get("mode"), "lab")
		var p *gamePlan
		if q.Get("vm") == "" { // SANset picks the best matching VM (gameday_pick.go)
			d, pp, err := s.pickGameVM(r.Context(), t, sc, mode, s.gamePicker(r), typedVars(r), pickBudget, pickWhere{Site: q.Get("site"), VC: q.Get("vc")})
			if err != nil {
				return nil, httpErr{http.StatusNotFound, err}
			}
			p = pp
			p.VM = d.VC + "/" + d.Name
		} else {
			d, err := s.vmDetail(t, vc, name)
			if err != nil {
				return nil, httpErr{http.StatusNotFound, fmt.Errorf("no VM %s in %s", name, vc)}
			}
			p = s.buildPlan(r.Context(), t, sc, d, q.Get("naa"), q.Get("fabric"), typedVars(r), mode)
			p.VM = d.VC + "/" + d.Name
		}
		// The commands, the values and the test objects past the VM name the
		// answer: only a lab plan asked for on purpose (master=1, the setup
		// screen of a lab game) gets them, and never while the caller plays
		// a simulated game of this scenario.
		if q.Get("master") != "1" || s.playsSim(r, sc.ID) {
			stripPlan(p)
		}
		return p, nil
	})(w, r)
}

// stripPlan leaves what a player may see: no commands, no values, the VM
// and its host only.
func stripPlan(p *gamePlan) {
	p.Vars = nil
	p.Missing = nil
	if p.Lab != nil {
		l := *p.Lab
		l.Before, l.Do, l.Undo, l.Asks, l.Wait = nil, nil, nil, nil, ""
		p.Lab = &l
	}
	p.Objects = slices.DeleteFunc(p.Objects, func(o string) bool {
		return !strings.HasPrefix(o, "VM ") && !strings.HasPrefix(o, "host ")
	})
}

// playsSim says whether the caller has a simulated game of scenario id running.
func (s *Server) playsSim(r *http.Request, id string) bool {
	runs, err := s.games().runs(r.Context())
	if err != nil {
		return true // unsure: say less
	}
	user := s.gamePlayer(r)
	for _, g := range runs {
		if g.End == nil && g.Mode == "sim" && g.Scenario == id && g.Player == user {
			return true
		}
	}
	return false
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
	// Site, VC: with no vm, SANset picks the VM at this site / in this vCenter (both optional).
	Site string `json:"site,omitempty"`
	VC   string `json:"vc,omitempty"`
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
	if !ok && req.VM != "" {
		writeErr(w, http.StatusBadRequest, errors.New("vm must be vc/name"))
		return
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	t := ref.Snap
	user := s.gamePlayer(r)
	var sc gameday.Scenario
	var plan *gamePlan
	var d *topology.VMDetail
	if req.VM == "" { // SANset picks the VM (and, for "Surprise me", the case)
		if req.Scenario == "random" || req.Scenario == "" {
			sc, d, _, err = s.pickRandomGame(r.Context(), t, req.Level, req.Mode, s.gamePicker(r), req.Vars, pickWhere{Site: req.Site, VC: req.VC})
		} else if sc, ok = gameday.Get(req.Scenario); !ok {
			err = errors.New("unknown scenario")
		} else {
			d, _, err = s.pickGameVM(r.Context(), t, sc, req.Mode, s.gamePicker(r), req.Vars, pickBudget, pickWhere{Site: req.Site, VC: req.VC})
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		vc, name, req.Scenario = d.VC, d.Name, sc.ID
	} else if d, err = s.vmDetail(t, vc, name); err != nil {
		writeErr(w, http.StatusNotFound, fmt.Errorf("no VM %s in %s", name, vc))
		return
	}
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
	for k, x := range plan.simVars {
		vars[k] = x
	}
	for _, v := range plan.Vars {
		vars[v.Key] = v.Value
	}
	g := GameRun{ID: newPlanID(), Scenario: sc.ID, Mode: req.Mode, Player: user, VC: vc, VM: name, NAA: plan.NAA, Fabric: plan.Fabric,
		Vars: vars, Objects: plan.Objects, Start: time.Now().Truncate(time.Second), Status: "running", Blind: req.Blind}
	if strings.Contains(user, "#") {
		g.Client = cleanClientID(r.Header.Get(clientHeader)) // the page lists its own tab's runs
	}
	if p := strings.TrimSpace(req.Player); p != "" && p != user {
		g.Player, g.Master = p, user
	}
	if sc.Root != nil {
		pickRoot(&g, sc.Root.Kind, plan.shares, strings.TrimSpace(req.Vars["root"]))
		rootObjectVars(r.Context(), t, &g) // root_host, root_na_*, root_pmax_*, root_pf_* for rootLoad
		// root_mate: the owner node's other LIF (a path-lif root is one of the two)
		switch g.Vars["root"] {
		case g.Vars["lif_owner_a"]:
			g.Vars["root_mate"] = g.Vars["lif_owner_b"]
		case g.Vars["lif_owner_b"]:
			g.Vars["root_mate"] = g.Vars["lif_owner_a"]
		default:
			if sc.Root.Kind == "path-lif" {
				g.Vars["root_mate"] = cmp.Or(g.Vars["lif_owner_b"], g.Vars["lif_owner_a"])
			}
		}
	}
	var blocking *GameRun
	err = s.games().update(r.Context(), func(runs []GameRun) ([]GameRun, error) {
		for _, x := range runs {
			if x.End == nil && x.Player == g.Player && x.Mode == "sim" && g.Mode == "sim" {
				blocking = &x
				return nil, errors.New("a simulated game is already running for " + g.Player + ": stop it first")
			}
		}
		return append(runs, g), nil
	})
	if blocking != nil { // say which game, so the page can offer to open or stop it
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{"Error": err.Error(), "run": blocking.ID, "start": blocking.Start,
			"player": blocking.Player, "title": gameday.Codename(blocking.Scenario)})
		return
	}
	if err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, s.gameViewOf(g, user))
}

// gameFor finds a run the user plays or set up.
func (s *Server) gameFor(r *http.Request) (GameRun, string, error) {
	user := s.gamePlayer(r)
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
		if a.Fix != "" && !slices.ContainsFunc(fixOptions(sc, g.ID), func(o fixChoice) bool { return o.Value == a.Fix || o.Label == a.Fix }) {
			return errors.New("that fix is not one of the choices") // a silent +0 read as a wrong fix
		}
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

// plainCode turns a diagnosis code into words when nothing better is known
// ("host-over-group" -> "host over group"; "clean" -> "nothing wrong").
func plainCode(k string) string {
	switch k {
	case "clean":
		return "nothing wrong"
	case "nodata":
		return "no data"
	}
	return strings.ReplaceAll(k, "-", " ")
}

func checkOf(pts []gamePoint, start time.Time, sc gameday.Scenario, g GameRun) gameCheck {
	out := gameCheck{Points: pts}
	seen := map[string]int{}
	title := map[string]string{} // a code the player's cause list does not have: SANset's own words for it
	for _, p := range pts {
		if k := cmp.Or(p.Case, p.State); title[k] == "" && p.Title != "" {
			title[k] = p.Title
		}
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
			name := gameday.CauseName(k)
			if name == k { // an internal code (host-over-group, pmax-pool): never shown as such
				name = cmp.Or(strings.TrimSuffix(title[k], "."), plainCode(k))
			}
			got = append(got, fmt.Sprintf("%s (%d time%s)", name, n, plural(n)))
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
	// inv: the game's inventory overlay (gameday_inv.go), nil without one.
	// Rebuilt when a new snapshot comes in, closed when the entry goes.
	inv *Snapshots
}

const practiceMax = 6

func (p *practiceSet) drop(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.remove(id)
}

// remove forgets a practice view (under mu) and closes its inventory overlay.
func (p *practiceSet) remove(id string) {
	if e := p.m[id]; e != nil {
		closeGameSnaps(e.inv)
	}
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
		if e.inv == nil || s.Snaps == nil || gameSnapsBase(e.inv) == snapSHA(s.Snaps) {
			e.used = time.Now()
			return e
		}
		p.remove(g.ID) // a new snapshot: lay the game's inventory over it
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
		p.remove(old)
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
	var inv *Snapshots
	if s.Metrics != nil && g.Mode == "sim" { // a lab game only hides the verdict: the numbers are the real ones
		mc := *s.Metrics
		ov := &gameday.Overlay{Rules: s.spreadGameRules(gameday.FillRules(sc.Sim, g.Vars), sc, g.Vars), Start: g.Start.Add(-gameday.SimLead), End: end}
		mc.After = ov.Apply
		ps.Metrics = &mc
		ps.game = newGameFocus(g, sc, ov.Rules)
		ps.gameOv = ov
		// The 20 s store (fine.go): its sanset_vm20s_ series are the 20 s
		// forms of sanset_vm_ ones, so the game's VM rules lay over them too
		// (the VM chart drew the normal 20 s line next to a slow 5-minute one).
		ps.Fine = nil
		for _, f := range s.Fine {
			fc := *f
			fc.After = func(q string, ser []metrics.Series, start, end time.Time, step time.Duration) []metrics.Series {
				return ov.Apply(strings.ReplaceAll(q, vcenter.FinePrefix, "sanset_vm_"), ser, start, end, step)
			}
			ps.Fine = append(ps.Fine, &fc)
		}
	}
	if len(sc.Logs) > 0 && g.Mode == "sim" {
		var lines []gameday.LogLine
		for _, l := range sc.Logs {
			l.Msg, _ = gameday.Fill(l.Msg, g.Vars)
			if l.Hosts != "" {
				l.Hosts, _ = gameday.Fill(l.Hosts, g.Vars)
				l.Hosts = strings.Join(slices.DeleteFunc(strings.Split(l.Hosts, ","), func(h string) bool { return strings.HasPrefix(strings.TrimSpace(h), "<") }), ",")
			}
			lines = append(lines, l)
		}
		ps.Events = &gameday.Events{Base: s.Events, Host: g.Vars["host"], Lines: lines, Start: g.Start.Add(-gameday.SimLead), End: end}
	}
	if g.Mode == "sim" && (len(sc.Inv) > 0 || len(sc.Changes) > 0) && s.Snaps != nil {
		// Inventory facts (a zone member gone, dead paths, a port-channel
		// member down, Changes rows): the practice view reads its own copy
		// of the snapshot's views (gameday_inv.go). Unchanged on failure.
		if snaps, err := s.gameSnaps(g, sc); err == nil {
			ps.Snaps, inv = snaps, snaps
		} else {
			slog.Warn("game day: inventory overlay", "game", g.ID, "err", err)
		}
	}
	// Nothing that writes or runs in the background, and no sign-in of its
	// own. Incident memory stays, read only: practiceView refuses every
	// change, and the pages' notes and similar incidents answer as usual
	// (they answered 503 in a game).
	ps.Auth, ps.UI, ps.MCP, ps.AI, ps.NewAI, ps.Brain = nil, nil, nil, nil, nil, nil
	// Incidents stay, read only (inGame): Home kept its real open problems
	// (they dropped 13 rows and the incidents tile said the engine was off).
	ps.Plans, ps.Investigations, ps.Games = nil, nil, nil
	ps.inGame = true
	ps.gameBlind = g.Blind
	ps.gameSim = g.Mode == "sim"
	ps.Handler()
	e := &practiceEntry{srv: ps, h: ps.siteFilter(ps.routes), used: time.Now(), inv: inv}
	p.m[g.ID] = e
	return e
}

// snapSHA is the live snapshot's identity ("" when none).
func snapSHA(p *Snapshots) string {
	sha, _ := p.Info()
	return sha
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
		user := s.gamePlayer(r)
		runs, err := s.games().runs(r.Context())
		var g *GameRun
		if err == nil {
			for i := range runs {
				if runs[i].ID == id && (runs[i].Mode == "sim" || runs[i].Blind) && runs[i].End == nil {
					g = &runs[i]
				}
			}
		}
		if g != nil && g.Player != user {
			// Another player's game: say so, never answer with the normal
			// numbers as if they were the game's.
			w.Header().Set(practiceHeader, "other")
			writeErr(w, http.StatusForbidden, fmt.Errorf("this game belongs to %s: open your own game, or stop the practice view", g.Player))
			return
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
	v.Culprit, v.When = nil, "" // the culprit and the cause's time name the answer (diagnose_culprit.go)
	v.Began = 0                 // SANset's own onset goes with its verdict; What changed rows keep their times
	c.Verdict = v
	c.Layers = blindLayers(c.Layers) // the measured split, without the verdict's place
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
				blindLimit(&it.Checks[k])
				it.Checks[k].Note = blindNote(it.Checks[k])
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

// blindLimit: a limit is a fact, not a verdict. In a detective game a
// check that puts a limit next to the load against it ("scsi0:2 at 150
// IOPS; the VM does 150 IOPS", "Load against its host I/O limit 100%")
// answers the case in one cell: it keeps the limit only, with no state of
// its own, and the load stays in its own cell (the step's IOPS).
func blindLimit(c *Check) {
	switch {
	case strings.HasPrefix(c.Label, "Virtual disk IOPS limit"):
		c.Note, _, _ = strings.Cut(c.Note, "; the VM does")
		c.State = "ok"
	case c.Label == "Load against its host I/O limit":
		_, lim, ok := strings.Cut(c.Note, " of ")
		if !ok {
			lim = "set"
		}
		*c = Check{Label: "Host I/O limit (Unisphere)", Unit: "text", State: "ok", Note: lim}
	}
}

// blindNote is what a detective game keeps of a check's note: the value of
// a text check ("RR, IOPS 1000", "4 active", "64": the note is the value)
// and the object a number belongs to ("port 0e", "device 04E53"), never
// SANset's explanation after ": " ("one path carries all I/O", "hosts are
// told to wait").
func blindNote(c Check) string {
	head, _, _ := strings.Cut(c.Note, ": ")
	if c.Unit == "text" {
		return head
	}
	return reNoteIdentity.FindString(head)
}

var reNoteIdentity = regexp.MustCompile(`\b(?:port|LIF|director|device|member|vmhba\d+|HBA|disk|SDS|zone|path|node|volume|LUN)\s+[\w./:-]*\w`)

// spreadGameRules: a game's effect reaches what shares the saturated
// resource (gameday.Scenario.Spread). Without it the datastore's page showed
// the device at 20 ms and every other VM on it at its usual 1 ms, and a
// "whole volume slows down" story had one slow LUN. For each scope:
//   - the game VM's rules (sanset_vm_*: every one for the device scope, the
//     latency ones at Value x Factor otherwise) are copied to the other VMs
//     of the scope (at most spreadMaxVMs);
//   - its ESXi per-LUN rules (sanset_esx_lun_*) to the scope's devices;
//   - its object latency rules to the scope's other objects of that kind
//     (lun_ on the volume's LUNs, volume_ on the aggregate's volumes,
//     sanset_powermax_device_ on the group's devices, sanset_powerflex_volume_
//     on the pool's volumes).
//
// Copies go before the game's own rules, so the game's own object keeps its
// value. A scenario without Spread whose cause is in the array, back end or
// array port spreads to its device (the old rule); others stay with the VM.
func (s *Server) spreadGameRules(rules []gameday.Rule, sc gameday.Scenario, vars map[string]string) []gameday.Rule {
	rules = s.spreadAggrVolRules(rules)
	if s.Snaps == nil {
		return rules
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return rules
	}
	defer ref.Release()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rules = parentRules(ctx, ref.Snap, rules, vars, s.hbaWWPNs)
	rules = pathRules(ctx, ref.Snap, rules, sc, gameday.FillInv(sc.Inv, vars))
	rules = append(lifDownRules(ctx, ref.Snap, rules, gameday.FillInv(sc.Inv, vars)), rules...)
	spreads := sc.Spread
	if len(spreads) == 0 {
		switch sc.Where {
		case "array", "backend", "array-port":
			spreads = []gameday.Spread{{Scope: gameday.SpreadDevice}}
		case "switch", "fi":
			// a fabric or FI cause slows the other hosts behind the same
			// FI port-channel too, a little less than the player's VM
			if vars["fi"] == "" {
				return memberLabels(ctx, ref.Snap, rules, vars)
			}
			spreads = []gameday.Spread{{Scope: gameday.SpreadFIPC, Factor: 0.6}}
		default:
			return memberLabels(ctx, ref.Snap, rules, vars) // a host or guest cause stays with the player's VM
		}
	}
	var copies []gameday.Rule
	seenVM := map[string]bool{vars["vc"] + "/" + vars["vm"]: true}
	for _, sp := range spreads {
		got, err := spreadScopeOf(ctx, ref.Snap, sp.Scope, vars)
		if err != nil {
			continue
		}
		copies = append(copies, cappedGroup(rules, got, sp.Scope, vars)...)
		copies = append(copies, spreadCopies(rules, got, sp.Scope, cmp.Or(sp.Factor, 1), vars, seenVM)...)
	}
	return memberLabels(ctx, ref.Snap, append(copies, rules...), vars)
}

// parentRules keeps a parent's own numbers in line with its members'
// (docs/gamedays.md "Overlay engine", parents follow their members):
//   - an HBA rule on a whole host ({vc, host}: rootLoad's half on each HBA)
//     becomes one rule per HBA (by WWPN) with the same value, so the host's
//     "HBAs together" (a sum over its HBAs) carries it on every HBA, not once;
//   - a PowerMax storage group's response time set by the game gets its
//     device on the game's path at a little more (when the game sets none),
//     and a device rule below the group's pulls the group down to it: a
//     group's I/O-weighted time is never above every member's.
func parentRules(ctx context.Context, t *topology.Snapshot, rules []gameday.Rule, vars map[string]string, hbaWWPNs func(ctx context.Context, vc, host string) []string) []gameday.Rule {
	col := func(q string, args ...any) []string {
		rows, err := t.Rows(ctx, q, args...)
		if err != nil {
			return nil
		}
		var o []string
		for _, r := range rows {
			for _, x := range r {
				if x != nil && fmt.Sprint(x) != "" {
					o = append(o, fmt.Sprint(x))
				}
			}
		}
		return o
	}
	wwpns := map[string][]string{}
	var out []gameday.Rule
	for _, r := range rules {
		if !strings.HasPrefix(r.Metric, "sanset_esx_hba_") || r.Labels["host"] == "" || r.Labels["wwpn"] != "" || r.Labels["hba"] != "" || r.Add {
			out = append(out, r)
			continue
		}
		k := r.Labels["vc"] + "/" + r.Labels["host"]
		ws, ok := wwpns[k]
		if !ok {
			if hbaWWPNs != nil {
				ws = hbaWWPNs(ctx, r.Labels["vc"], r.Labels["host"]) // as the HBA series spell them
			}
			if len(ws) == 0 {
				ws = col(`SELECT b.wwpn FROM hbas b JOIN hosts h ON h.id = b.host_id JOIN vcenters c ON c.id = h.vc_id WHERE c.name = ? AND h.name = ? ORDER BY b.wwpn`, r.Labels["vc"], r.Labels["host"])
			}
			wwpns[k] = ws
		}
		if len(ws) == 0 {
			out = append(out, r)
			continue
		}
		for _, w := range ws {
			c := r
			c.Labels = maps.Clone(r.Labels)
			c.Labels["wwpn"] = w // each HBA reads the rule's value, as before (rootLoad: half on each)
			out = append(out, c)
		}
	}
	rules = out
	// NetApp: an aggregate's disks busy on average: each of its disks about
	// that busy (the per-disk table), unless the game sets disks itself
	if !slices.ContainsFunc(rules, func(r gameday.Rule) bool { return r.Metric == "disk_busy" }) {
		for _, r := range rules {
			if r.Metric == "aggr_disk_busy" && !r.Plus && r.Factor == 0 && r.Labels["aggr"] != "" {
				c := r
				c.Metric, c.Jitter, c.Add, c.Query = "disk_busy", 0.08, false, nil
				c.Labels = map[string]string{"cluster": r.Labels["cluster"], "aggr": r.Labels["aggr"]}
				rules = append(rules, c)
			}
		}
	}
	// PowerMax: the group's response time and the device on the game's path
	arr, sg := vars["pmax_array"], vars["pmax_sg"]
	if arr == "" || sg == "" || vars["naa"] == "" {
		return rules
	}
	dev := col(`SELECT dev_id FROM pmax_volumes WHERE array = ? AND naa = ? LIMIT 1`, arr, vars["naa"])
	if len(dev) == 0 {
		return rules
	}
	for _, side := range []string{"write", "read"} {
		gm, dm := "sanset_powermax_storage_group_"+side+"_response_time", "sanset_powermax_device_"+side+"_response_time"
		gi, di := -1, -1
		for i, r := range rules {
			switch {
			case r.Metric == gm && r.Labels["array"] == arr && r.Labels["id"] == sg && !r.Plus && r.Factor == 0 && !r.Add:
				gi = i
			case r.Metric == dm && r.Labels["array"] == arr && r.Labels["device"] == dev[0] && !r.Plus && r.Factor == 0:
				di = i
			}
		}
		switch {
		case gi < 0:
		case di < 0:
			g := rules[gi]
			rules = append(rules, gameday.Rule{Metric: dm, Labels: map[string]string{"array": arr, "device": dev[0]}, Value: g.Value * 1.05, From: g.From, Until: g.Until})
		case rules[di].Value < rules[gi].Value:
			rules[gi].Value = rules[di].Value * 0.95
		}
	}
	return rules
}

// lifDownRules: an FC LIF the game takes down (Inv lif-down) carries
// nothing from when it went down (its fc_lif_labels down rule's From):
// the node port under it reads idle when every LIF on that port is down,
// and so does the MDS port it logged in on when every login there is a
// down LIF (busy %, utilisation and bytes), so no page shows a down LIF
// with traffic.
func lifDownRules(ctx context.Context, t *topology.Snapshot, rules []gameday.Rule, inv []gameday.InvRule) []gameday.Rule {
	type lif struct{ cluster, name, wwpn, node, port string }
	var down []lif
	from := map[string]time.Duration{}
	for _, r := range rules {
		if r.Metric == "fc_lif_labels" && r.Labels["state"] == "down" {
			k := r.Labels["cluster"] + "/" + r.Labels["lif"]
			if f, ok := from[k]; !ok || r.From < f {
				from[k] = r.From
			}
		}
	}
	for _, x := range inv {
		if x.Kind != gameday.InvLIFDown {
			continue
		}
		rows, err := t.Rows(ctx, `SELECT lower(wwpn) AS wwpn, COALESCE(NULLIF(node, ''), home_node, '') AS node, COALESCE(NULLIF(port, ''), home_port, '') AS port
 FROM ontap_lifs WHERE cluster = ? AND name = ?`, x.Args["cluster"], x.Args["lif"])
		if err != nil || len(rows) == 0 {
			continue
		}
		down = append(down, lif{x.Args["cluster"], x.Args["lif"], rowStr(rows[0], "wwpn"), rowStr(rows[0], "node"), rowStr(rows[0], "port")})
	}
	if len(down) == 0 {
		return nil
	}
	isDown := map[string]bool{}
	for _, l := range down {
		isDown[l.wwpn] = true
	}
	var out []gameday.Rule
	seen := map[string]bool{}
	for _, l := range down {
		f := from[l.cluster+"/"+l.name]
		// the node port: idle when all its LIFs are down
		if l.node != "" && l.port != "" && !seen["np "+l.cluster+l.node+l.port] {
			seen["np "+l.cluster+l.node+l.port] = true
			on, _ := t.Rows(ctx, `SELECT lower(wwpn) AS wwpn FROM ontap_lifs WHERE cluster = ? AND COALESCE(NULLIF(node, ''), home_node) = ? AND COALESCE(NULLIF(port, ''), home_port) = ?`, l.cluster, l.node, l.port)
			if !slices.ContainsFunc(on, func(r map[string]any) bool { return !isDown[rowStr(r, "wwpn")] }) {
				for _, m := range []string{"fcp_util_percent", "fcp_read_percent", "fcp_write_percent"} {
					out = append(out, gameday.Rule{Metric: m, Labels: map[string]string{"cluster": l.cluster, "node": l.node, "port": l.port}, Value: 0.2, From: f})
				}
			}
		}
		// the MDS port it logged in on: idle when all its logins are down LIFs
		at, _ := t.Rows(ctx, `SELECT switch, port FROM fabric_logins WHERE lower(wwpn) = ?`, l.wwpn)
		for _, a := range at {
			sw, pt := rowStr(a, "switch"), rowStr(a, "port")
			if seen["mds "+sw+pt] {
				continue
			}
			seen["mds "+sw+pt] = true
			on, _ := t.Rows(ctx, `SELECT lower(wwpn) AS wwpn FROM fabric_logins WHERE switch = ? AND port = ?`, sw, pt)
			if slices.ContainsFunc(on, func(r map[string]any) bool { return !isDown[rowStr(r, "wwpn")] }) {
				continue
			}
			lb := map[string]string{"instance": sw, "port": pt} // the MDS series name the switch in instance
			out = append(out,
				gameday.Rule{Metric: "sanset_mds_port_utilization_ratio", Labels: lb, Value: 0.0005, From: f},
				gameday.Rule{Metric: "sanset_mds_port_rx_bytes_per_second", Labels: lb, Value: 2000, From: f},
				gameday.Rule{Metric: "sanset_mds_port_tx_bytes_per_second", Labels: lb, Value: 2000, From: f})
		}
	}
	return out
}

// hbaWWPNs: the WWPNs of a host's HBA series, spelled as the source sends
// them (the spelling differs by source), from the last hour.
func (s *Server) hbaWWPNs(ctx context.Context, vc, host string) []string {
	if s.Metrics == nil {
		return nil
	}
	m, err := s.instant(ctx, `max by (wwpn) (last_over_time(sanset_esx_hba_read_iops{vc=`+promQ(vc)+`,host=`+promQ(host)+`}[1h]))`, func(l map[string]string) string { return l["wwpn"] })
	if err != nil {
		return nil
	}
	var out []string
	for w := range m {
		if w != "" {
			out = append(out, w)
		}
	}
	slices.Sort(out)
	return out
}

// cappedGroup: a PowerMax group held at its host I/O limit (a host I/O
// limit rule and the group's IOPS set under it) holds every device of the
// group, and the VMs on them, back alike: their IOPS and MB/s go down to
// the share the limit leaves after the loads the game adds (Plus) on its
// devices, so the devices never sum to more than the capped group.
func cappedGroup(rules []gameday.Rule, sc spreadScope, scope string, vars map[string]string) []gameday.Rule {
	if scope != gameday.SpreadSG {
		return nil
	}
	usual, _ := strconv.ParseFloat(vars["pmax_sg_iops"], 64)
	limit, held, plus := 0.0, 0.0, 0.0
	for _, r := range rules {
		switch {
		case r.Metric == "sanset_powermax_sg_host_io_limit_iops" && r.Labels["sg"] == vars["pmax_sg"]:
			limit = r.Value
		case r.Metric == "sanset_powermax_storage_group_host_ios" && r.Labels["id"] == vars["pmax_sg"] && !r.Plus && r.Factor == 0:
			held = r.Value
		case r.Metric == "sanset_powermax_device_io_rate" && r.Plus && r.Labels["array"] == vars["pmax_array"] && slices.Contains(sc.objs["device"], r.Labels["device"]):
			plus += r.Value
		}
	}
	if limit <= 0 || held <= 0 || usual <= 0 {
		return nil
	}
	f := min(1, max(0.05, (held-plus)/usual))
	if f >= 0.99 {
		return nil
	}
	var out []gameday.Rule
	if !slices.ContainsFunc(rules, func(r gameday.Rule) bool {
		return r.Metric == "sanset_powermax_storage_group_host_mbs" && r.Factor != 0
	}) {
		out = append(out, gameday.Rule{Metric: "sanset_powermax_storage_group_host_mbs", Labels: map[string]string{"array": vars["pmax_array"], "id": vars["pmax_sg"]}, Factor: f})
	}
	for _, d := range sc.objs["device"] {
		for _, m := range []string{"sanset_powermax_device_io_rate", "sanset_powermax_device_host_mbs"} {
			out = append(out, gameday.Rule{Metric: m, Labels: map[string]string{"array": vars["pmax_array"], "device": d}, Factor: f})
		}
	}
	for _, v := range sc.vms {
		for _, m := range []string{"sanset_vm_read_iops", "sanset_vm_write_iops", "sanset_vm_read_kbps", "sanset_vm_write_kbps"} {
			out = append(out, gameday.Rule{Metric: m, Labels: map[string]string{"vm": v.Name, "vc": v.VC}, Query: []string{`vm="` + v.Name + `"`}, Factor: f})
		}
	}
	return out
}

// memberLabels gives a PowerFlex volume's rules its pool (the series
// carry it): a read over the pool's volumes ({system, pool}) then holds
// them (gameday aggCovers), so the pool's worst volume, its MB/s and its
// I/O-weighted latency follow the volumes the game changes.
func memberLabels(ctx context.Context, t *topology.Snapshot, rules []gameday.Rule, vars map[string]string) []gameday.Rule {
	pool := map[string]string{} // system/volume -> pool
	for i, r := range rules {
		if !strings.HasPrefix(r.Metric, "sanset_powerflex_volume_") || r.Labels["volume"] == "" || r.Labels["pool"] != "" || r.Add {
			continue
		}
		k := r.Labels["system"] + "/" + r.Labels["volume"]
		p, ok := pool[k]
		if !ok {
			if rows, err := t.Rows(ctx, `SELECT pool FROM pflex_volumes WHERE system = ? AND name = ? LIMIT 1`, r.Labels["system"], r.Labels["volume"]); err == nil && len(rows) > 0 {
				p = rowStr(rows[0], "pool")
			}
			pool[k] = p
		}
		if p != "" {
			rules[i].Labels = maps.Clone(r.Labels)
			rules[i].Labels["pool"] = p
		}
	}
	return rules
}

const spreadMaxVMs = 800

// spreadJitter: the neighbours a Spread slows differ by up to 12% from one
// another (per object, fixed), not all at one synthetic 8.5 ms.
const spreadJitter = 0.12

// spreadScope is what one Spread scope reaches.
type spreadScope struct {
	vms  []objVM
	naas []string
	// objs: label -> the other objects of that kind ("lun", "volume", "device").
	objs map[string][]string
}

func spreadScopeOf(ctx context.Context, t *topology.Snapshot, scope string, v map[string]string) (spreadScope, error) {
	out := spreadScope{objs: map[string][]string{}}
	col := func(q string, args ...any) []string {
		rows, err := t.Rows(ctx, q, args...)
		if err != nil {
			return nil
		}
		var o []string
		for _, r := range rows {
			for _, x := range r {
				if s := fmt.Sprint(x); s != "" && x != nil {
					o = append(o, s)
				}
			}
		}
		return o
	}
	var hosts []string
	switch scope {
	case gameday.SpreadDevice:
		out.naas = []string{v["naa"]}
	case gameday.SpreadLUNSiblings, gameday.SpreadVolume:
		out.naas = col(`SELECT l.naa FROM ontap_luns o JOIN luns l ON l.id = o.lun_id WHERE o.cluster = ? AND o.volume = ? ORDER BY l.naa LIMIT 300`, v["na_cluster"], v["na_volume"])
		out.objs["lun"] = col(`SELECT name FROM ontap_luns WHERE cluster = ? AND volume = ? ORDER BY name LIMIT 300`, v["na_cluster"], v["na_volume"])
	case gameday.SpreadAggr:
		out.naas = col(`SELECT l.naa FROM ontap_volumes ov JOIN ontap_luns o ON o.cluster = ov.cluster AND o.svm = ov.svm AND o.volume = ov.name
 JOIN luns l ON l.id = o.lun_id WHERE ov.cluster = ? AND ov.aggr = ? ORDER BY l.naa LIMIT 300`, v["na_cluster"], v["na_aggr"])
		out.objs["volume"] = col(`SELECT DISTINCT name FROM ontap_volumes WHERE cluster = ? AND aggr = ? ORDER BY name LIMIT 300`, v["na_cluster"], v["na_aggr"])
	case gameday.SpreadSG:
		out.naas = col(`SELECT p.naa FROM pmax_vol_sgs g JOIN pmax_volumes p ON p.id = g.volume WHERE p.array = ? AND g.sg = ? AND p.naa IS NOT NULL ORDER BY p.dev_id LIMIT 300`, v["pmax_array"], v["pmax_sg"])
		out.objs["device"] = col(`SELECT p.dev_id FROM pmax_vol_sgs g JOIN pmax_volumes p ON p.id = g.volume WHERE p.array = ? AND g.sg = ? ORDER BY p.dev_id LIMIT 300`, v["pmax_array"], v["pmax_sg"])
		out.objs["device_of_naa"] = col(`SELECT dev_id FROM pmax_volumes WHERE array = ? AND naa = ? LIMIT 1`, v["pmax_array"], v["naa"])
	case gameday.SpreadPool:
		out.naas = col(`SELECT l.naa FROM pflex_volumes p JOIN luns l ON l.id = p.lun_id WHERE p.system = ? AND p.pool = ? ORDER BY l.naa LIMIT 300`, v["pf_system"], v["pf_pool"])
		out.objs["volume"] = col(`SELECT name FROM pflex_volumes WHERE system = ? AND pool = ? ORDER BY name LIMIT 300`, v["pf_system"], v["pf_pool"])
	case gameday.SpreadArray:
		if v["pmax_array"] != "" {
			out.naas = col(`SELECT naa FROM pmax_volumes WHERE array = ? AND naa IS NOT NULL ORDER BY dev_id LIMIT 300`, v["pmax_array"])
		} else if v["na_cluster"] != "" {
			out.naas = col(`SELECT l.naa FROM ontap_luns o JOIN luns l ON l.id = o.lun_id WHERE o.cluster = ? ORDER BY l.naa LIMIT 300`, v["na_cluster"])
		}
	case gameday.SpreadHost:
		hosts = []string{v["host"]}
	case gameday.SpreadFIPC:
		dom, side, _ := strings.Cut(v["fi"], " ")
		if dom == "" {
			return out, errors.New("no FI")
		}
		hosts = col(`SELECT DISTINCT h.name FROM ucs_vhbas u JOIN hbas b ON b.wwpn = u.wwpn JOIN hosts h ON h.id = b.host_id
 WHERE u.domain = ? AND u.fi = ? ORDER BY h.name LIMIT 64`, dom, side)
	default:
		return out, fmt.Errorf("unknown spread scope %q", scope)
	}
	if len(hosts) > 0 {
		ph := strings.TrimSuffix(strings.Repeat("?,", len(hosts)), ",")
		args := make([]any, len(hosts))
		for i, h := range hosts {
			args[i] = h
		}
		rows, err := t.Rows(ctx, `SELECT c.name AS vc, v.name AS vm, v.host_name AS host FROM vms v JOIN vcenters c ON c.id = v.vc_id
 WHERE v.host_name IN (`+ph+`) ORDER BY v.host_name, v.name LIMIT 400`, args...)
		if err != nil {
			return out, err
		}
		for _, r := range rows {
			out.vms = append(out.vms, objVM{VC: rowStr(r, "vc"), Name: rowStr(r, "vm"), Host: rowStr(r, "host")})
		}
		return out, nil
	}
	vms, err := vmsOnDevices(ctx, t, slices.DeleteFunc(slices.Clone(out.naas), func(n string) bool { return n == "" }))
	out.vms = vms
	return out, err
}

// isLatencyMetric: a latency or response time (what a shared resource
// spreads), not a load.
func isLatencyMetric(m string) bool {
	return strings.Contains(m, "latency") || strings.Contains(m, "response_time") || strings.HasSuffix(m, "_ms")
}

// scaledRule is rule r at factor f: Value x f, a Factor rule's rise x f.
func scaledRule(r gameday.Rule, f float64) gameday.Rule {
	if f == 1 {
		return r
	}
	if r.Factor != 0 {
		r.Factor = 1 + (r.Factor-1)*f
		return r
	}
	r.Value *= f
	return r
}

func spreadCopies(rules []gameday.Rule, sc spreadScope, scope string, f float64, vars map[string]string, seenVM map[string]bool) []gameday.Rule {
	var out []gameday.Rule
	all := scope == gameday.SpreadDevice // the device: every VM rule, as the game VM's
	n := 0
	for _, v := range sc.vms {
		k := v.VC + "/" + v.Name
		if seenVM[k] || n >= spreadMaxVMs {
			continue
		}
		seenVM[k] = true
		n++
		for _, r := range rules {
			if r.Labels["vm"] != vars["vm"] || !strings.HasPrefix(r.Metric, "sanset_vm_") || !all && !isLatencyMetric(r.Metric) {
				continue
			}
			c := scaledRule(r, f)
			c.Jitter = spreadJitter
			c.AtLeast = !r.Plus && r.Factor == 0 && isLatencyMetric(r.Metric) // an already slower neighbour stays slower
			c.Query = []string{`vm="` + v.Name + `"`}
			c.Labels = map[string]string{"vm": v.Name, "vc": v.VC}
			out = append(out, c)
		}
	}
	for _, r := range rules {
		// one device, or one host's own devices: no other device to copy to
		if scope == gameday.SpreadDevice || scope == gameday.SpreadHost || !strings.HasPrefix(r.Metric, "sanset_esx_lun_") || !isLatencyMetric(r.Metric) {
			continue
		}
		own := r.Labels["naa"]
		if own == "" {
			continue
		}
		for _, naa := range sc.naas {
			if naa == own {
				continue
			}
			c := scaledRule(r, f)
			c.Jitter = spreadJitter
			c.Labels = map[string]string{"naa": naa}
			c.Query = nil
			out = append(out, c)
		}
	}
	// object rules: the same kind of object in the scope
	objRule := func(r gameday.Rule, key, own string, others []string) {
		for _, o := range others {
			if o == own {
				continue
			}
			c := scaledRule(r, f)
			c.Jitter = spreadJitter
			c.Labels = maps.Clone(r.Labels)
			c.Labels[key] = o
			c.Query = nil
			for _, q := range r.Query {
				if !strings.Contains(q, own) {
					c.Query = append(c.Query, q)
				}
			}
			out = append(out, c)
		}
	}
	for _, r := range rules {
		if !isLatencyMetric(r.Metric) || r.Add {
			continue
		}
		switch {
		case strings.HasPrefix(r.Metric, "lun_") && r.Labels["lun"] != "" && r.Labels["lun"] == vars["na_lun"] && len(sc.objs["lun"]) > 0:
			objRule(r, "lun", vars["na_lun"], sc.objs["lun"])
		case strings.HasPrefix(r.Metric, "lun_") && r.Labels["lun"] != "" && r.Labels["lun"] == vars["na_lun"] && scope == gameday.SpreadAggr:
			// the LUNs of the aggregate's other volumes (their pages and
			// the aggregate's volume table read LUN latency by volume)
			for _, o := range sc.objs["volume"] {
				if o == vars["na_volume"] {
					continue
				}
				c := scaledRule(r, f)
				c.Jitter = spreadJitter
				c.Labels = map[string]string{"cluster": r.Labels["cluster"], "volume": o}
				c.Query = nil
				out = append(out, c)
			}
		case strings.HasPrefix(r.Metric, "volume_") && scope == gameday.SpreadAggr && r.Labels["volume"] == vars["na_volume"] && r.Labels["volume"] != "":
			objRule(r, "volume", vars["na_volume"], sc.objs["volume"])
		case strings.HasPrefix(r.Metric, "sanset_powermax_device_") && len(sc.objs["device_of_naa"]) > 0 && r.Labels["device"] == sc.objs["device_of_naa"][0]:
			objRule(r, "device", r.Labels["device"], sc.objs["device"])
		case strings.HasPrefix(r.Metric, "sanset_powerflex_volume_") && scope == gameday.SpreadPool && r.Labels["volume"] == vars["pf_volume"] && r.Labels["volume"] != "":
			objRule(r, "volume", vars["pf_volume"], sc.objs["volume"])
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
			c.Jitter = spreadJitter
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

// gamePicker: who a VM pick is kept for (the player and their browser tab).
func (s *Server) gamePicker(r *http.Request) string {
	return s.gamePlayer(r) + "|" + cleanClientID(r.Header.Get(clientHeader))
}
