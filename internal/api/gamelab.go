package api

// Game days lab mode (docs/gamedays.md, "Lab mode"): the ONE place the api
// changes a system. Gilad approved it on 2026-12-11 under these rules, all
// checked here (the allow-list and the exact undo live in internal/gamelab):
//   - off by default (game_lab.enabled), lab systems only (game_lab.systems),
//     each with its own lab-only account, never a source's;
//   - only a lab game's own steps that carry an Act (allow-listed kinds);
//   - a person confirms each change by typing the system's name, after the
//     page showed the exact calls and the undo;
//   - the state before is read and kept; undo is one click, runs by itself
//     at the game's undo time and when the game ends, and a read afterwards
//     checks the system is back as it was.
// The api package itself holds no executor: cmd/sanset sets NewLabExecutor
// to gamelab.New, so the collectors (which import this package) never link
// the code that changes systems (TestGamelabImportGuard).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/gameday"
	gamelab "github.com/peleg2312/sanset/internal/gamelab/spec"
)

// NewLabExecutor makes the executor for a lab system; nil: lab mode cannot
// change anything (set by cmd/sanset to gamelab.New).
var NewLabExecutor func(gamelab.System) (gamelab.Executor, error)

func newLabExec(sys gamelab.System) (gamelab.Executor, error) {
	if NewLabExecutor == nil {
		return nil, errors.New("this build has no lab executors")
	}
	return NewLabExecutor(sys)
}

// GameLabRun is what lab mode changed in one game.
type GameLabRun struct {
	Changes []LabChange `json:"changes"`
	// UndoAt: when every change is undone by itself (set by the first change).
	UndoAt *time.Time `json:"undo_at,omitempty"`
	// Claim: the api replica undoing now (so three replicas do not undo at once).
	Claim   string    `json:"claim,omitempty"`
	ClaimAt time.Time `json:"claim_at,omitempty"`
}

// LabChange is one applied lab action, with the state before it.
type LabChange struct {
	Step   int            `json:"step"` // index in the scenario's Lab.Do
	Action gamelab.Action `json:"action"`
	Before gamelab.State  `json:"before"`
	At     time.Time      `json:"at"`
	By     string         `json:"by"`
	Err    string         `json:"err,omitempty"` // the change failed (and was undone)
	// Undone: when the undo ran and the read after it found the system back
	// (Back), or what still differs (Diff) or failed (UndoErr).
	Undone  *time.Time `json:"undone,omitempty"`
	UndoBy  string     `json:"undo_by,omitempty"`
	Back    *bool      `json:"back,omitempty"`
	Diff    string     `json:"diff,omitempty"`
	UndoErr string     `json:"undo_err,omitempty"`
}

// open: applied and not yet back.
func (c LabChange) open() bool {
	return c.Err == "" && (c.Undone == nil || c.Back == nil || !*c.Back)
}

// Open is the number of changes still to undo.
func (l *GameLabRun) Open() int {
	n := 0
	if l != nil {
		for _, c := range l.Changes {
			if c.open() {
				n++
			}
		}
	}
	return n
}

// labState is the game_lab config in effect (set by ApplyConfig).
type labState struct {
	mu  sync.Mutex // one lab change or undo at a time per replica
	cfg config.GameLab
	cmu sync.RWMutex
}

func (s *Server) labCfg() config.GameLab {
	s.lab.cmu.RLock()
	defer s.lab.cmu.RUnlock()
	return s.lab.cfg
}

// SetGameLab takes game_lab from a (re)loaded config.
func (s *Server) SetGameLab(g config.GameLab) {
	s.lab.cmu.Lock()
	s.lab.cfg = g
	s.lab.cmu.Unlock()
}

// labStep is one step of a lab game that lab mode can apply.
type labStep struct {
	Step    int              `json:"step"`
	Say     string           `json:"say"`
	Kind    string           `json:"kind"`
	Title   string           `json:"title"`
	System  string           `json:"system"`
	Type    string           `json:"type"`
	Listed  bool             `json:"listed"` // the system is a lab system
	Preview *gamelab.Preview `json:"preview,omitempty"`
	Err     string           `json:"err,omitempty"` // why it cannot run
	Applied bool             `json:"applied"`
}

type labView struct {
	Enabled  bool        `json:"enabled"`
	AutoUndo int         `json:"auto_undo_minutes"`
	Why      string      `json:"why,omitempty"` // why nothing can be applied
	Steps    []labStep   `json:"steps"`
	Run      *GameLabRun `json:"run,omitempty"`
	Open     int         `json:"open"`
}

// labSystem turns a lab system from the config into an executor's, with its password.
func labSystem(l config.LabSystem, withPassword bool) (gamelab.System, error) {
	sys := gamelab.System{Name: l.Name, Type: l.Type, URL: l.URL, Username: l.Username, CAFile: l.CAFile, TLSServerName: l.TLSServerName, Insecure: l.Insecure}
	if withPassword {
		p, err := l.Password()
		if err != nil {
			return sys, err
		}
		sys.Password = p
	}
	return sys, nil
}

// labActs: the game's Do steps that carry an Act, filled with its values.
func labActs(g GameRun) ([]gameday.Step, []int) {
	sc, ok := gameday.Get(g.Scenario)
	if !ok || sc.Lab == nil {
		return nil, nil
	}
	steps, _ := gameday.FillSteps(sc.Lab.Do, g.Vars)
	var idx []int
	for i, st := range steps {
		if st.Act != nil {
			idx = append(idx, i)
		}
	}
	return steps, idx
}

// labMayAct: who may apply and undo: the game master, or the player of a
// game with no master (a player set up by a master must not see the steps).
func labMayAct(g GameRun, user string) bool {
	return (g.Master != "" && g.Master == user) || (g.Master == "" && g.Player == user)
}

func (s *Server) labViewOf(g GameRun, user string) labView {
	cfg := s.labCfg()
	v := labView{Enabled: cfg.Enabled, AutoUndo: cfg.AutoUndo(), Run: g.Lab, Open: g.Lab.Open(), Steps: []labStep{}}
	switch {
	case g.Mode != "lab":
		v.Why = "Only a lab game changes systems."
	case !cfg.Enabled:
		v.Why = "Lab mode is off (Settings > Game lab)."
	case g.End != nil:
		v.Why = "The game is over."
	case !labMayAct(g, user):
		v.Why = "The game master applies the changes."
		return v
	}
	steps, idx := labActs(g)
	for _, i := range idx {
		a := steps[i].Act
		spec := gamelab.Kinds[a.Kind]
		ls := labStep{Step: i, Say: steps[i].Say, Kind: a.Kind, Title: spec.Title, System: a.System, Type: spec.Type}
		act := gamelab.Action{Kind: a.Kind, System: a.System, Params: a.Params}
		sys := gamelab.System{Name: a.System, Type: spec.Type, URL: "https://lab.invalid"}
		if l, ok := cfg.System(a.System, spec.Type); ok {
			ls.Listed = true
			sys, _ = labSystem(l, false)
		} else {
			ls.Err = fmt.Sprintf("%s is not a lab system (Settings > Game lab lists them).", a.System)
		}
		if ex, err := newLabExec(sys); err != nil {
			ls.Err = err.Error()
		} else if p, err := ex.Preview(act); err != nil {
			ls.Err = err.Error()
		} else {
			ls.Preview = &p
		}
		if g.Lab != nil {
			for _, c := range g.Lab.Changes {
				ls.Applied = ls.Applied || (c.Step == i && c.Err == "" && c.Undone == nil)
			}
		}
		v.Steps = append(v.Steps, ls)
	}
	return v
}

func (s *Server) gamedayLab(w http.ResponseWriter, r *http.Request) {
	g, user, err := s.gameFor(r)
	if err != nil {
		writeAnyErr(w, err)
		return
	}
	writeJSON(w, s.labViewOf(g, user))
}

// saveLab stores the game's lab record (read again under the book's lock).
func (s *Server) saveLab(ctx context.Context, id string, fn func(g *GameRun) error) (GameRun, error) {
	var out GameRun
	err := s.games().update(ctx, func(runs []GameRun) ([]GameRun, error) {
		for i := range runs {
			if runs[i].ID == id {
				if runs[i].Lab == nil {
					runs[i].Lab = &GameLabRun{}
				}
				if err := fn(&runs[i]); err != nil {
					return nil, err
				}
				out = runs[i]
				return runs, nil
			}
		}
		return nil, errors.New("the game is gone")
	})
	return out, err
}

// gamedayLabApply applies one step: lab mode on, a lab game running, the
// caller may act, the step has an Act on a listed lab system, and confirm is
// the system's name typed by the person.
func (s *Server) gamedayLabApply(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Step    int    `json:"step"`
		Confirm string `json:"confirm"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	g, user, err := s.gameFor(r)
	if err != nil {
		writeAnyErr(w, err)
		return
	}
	cfg := s.labCfg()
	switch {
	case !cfg.Enabled:
		writeErr(w, http.StatusForbidden, errors.New("lab mode is off (Settings > Game lab)"))
		return
	case g.Mode != "lab":
		writeErr(w, http.StatusBadRequest, errors.New("only a lab game changes systems"))
		return
	case g.End != nil:
		writeErr(w, http.StatusConflict, errors.New("the game is over"))
		return
	case !labMayAct(g, user):
		writeErr(w, http.StatusForbidden, errors.New("only the game master (or the player of a game with no master) applies changes"))
		return
	}
	steps, idx := labActs(g)
	ok := false
	for _, i := range idx {
		ok = ok || i == body.Step
	}
	if !ok {
		writeErr(w, http.StatusBadRequest, errors.New("that step is not one lab mode can apply"))
		return
	}
	a := steps[body.Step].Act
	spec := gamelab.Kinds[a.Kind]
	l, listed := cfg.System(a.System, spec.Type)
	if !listed {
		writeErr(w, http.StatusForbidden, fmt.Errorf("%s is not a lab system", a.System))
		return
	}
	if body.Confirm != l.Name {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("type the system's name (%s) to confirm", l.Name))
		return
	}
	if g.Lab != nil {
		for _, c := range g.Lab.Changes {
			if c.Step == body.Step && c.Err == "" && c.Undone == nil {
				writeErr(w, http.StatusConflict, errors.New("that step is applied already"))
				return
			}
		}
	}
	sys, err := labSystem(l, true)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	ex, err := newLabExec(sys)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	act := gamelab.Action{Kind: a.Kind, System: a.System, Params: a.Params}
	if _, err := ex.Preview(act); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s.lab.mu.Lock()
	defer s.lab.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Minute)
	defer cancel()
	before, err := ex.Read(ctx, act)
	if err != nil {
		writeErr(w, http.StatusBadGateway, fmt.Errorf("read %s before the change: %w", l.Name, err))
		return
	}
	// The state before is stored first: if the api stops mid-change, the
	// undo (any replica's) still knows what to put back.
	now := time.Now().Truncate(time.Second)
	ch := LabChange{Step: body.Step, Action: act, Before: before, At: now, By: user}
	if _, err := s.saveLab(ctx, g.ID, func(x *GameRun) error {
		if x.End != nil {
			return errors.New("the game is over")
		}
		x.Lab.Changes = append(x.Lab.Changes, ch)
		if x.Lab.UndoAt == nil {
			t := now.Add(time.Duration(cfg.AutoUndo()) * time.Minute)
			x.Lab.UndoAt = &t
		}
		return nil
	}); err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	slog.Warn("game lab: change", "user", user, "game", g.ID, "system", l.Name, "kind", act.Kind, "params", act.Params, "before", before)
	aerr := ex.Apply(ctx, act, before)
	if aerr != nil {
		slog.Error("game lab: change failed, undoing", "game", g.ID, "system", l.Name, "kind", act.Kind, "err", aerr)
		uerr := ex.Undo(ctx, act, before)
		back, diff, serr := ex.Same(ctx, act, before)
		_, _ = s.saveLab(ctx, g.ID, func(x *GameRun) error {
			c := lastChange(x.Lab, body.Step, now)
			if c == nil {
				return nil
			}
			c.Err = aerr.Error()
			t := time.Now().Truncate(time.Second)
			c.Undone, c.UndoBy = &t, "lab mode (the change failed)"
			c.Back, c.Diff = &back, diff
			if e := errors.Join(uerr, serr); e != nil {
				c.UndoErr = e.Error()
				c.Err = "" // still open: the undo loop tries again
			}
			return nil
		})
		writeErr(w, http.StatusBadGateway, fmt.Errorf("the change failed on %s: %w", l.Name, aerr))
		return
	}
	g, _ = s.saveLab(ctx, g.ID, func(*GameRun) error { return nil })
	writeJSON(w, s.labViewOf(g, user))
}

func lastChange(l *GameLabRun, step int, at time.Time) *LabChange {
	if l == nil {
		return nil
	}
	for i := len(l.Changes) - 1; i >= 0; i-- {
		if l.Changes[i].Step == step && l.Changes[i].At.Equal(at) {
			return &l.Changes[i]
		}
	}
	return nil
}

// gamedayLabRollback undoes every open change of the game, newest first.
func (s *Server) gamedayLabRollback(w http.ResponseWriter, r *http.Request) {
	g, user, err := s.gameFor(r)
	if err != nil {
		writeAnyErr(w, err)
		return
	}
	if !labMayAct(g, user) && g.Player != user {
		writeErr(w, http.StatusForbidden, errors.New("not your game"))
		return
	}
	if err := s.labUndo(context.WithoutCancel(r.Context()), g.ID, user); err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	g, user, _ = s.gameFor(r)
	writeJSON(w, s.labViewOf(g, user))
}

// labUndo undoes a game's open changes, newest first, and reads each system
// afterwards to check it is back. Undo runs even with lab mode switched off
// (putting things back is always allowed); it needs the lab system's account.
func (s *Server) labUndo(ctx context.Context, id, by string) error {
	s.lab.mu.Lock()
	defer s.lab.mu.Unlock()
	s.games().cacheMu.Lock()
	s.games().cached = nil // read fresh: another replica may have undone
	s.games().cacheMu.Unlock()
	runs, err := s.games().runs(ctx)
	if err != nil {
		return err
	}
	var g *GameRun
	for i := range runs {
		if runs[i].ID == id {
			g = &runs[i]
		}
	}
	if g == nil || g.Lab.Open() == 0 {
		return nil
	}
	cfg := s.labCfg()
	var errs []error
	for i := len(g.Lab.Changes) - 1; i >= 0; i-- {
		c := g.Lab.Changes[i]
		if !c.open() {
			continue
		}
		res := c
		t := time.Now().Truncate(time.Second)
		res.Undone, res.UndoBy, res.UndoErr, res.Diff = &t, by, "", ""
		func() {
			spec := gamelab.Kinds[c.Action.Kind]
			l, ok := cfg.System(c.Action.System, spec.Type)
			if !ok {
				res.UndoErr = fmt.Sprintf("%s is no longer a lab system: undo it by hand (the game's Undo steps)", c.Action.System)
				return
			}
			sys, err := labSystem(l, true)
			if err != nil {
				res.UndoErr = err.Error()
				return
			}
			ex, err := newLabExec(sys)
			if err != nil {
				res.UndoErr = err.Error()
				return
			}
			cctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
			defer cancel()
			uerr := ex.Undo(cctx, c.Action, c.Before)
			back, diff, serr := ex.Same(cctx, c.Action, c.Before)
			res.Back, res.Diff = &back, diff
			if e := errors.Join(uerr, serr); e != nil {
				res.UndoErr = e.Error()
			}
			slog.Warn("game lab: undo", "by", by, "game", id, "system", l.Name, "kind", c.Action.Kind, "back", back, "diff", diff, "err", res.UndoErr)
		}()
		if res.UndoErr != "" {
			errs = append(errs, fmt.Errorf("%s on %s: %s", c.Action.Kind, c.Action.System, res.UndoErr))
		} else if res.Back != nil && !*res.Back {
			errs = append(errs, fmt.Errorf("%s on %s: not back as it was: %s", c.Action.Kind, c.Action.System, res.Diff))
		}
		at := c.At
		step := c.Step
		if _, err := s.saveLab(ctx, id, func(x *GameRun) error {
			if p := lastChange(x.Lab, step, at); p != nil {
				*p = res
			}
			return nil
		}); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// labUndoBeforeEnd undoes a lab game's changes before it ends (answer, give
// up, stop). A failed undo does not keep the game open: the undo loop tries
// again, and the page shows what is still changed.
func (s *Server) labUndoBeforeEnd(r *http.Request) {
	g, user, err := s.gameFor(r)
	if err != nil || g.Lab.Open() == 0 {
		return
	}
	if err := s.labUndo(context.WithoutCancel(r.Context()), g.ID, user); err != nil {
		slog.Error("game lab: undo at the game's end", "game", g.ID, "err", err)
	}
}

// RunGameLabUndo undoes, once a minute, the changes of lab games whose undo
// time passed or that ended. One replica claims a game at a time.
func (s *Server) RunGameLabUndo(ctx context.Context) {
	self, _ := os.Hostname()
	self += "/" + strconv.Itoa(os.Getpid())
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s.labUndoDue(ctx, self, time.Now())
	}
}

func (s *Server) labUndoDue(ctx context.Context, self string, now time.Time) {
	runs, err := s.games().runs(ctx)
	if err != nil {
		return
	}
	for _, g := range runs {
		if g.Lab.Open() == 0 || (g.End == nil && (g.Lab.UndoAt == nil || now.Before(*g.Lab.UndoAt))) {
			continue
		}
		recent := true // every open change was tried in the last 5 minutes: wait
		for _, c := range g.Lab.Changes {
			if c.open() && (c.Undone == nil || now.Sub(*c.Undone) >= 5*time.Minute) {
				recent = false
			}
		}
		if recent {
			continue
		}
		claimed := false
		_, err := s.saveLab(ctx, g.ID, func(x *GameRun) error {
			if x.Lab.Claim != "" && x.Lab.Claim != self && now.Sub(x.Lab.ClaimAt) < 5*time.Minute {
				return errors.New("claimed")
			}
			x.Lab.Claim, x.Lab.ClaimAt, claimed = self, now, true
			return nil
		})
		if err != nil || !claimed {
			continue
		}
		who := "auto-undo (the game's timer)"
		if g.End != nil {
			who = "auto-undo (the game ended)"
		}
		if err := s.labUndo(ctx, g.ID, who); err != nil {
			slog.Error("game lab: auto-undo", "game", g.ID, "err", err)
		}
	}
}

func gameLabKinds() []gameLabKind {
	out := []gameLabKind{}
	for _, k := range gamelab.KindNames() {
		out = append(out, gameLabKind{Kind: k, Type: gamelab.Kinds[k].Type, Title: gamelab.Kinds[k].Title})
	}
	return out
}
