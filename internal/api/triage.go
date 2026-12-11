package api

// Findings lifecycle (docs/triage.md): acknowledge, assign, snooze, and
// maintenance windows, for setup-check findings, Home root causes and
// source answer changes. The state is SANset's own and lives in the
// Settings overlay (section triage), the same store as check ignores, so
// every api replica sees it. Snoozed items and items in an active window
// do not count on Home, Health and the brief; acknowledged ones still
// count, with who said they are on it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

// TriageState is what people said about one item, as pages show it.
type TriageState struct {
	Ack         bool                `json:",omitempty"`
	AckBy       string              `json:",omitempty"`
	AckAt       string              `json:",omitempty"`
	Note        string              `json:",omitempty"`
	Assignee    string              `json:",omitempty"`
	SnoozeUntil string              `json:",omitempty"` // set, past or not
	Snoozed     bool                `json:",omitempty"` // SnoozeUntil is still ahead
	Maint       *config.MaintWindow `json:",omitempty"` // the active window it is in
}

// Muted: it does not count now (snoozed, or in maintenance).
func (t *TriageState) Muted() bool { return t != nil && (t.Snoozed || t.Maint != nil) }

// Acked: someone acknowledged it.
func (t *TriageState) Acked() bool { return t != nil && t.Ack }

// triageIdx answers "what is said about this item now", built once per
// triage generation.
type triageIdx struct {
	marks   map[string]config.TriageMark
	windows []config.MaintWindow
}

func newTriageIdx(t config.Triage) *triageIdx {
	x := &triageIdx{marks: make(map[string]config.TriageMark, len(t.Marks))}
	for _, m := range t.Marks {
		x.marks[m.Key] = m
	}
	for _, w := range t.Windows {
		if _, _, err := w.Times(); err == nil {
			x.windows = append(x.windows, w)
		}
	}
	return x
}

// findingKey and causeKey name items in config.TriageMark.Key.
func findingKey(check, object string) string { return "check:" + check + "|" + object }
func causeTriageKey(key string) string       { return "cause:" + key }

// state of the item named key whose objects (names a window may match) are
// objs; nil when nothing is said about it.
func (x *triageIdx) state(key string, objs []string, now time.Time) *TriageState {
	if x == nil {
		return nil
	}
	var st *TriageState
	if m, ok := x.marks[key]; ok && !m.Empty() {
		st = &TriageState{Ack: m.Ack, AckBy: m.AckBy, AckAt: m.AckAt, Note: m.Note, Assignee: m.Assignee, SnoozeUntil: m.SnoozeUntil}
		if until, err := time.Parse(time.RFC3339, m.SnoozeUntil); err == nil && now.Before(until) {
			st.Snoozed = true
		}
	}
	if w := x.window(objs, now); w != nil {
		if st == nil {
			st = &TriageState{}
		}
		st.Maint = w
	}
	return st
}

// window returns the active window that covers any of objs.
func (x *triageIdx) window(objs []string, now time.Time) *config.MaintWindow {
	for i := range x.windows {
		w := &x.windows[i]
		if !w.Active(now) {
			continue
		}
		for _, o := range objs {
			if o != "" && windowMatch(w.Object, o) {
				return w
			}
		}
	}
	return nil
}

// windowMatch: the pattern matches the whole name, case ignored; * is any
// run of characters, / included.
func windowMatch(pat, name string) bool {
	pat, name = strings.ToLower(pat), strings.ToLower(name)
	if pat == name {
		return true
	}
	ok, _ := path.Match(strings.ReplaceAll(pat, "/", "\x00"), strings.ReplaceAll(name, "/", "\x00"))
	return ok
}

// findingObjects are the names a window may match for a finding: its
// object, each part of it, and every ref (lun:, host:, switch: ...).
func findingObjects(f topology.Finding) []string {
	out := []string{f.Object}
	if parts := strings.Split(f.Object, "/"); len(parts) > 1 {
		out = append(out, parts...)
	}
	for _, r := range f.Refs {
		_, v, ok := strings.Cut(r, ":")
		if !ok {
			continue
		}
		out = append(out, v)
		if parts := strings.Split(v, "/"); len(parts) > 1 {
			out = append(out, parts...)
		}
	}
	// "a, b" lists in an object (zones, two owners) count each name
	if strings.Contains(f.Object, ", ") {
		out = append(out, strings.Split(f.Object, ", ")...)
	}
	return out
}

// causeObjects: the array, group, host and members of a Home root cause.
func causeObjects(c *Cause) []string {
	out := []string{c.Array, c.Host, c.Group}
	if c.Array != "" && c.Group != "" {
		out = append(out, c.Array+"/"+c.Group)
	}
	out = append(out, c.Items...)
	out = append(out, c.Members...)
	for _, m := range c.Members { // fabric ports "switch/fc1/2"
		if sw, _, ok := strings.Cut(m, "/"); ok {
			out = append(out, sw)
		}
	}
	return out
}

// SetTriage replaces the triage state (overlay save or config reload).
// Once the team store is in charge (teamstore.go) the overlay's and
// config.yaml's triage are no longer used.
func (s *Server) SetTriage(t config.Triage) {
	if s.Team.Ready() {
		return
	}
	s.setTriage(t)
}

func (s *Server) setTriage(t config.Triage) {
	s.srcMu.Lock()
	s.triage = t
	s.triageX = newTriageIdx(t)
	s.checkGen++
	s.srcMu.Unlock()
	s.healthCache.reset()
	s.briefCache.reset()
	s.reportCache.reset()
}

func (s *Server) triageNow() (*triageIdx, config.Triage) {
	s.srcMu.Lock()
	defer s.srcMu.Unlock()
	if s.triageX == nil {
		s.triageX = newTriageIdx(s.triage)
	}
	return s.triageX, s.triage
}

// triageSig changes when the triage state changes or a window or snooze
// starts or ends, for cache keys.
func (s *Server) triageSig(now time.Time) string {
	x, t := s.triageNow()
	h := fnv.New64a()
	for _, w := range x.windows {
		if w.Active(now) {
			h.Write([]byte(w.ID + "\x00"))
		}
	}
	for _, m := range t.Marks {
		if until, err := time.Parse(time.RFC3339, m.SnoozeUntil); err == nil && now.Before(until) {
			h.Write([]byte(m.Key + "\x00"))
		}
	}
	s.srcMu.Lock()
	gen := s.checkGen
	s.srcMu.Unlock()
	return strconv.FormatUint(gen, 10) + "-" + strconv.FormatUint(h.Sum64(), 36)
}

// findingTriage is a finding's state now.
func (s *Server) findingTriage(f topology.Finding, now time.Time) *TriageState {
	x, _ := s.triageNow()
	return x.state(findingKey(f.Check, f.Object), findingObjects(f), now)
}

// countsFinding: an open finding that counts now (not ignored, snoozed or
// in maintenance), for Health, Home and the brief.
func (s *Server) countsFinding(rules []config.CheckIgnore, x *triageIdx, f topology.Finding, now time.Time) bool {
	if ignoredBy(rules, f) != nil {
		return false
	}
	return !x.state(findingKey(f.Check, f.Object), findingObjects(f), now).Muted()
}

// markCauses returns causes with their triage state (a copy: the estate
// is cached and shared).
func (s *Server) markCauses(cs []Cause, now time.Time) []Cause {
	x, _ := s.triageNow()
	out := slices.Clone(cs)
	for i := range out {
		out[i].Triage = x.state(causeTriageKey(out[i].Key), causeObjects(&out[i]), now)
	}
	return out
}

// ---- writes ----

// triageReq is one change from a page.
type triageReq struct {
	Action   string `json:"action"` // ack | unack | assign | snooze | unsnooze | note | window | unwindow
	Key      string `json:"key"`
	Note     string `json:"note"`
	Assignee string `json:"assignee"`
	Until    string `json:"until"` // snooze: RFC 3339 or YYYY-MM-DD
	// window
	ID     string `json:"id"`
	Object string `json:"object"`
	From   string `json:"from"`
	To     string `json:"to"`
	Reason string `json:"reason"`
}

// canTriage: anyone signed in may acknowledge, assign or snooze (it changes
// no config and is audited); without sign-in the Settings editors rule applies.
func (s *Server) canTriage(r *http.Request) (bool, string, string) {
	if s.Auth != nil {
		if ses, ok := s.Auth.Session(r); ok {
			return true, "", ses.User
		}
	}
	if s.Settings == nil {
		return false, "Saving is off in this build (no Settings store).", ""
	}
	return s.canEditSettings(r)
}

type triageResp struct {
	CanEdit bool                 `json:"can_edit"`
	Why     string               `json:"why,omitempty"`
	Marks   []config.TriageMark  `json:"marks"`
	Windows []triageWindow       `json:"windows"`
	Audit   []config.TriageEvent `json:"audit"` // newest first
	// Store: MCP only, where it is kept and how full (teamstore.go).
	Store *TeamUsage `json:"store,omitempty"`
}

type triageWindow struct {
	config.MaintWindow
	State string `json:"state"` // active | planned | ended
}

func (s *Server) triageView(r *http.Request, t config.Triage, now time.Time) *triageResp {
	out := &triageResp{Marks: slices.Clone(t.Marks), Windows: []triageWindow{}, Audit: []config.TriageEvent{}}
	if out.Marks == nil {
		out.Marks = []config.TriageMark{}
	}
	if r != nil {
		out.CanEdit, out.Why, _ = s.canTriage(r)
	}
	for _, w := range t.Windows {
		st := "planned"
		if from, to, err := w.Times(); err == nil {
			switch {
			case !now.Before(to):
				st = "ended"
			case !now.Before(from):
				st = "active"
			}
		}
		out.Windows = append(out.Windows, triageWindow{w, st})
	}
	slices.SortStableFunc(out.Windows, func(a, b triageWindow) int {
		rank := map[string]int{"active": 0, "planned": 1, "ended": 2}
		return rank[a.State] - rank[b.State]
	})
	for i := len(t.Audit) - 1; i >= 0; i-- {
		out.Audit = append(out.Audit, t.Audit[i])
	}
	return out
}

// getTriage: GET /api/triage, everything said (marks, windows, audit).
func (s *Server) getTriage(w http.ResponseWriter, r *http.Request) {
	_, t := s.triageNow()
	writeJSON(w, s.triageView(r, t, time.Now()))
}

// postTriage: POST /api/triage, one change. It reads the overlay, applies
// the change and writes it back; a save in between is retried.
func (s *Server) postTriage(w http.ResponseWriter, r *http.Request) {
	can, why, user := s.canTriage(r)
	if !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return
	}
	if s.Settings == nil {
		writeErr(w, http.StatusNotFound, errors.New("the Settings store is off in this build"))
		return
	}
	var in triageReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("bad request: %w", err))
		return
	}
	now := time.Now().UTC().Truncate(time.Second)
	if s.Team != nil { // its own store (teamstore.go)
		if !s.Team.Ready() {
			writeErr(w, http.StatusServiceUnavailable, errors.New("team state is moving to its own store; try again in a minute"))
			return
		}
		t, what, err := s.postTeamTriage(r.Context(), in, user, now)
		if err != nil {
			writeErr(w, teamErrStatus(err), err)
			return
		}
		slog.Info("triage", "user", user, "key", in.Key, "what", what)
		writeJSON(w, s.triageView(r, t, now))
		return
	}
	sc := s.Settings
	sc.mu.Lock()
	defer sc.mu.Unlock()
	for try := 0; ; try++ {
		base, ov, ver, err := s.readSettings(r.Context())
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, err)
			return
		}
		t := ov.Apply(base).API.Triage
		what, err := applyTriage(&t, in, user, now)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		pruneTriage(&t, now)
		if err := t.Validate(); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		ov.Triage = &t
		data, err := config.MarshalOverlay(ov)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		if len(data) > config.MaxOverlayBytes {
			writeErr(w, http.StatusRequestEntityTooLarge, config.ErrOverlayTooBig)
			return
		}
		_, err = sc.Store.Write(r.Context(), data, ver)
		if errors.Is(err, ErrSettingsConflict) && try < 3 {
			continue
		}
		if err != nil {
			writeErr(w, http.StatusBadGateway, fmt.Errorf("could not save: %w", err))
			return
		}
		slog.Info("triage", "user", user, "key", in.Key, "what", what)
		// This replica at once (the others read the overlay within a minute).
		s.SetTriage(t)
		writeJSON(w, s.triageView(r, t, now))
		return
	}
}

// applyTriage makes one change and appends it to the audit trail.
func applyTriage(t *config.Triage, in triageReq, user string, now time.Time) (string, error) {
	at := now.Format(time.RFC3339)
	in.Key = strings.TrimSpace(in.Key)
	in.Note = strings.TrimSpace(in.Note)
	var what string
	if in.Action == "window" || in.Action == "unwindow" {
		switch in.Action {
		case "window":
			win := config.MaintWindow{ID: in.ID, Object: strings.TrimSpace(in.Object), From: normTime(in.From, false), To: normTime(in.To, true),
				Reason: strings.TrimSpace(in.Reason), By: user, At: at}
			if win.Object == "" {
				return "", errors.New("window: object is required (an array, switch, host or name with *)")
			}
			if _, _, err := win.Times(); err != nil {
				return "", err
			}
			if win.ID == "" {
				win.ID = strconv.FormatInt(now.UnixNano()%1e12, 36)
				t.Windows = append(t.Windows, win)
			} else if i := slices.IndexFunc(t.Windows, func(x config.MaintWindow) bool { return x.ID == win.ID }); i >= 0 {
				t.Windows[i] = win
			} else {
				t.Windows = append(t.Windows, win)
			}
			what = fmt.Sprintf("maintenance %s %s to %s", win.Object, win.From, win.To)
			if win.Reason != "" {
				what += ": " + win.Reason
			}
			in.Key = "window:" + win.ID
		case "unwindow":
			i := slices.IndexFunc(t.Windows, func(x config.MaintWindow) bool { return x.ID == in.ID })
			if i < 0 {
				return "", fmt.Errorf("no maintenance window %q", in.ID)
			}
			what = "maintenance window removed: " + t.Windows[i].Object
			t.Windows = slices.Delete(t.Windows, i, i+1)
			in.Key = "window:" + in.ID
		}
	} else {
		if in.Key == "" {
			return "", errors.New("key is required")
		}
		i := slices.IndexFunc(t.Marks, func(m config.TriageMark) bool { return m.Key == in.Key })
		var m config.TriageMark
		if i >= 0 {
			m = t.Marks[i]
		} else {
			m.Key = in.Key
		}
		switch in.Action {
		case "ack":
			m.Ack, m.AckBy, m.AckAt = true, user, at
			if in.Note != "" {
				m.Note = in.Note
			}
			what = "acknowledged"
		case "unack":
			m.Ack, m.AckBy, m.AckAt = false, "", ""
			what = "acknowledgement removed"
		case "assign":
			m.Assignee = strings.TrimSpace(in.Assignee)
			what = "assigned to " + m.Assignee
			if m.Assignee == "" {
				what = "unassigned"
			}
		case "snooze":
			until := normTime(in.Until, true)
			ut, err := time.Parse(time.RFC3339, until)
			if err != nil {
				return "", errors.New("snooze: until must be a date like 2027-01-15")
			}
			if !ut.After(now) {
				return "", errors.New("snooze: until must be in the future")
			}
			m.SnoozeUntil = until
			what = "snoozed until " + until
		case "unsnooze":
			m.SnoozeUntil = ""
			what = "snooze removed"
		case "note":
			m.Note = in.Note
			what = "note"
		default:
			return "", fmt.Errorf("unknown action %q", in.Action)
		}
		if in.Note != "" && in.Action != "note" {
			m.Note = in.Note
		}
		if in.Note != "" {
			what += ": " + in.Note
		}
		m.By, m.At = user, at
		switch {
		case i >= 0 && m.Empty():
			t.Marks = slices.Delete(t.Marks, i, i+1)
		case i >= 0:
			t.Marks[i] = m
		case !m.Empty():
			t.Marks = append(t.Marks, m)
		}
	}
	t.Audit = append(t.Audit, config.TriageEvent{At: at, User: user, Key: in.Key, What: what})
	return what, nil
}

// pruneTriage drops windows ended over 30 days ago, snoozes long past and
// marks left empty, and keeps the newest audit lines.
func pruneTriage(t *config.Triage, now time.Time) {
	t.Windows = slices.DeleteFunc(t.Windows, func(w config.MaintWindow) bool {
		_, to, err := w.Times()
		return err == nil && now.Sub(to) > 30*24*time.Hour
	})
	for i := range t.Marks {
		if u, err := time.Parse(time.RFC3339, t.Marks[i].SnoozeUntil); err == nil && now.Sub(u) > 7*24*time.Hour {
			t.Marks[i].SnoozeUntil = ""
		}
	}
	t.Marks = slices.DeleteFunc(t.Marks, func(m config.TriageMark) bool { return m.Empty() })
	if n := len(t.Audit); n > config.MaxTriageAudit {
		t.Audit = t.Audit[n-config.MaxTriageAudit:]
	}
}

// normTime takes RFC 3339, "YYYY-MM-DDTHH:MM" (site time) or a date (the
// start, or with end the end, of that day in site time: TZ, Helm
// global.timeZone). A date read as UTC made "snooze until Dec 20" last
// until 02:00 on Dec 21 in Israel.
func normTime(v string, end bool) string { return normTimeIn(v, end, time.Local) }

func normTimeIn(v string, end bool, loc *time.Location) string {
	v = strings.TrimSpace(v)
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t.UTC().Format(time.RFC3339)
	}
	if t, err := time.ParseInLocation("2006-01-02T15:04", v, loc); err == nil {
		return t.UTC().Format(time.RFC3339)
	}
	if t, err := time.ParseInLocation("2006-01-02", v, loc); err == nil {
		if end {
			// The next midnight (23 or 25 hours on a DST change day), less a second.
			t = t.AddDate(0, 0, 1).Add(-time.Second)
		}
		return t.UTC().Format(time.RFC3339)
	}
	return v
}

// ---- MCP ----

// triageTool: read-only view of the triage state for AI clients.
func (s *Server) triageTool(ctx context.Context, key string) any {
	_, t := s.triageNow()
	v := s.triageView(nil, t, time.Now())
	if key != "" {
		q := strings.ToLower(key)
		v.Marks = slices.DeleteFunc(v.Marks, func(m config.TriageMark) bool { return !strings.Contains(strings.ToLower(m.Key), q) })
		v.Audit = slices.DeleteFunc(v.Audit, func(e config.TriageEvent) bool { return !strings.Contains(strings.ToLower(e.Key), q) })
	}
	if s.Team != nil {
		v.Store = s.Team.Usage()
		v.Store.Shards = nil
	}
	if len(v.Audit) > 50 {
		v.Audit = v.Audit[:50]
	}
	if len(v.Marks) > 200 {
		v.Marks = v.Marks[:200]
	}
	return v
}
