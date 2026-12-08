package api

// "Did the change do what the ticket said": a checked plan is saved with its
// ticket and window; after the window (or on demand) SANset compares every
// step with the What-changed history of the window and the topology now:
// done, partly (11 of 12 LUNs moved; 00A3F still in SG_FIN_01), not done or
// no trace; changes in the window on the same objects or fabric that no step
// names; and regressions (problems that appeared, hosts that lost a path,
// storage group latency after vs before). The model only ever helped split
// the plan into steps when it was saved; every verdict here is SANset code.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// SavedPlan is a checked change plan kept for the follow-up.
type SavedPlan struct {
	ID       string
	Ticket   string
	Text     string
	From, To time.Time // the change window
	By       string
	Saved    time.Time
	Steps    []PlanStep // as parsed when saved (by the model when one is set up)
	ParsedBy string
}

// PlanBook keeps saved plans in one small JSON document shared by every api
// replica: a ConfigMap (<release>-plans) in Kubernetes, a file next to the
// Settings overlay otherwise, memory in the browser demo.
type PlanBook struct {
	Store SettingsStore
	// Seed fills an empty book once (the browser demo's sample plans).
	Seed func() []SavedPlan
	mu   sync.Mutex
	seed sync.Once
}

const (
	maxSavedPlans   = 300
	maxPlanDocBytes = 900 << 10
	maxSavedText    = 16 << 10
	planKeepDays    = 120
	planBuildSlack  = 90 * time.Minute // a change shows at the next topology build
	maxFollowRows   = 50
	maxFollowSGs    = 20
	maxFollowDevIDs = 500
)

type planDoc struct {
	Plans []SavedPlan `json:"plans"`
}

func (b *PlanBook) load(ctx context.Context) ([]SavedPlan, string, error) {
	b.seed.Do(func() {
		if b.Seed == nil {
			return
		}
		if data, ver, err := b.Store.Read(ctx); err == nil && len(strings.TrimSpace(string(data))) == 0 {
			doc, _ := json.Marshal(planDoc{Plans: b.Seed()})
			_, _ = b.Store.Write(ctx, doc, ver)
		}
	})
	data, ver, err := b.Store.Read(ctx)
	if err != nil {
		return nil, "", err
	}
	var doc planDoc
	if len(strings.TrimSpace(string(data))) > 0 {
		if err := json.Unmarshal(data, &doc); err != nil {
			return nil, "", fmt.Errorf("saved plans (%s): %w", b.Store.Where(), err)
		}
	}
	return doc.Plans, ver, nil
}

// update changes the saved plans, retrying when another replica saved in between.
func (b *PlanBook) update(ctx context.Context, fn func([]SavedPlan) ([]SavedPlan, error)) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for try := 0; ; try++ {
		plans, ver, err := b.load(ctx)
		if err != nil {
			return err
		}
		plans, err = fn(plans)
		if err != nil {
			return err
		}
		cut := time.Now().Add(-planKeepDays * 24 * time.Hour)
		plans = slices.DeleteFunc(plans, func(p SavedPlan) bool { return p.To.Before(cut) })
		sort.SliceStable(plans, func(i, j int) bool { return plans[i].From.After(plans[j].From) })
		if len(plans) > maxSavedPlans {
			plans = plans[:maxSavedPlans]
		}
		doc, _ := json.Marshal(planDoc{Plans: plans})
		// A ConfigMap holds 1 MB: drop the oldest plans until it fits.
		for len(doc) > maxPlanDocBytes && len(plans) > 1 {
			plans = plans[:len(plans)-1]
			doc, _ = json.Marshal(planDoc{Plans: plans})
		}
		if _, err = b.Store.Write(ctx, doc, ver); err == nil || !errors.Is(err, ErrSettingsConflict) || try == 3 {
			return err
		}
	}
}

func newPlanID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// planUser is who saves a plan.
func (s *Server) planUser(r *http.Request) string {
	if s.Auth != nil {
		if ses, ok := s.Auth.Session(r); ok {
			return ses.User
		}
	}
	return "anonymous"
}

// PlanRow is one saved plan in the list.
type PlanRow struct {
	ID, Ticket string
	From, To   time.Time
	By         string
	Saved      time.Time
	Steps      int
	Status     string // scheduled | in window | ended
	Result     string `json:",omitempty"` // the follow-up in one line, once the window ended
	Worst      string `json:",omitempty"` // ok | partly | not done | regression
}

func windowStatus(p SavedPlan, now time.Time) string {
	switch {
	case now.Before(p.From):
		return "scheduled"
	case now.Before(p.To):
		return "in window"
	}
	return "ended"
}

func (s *Server) followRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/plans", func(w http.ResponseWriter, r *http.Request) {
		if s.Plans == nil {
			writeJSON(w, map[string]any{"Plans": []PlanRow{}, "Off": "Saving plans is off here (no Settings store)."})
			return
		}
		plans, _, err := s.Plans.load(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		ref, err := s.Snaps.Acquire()
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, err)
			return
		}
		defer ref.Release()
		now := time.Now()
		rows := make([]PlanRow, 0, len(plans))
		for i, p := range plans {
			row := PlanRow{ID: p.ID, Ticket: p.Ticket, From: p.From, To: p.To, By: p.By, Saved: p.Saved, Steps: len(p.Steps), Status: windowStatus(p, now)}
			if row.Status == "ended" && i < 40 {
				if rep, err := s.followUp(r.Context(), ref.Snap, p, plans, false); err == nil {
					row.Result, row.Worst = rep.Summary, rep.Worst
				}
			}
			rows = append(rows, row)
		}
		writeJSON(w, map[string]any{"Plans": rows, "Where": s.Plans.Store.Where()})
	})
	mux.HandleFunc("POST /api/plans", func(w http.ResponseWriter, r *http.Request) {
		if s.Plans == nil {
			writeErr(w, http.StatusNotFound, errors.New("saving plans is off here"))
			return
		}
		var in struct {
			Text, Ticket string
			From, To     time.Time
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSavedText+4096)).Decode(&in); err != nil {
			writeErr(w, http.StatusBadRequest, errors.New("send {Text, Ticket, From, To}"))
			return
		}
		in.Ticket = strings.TrimSpace(in.Ticket)
		switch {
		case strings.TrimSpace(in.Text) == "":
			writeErr(w, http.StatusBadRequest, errors.New("the plan is empty"))
			return
		case len(in.Text) > maxSavedText:
			writeErr(w, http.StatusBadRequest, fmt.Errorf("a saved plan is at most %d KB", maxSavedText>>10))
			return
		case in.Ticket == "" || len(in.Ticket) > 64:
			writeErr(w, http.StatusBadRequest, errors.New("give the ticket ID (up to 64 characters)"))
			return
		case in.From.IsZero() || !in.To.After(in.From) || in.To.Sub(in.From) > 7*24*time.Hour:
			writeErr(w, http.StatusBadRequest, errors.New("give the window: From before To, at most 7 days"))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		chk, err := s.CheckPlanWindow(ctx, in.Text, in.From, in.To)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		p := SavedPlan{ID: newPlanID(), Ticket: in.Ticket, Text: in.Text, From: in.From.UTC(), To: in.To.UTC(), By: s.planUser(r),
			Saved: time.Now().UTC(), ParsedBy: chk.ParsedBy}
		for _, c := range chk.Steps {
			p.Steps = append(p.Steps, c.PlanStep)
		}
		if err := s.Plans.update(ctx, func(ps []SavedPlan) ([]SavedPlan, error) { return append(ps, p), nil }); err != nil {
			slog.Error("save plan", "err", err)
			writeErr(w, http.StatusInternalServerError, fmt.Errorf("could not save: %v", err))
			return
		}
		slog.Info("change plan saved", "ticket", p.Ticket, "user", p.By, "where", s.Plans.Store.Where())
		writeJSON(w, map[string]any{"Plan": p, "Check": chk})
	})
	mux.HandleFunc("GET /api/plans/{id}", func(w http.ResponseWriter, r *http.Request) {
		rep, err := s.VerifyChange(r.Context(), r.PathValue("id"))
		if err != nil {
			var te toolErr
			if errors.As(err, &te) {
				writeErr(w, http.StatusNotFound, err)
				return
			}
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, rep)
	})
	mux.HandleFunc("DELETE /api/plans/{id}", func(w http.ResponseWriter, r *http.Request) {
		if s.Plans == nil {
			writeErr(w, http.StatusNotFound, errors.New("saving plans is off here"))
			return
		}
		id := r.PathValue("id")
		found := false
		err := s.Plans.update(r.Context(), func(ps []SavedPlan) ([]SavedPlan, error) {
			return slices.DeleteFunc(ps, func(p SavedPlan) bool {
				if p.ID == id {
					found = true
				}
				return p.ID == id
			}), nil
		})
		if err == nil && !found {
			writeErr(w, http.StatusNotFound, errors.New("no such plan"))
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		slog.Info("change plan deleted", "id", id, "user", s.planUser(r))
		writeJSON(w, map[string]bool{"OK": true})
	})
}

// FollowStep is one step with what happened to it.
type FollowStep struct {
	N       int
	Text    string
	Verdict string // done | partly | not done | no trace | not checked
	Detail  string
	Changes []topology.Change `json:",omitempty"` // history rows that match the step
}

// Regression is something worse after the window than before.
type Regression struct {
	What, Detail string
}

// LatencyDelta is a storage group's write latency before vs after the window.
type LatencyDelta struct {
	Object        string
	Before, After float64 // ms
	Off           bool
}

// FollowReport is the follow-up of one saved plan.
type FollowReport struct {
	Plan           SavedPlan
	Status         string // scheduled | in window | ended
	Steps          []FollowStep
	Unplanned      []topology.Change
	UnplannedTotal int
	Regressions    []Regression
	Latency        []LatencyDelta `json:",omitempty"`
	Gaps           []PlanGap      `json:",omitempty"`
	Quiet          *QuietResp     `json:",omitempty"` // before the window: the quietest windows
	Summary        string
	Worst          string // ok | partly | not done | regression
	Note           string `json:",omitempty"`
	Ms             int64
}

// VerifyChange follows a saved plan up, by ID or ticket.
func (s *Server) VerifyChange(ctx context.Context, idOrTicket string) (*FollowReport, error) {
	if s.Plans == nil {
		return nil, toolErr{"saving plans is off here"}
	}
	t0 := time.Now()
	plans, _, err := s.Plans.load(ctx)
	if err != nil {
		return nil, err
	}
	var p *SavedPlan
	for i := range plans {
		if plans[i].ID == idOrTicket || strings.EqualFold(plans[i].Ticket, strings.TrimSpace(idOrTicket)) {
			p = &plans[i]
			break
		}
	}
	if p == nil {
		return nil, toolErr{"no saved plan " + idOrTicket}
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return nil, err
	}
	defer ref.Release()
	rep, err := s.followUp(ctx, ref.Snap, *p, plans, true)
	if err != nil {
		return nil, err
	}
	out := *rep
	out.Ms = time.Since(t0).Milliseconds()
	return &out, nil
}

var (
	devIDRe        = regexp.MustCompile(`(?i)\b([0-9a-f]{5})\b(?:\s*(?:-|–|\.\.|to)\s*\b([0-9a-f]{5})\b)?`)
	countRe        = regexp.MustCompile(`(?i)\b(\d{1,5})\s+(?:luns?|devices?|devs?|volumes?|tdevs?)\b`)
	zoneWordRe     = regexp.MustCompile(`(?i)\bzon(e|es|ing)\b`)
	addWordRe      = regexp.MustCompile(`(?i)\b(add|present|map|mask|attach|expand|extend|create)\b`)
	rollbackLineRe = regexp.MustCompile(`(?i)^\W*(roll ?back|back ?out|fall ?back|revert)\b`)
	moveWordRe     = regexp.MustCompile(`(?i)\b(move|migrate|relocate|transfer)\b`)
)

// sgMention is a storage group a step names, with its role.
type sgMention struct {
	Ref  string // array/sg
	Role string // from | to | ""
}

// stepSGs finds storage group names in a step and whether each is a source
// ("from SG_A") or a destination ("to SG_B", "into SG_B").
func stepSGs(text string, sgs map[string][]string) []sgMention {
	var out []sgMention
	toks := tokenRe.FindAllString(text, -1)
	for i, tok := range toks {
		refs := sgs[strings.ToLower(strings.Trim(tok, ".,;:()"))]
		if len(refs) == 0 {
			continue
		}
		role := ""
		for k := i - 1; k >= 0 && k >= i-3; k-- {
			switch strings.ToLower(toks[k]) {
			case "from", "out":
				role = "from"
			case "to", "into", "in", "onto":
				role = "to"
			default:
				continue
			}
			break
		}
		for _, r := range refs {
			out = append(out, sgMention{r, role})
		}
	}
	return out
}

// stepDevIDs finds PowerMax device IDs ("00A3F", "00A30-00A3B") in a step.
// A 5-character word counts only with a digit in it, so words are not read as IDs.
func stepDevIDs(text string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(id string) {
		id = strings.ToUpper(id)
		if !seen[id] && len(out) < maxFollowDevIDs {
			seen[id] = true
			out = append(out, id)
		}
	}
	text = naaRe.ReplaceAllString(text, " ")
	text = wwpnRe.ReplaceAllString(text, " ")
	for _, m := range devIDRe.FindAllStringSubmatch(text, -1) {
		if !strings.ContainsAny(m[1], "0123456789") {
			continue
		}
		if m[2] == "" {
			add(m[1])
			continue
		}
		a, err1 := strconv.ParseUint(m[1], 16, 32)
		b, err2 := strconv.ParseUint(m[2], 16, 32)
		if err1 != nil || err2 != nil || b < a || b-a > maxFollowDevIDs {
			add(m[1])
			add(m[2])
			continue
		}
		for v := a; v <= b; v++ {
			add(fmt.Sprintf("%05X", v))
		}
	}
	return out
}

// stepRefs are the change-history refs a step touches, and the wider scope
// (fabrics, arrays) for finding unplanned changes.
func stepRefs(ctx context.Context, t *topology.Snapshot, n *topology.PlanNames, st PlanStep, sgs []sgMention, devs []topology.DevSG) (refs, scope []string, err error) {
	set, sc := map[string]bool{}, map[string]bool{}
	var hosts []string
	for _, tg := range st.Targets {
		switch tg.Kind {
		case "host":
			hosts = append(hosts, tg.Value)
		case "cluster":
			hosts = append(hosts, n.Clusters[tg.Value]...)
		case "switch":
			set["switch:"+tg.Value] = true
			if f := n.Fabric[tg.Value]; f != "" {
				sc["fabric:"+f] = true
			}
		case "port":
			sw, _, _ := strings.Cut(tg.Value, "/")
			set["port:"+tg.Value] = true
			if f := n.Fabric[sw]; f != "" {
				sc["fabric:"+f] = true
			}
		case "fabric":
			set["fabric:"+tg.Value] = true
		case "arrayport", "director":
			if a, _, ok := strings.Cut(tg.Value, "/"); ok {
				sc["array:"+a] = true
			}
		case "lun":
			set["lun:"+tg.Value] = true
		}
	}
	if len(hosts) > maxPlanHosts {
		hosts = hosts[:maxPlanHosts]
	}
	if len(hosts) > 0 {
		hr, fabs, err := t.HostFabricRefs(ctx, hosts)
		if err != nil {
			return nil, nil, err
		}
		for _, r := range hr {
			set[r] = true
		}
		for _, f := range fabs {
			sc["fabric:"+f] = true
		}
	}
	for _, m := range sgs {
		set["sg:"+m.Ref] = true
		a, _, _ := strings.Cut(m.Ref, "/")
		sc["array:"+a] = true
	}
	for _, d := range devs {
		if d.NAA != "" {
			set["lun:"+d.NAA] = true
		}
	}
	for r := range set {
		refs = append(refs, r)
		sc[r] = true
	}
	for r := range sc {
		scope = append(scope, r)
	}
	sort.Strings(refs)
	sort.Strings(scope)
	return refs, scope, nil
}

// windowChanges reads the history rows of the window that touch refs.
func windowChanges(ctx context.Context, t *topology.Snapshot, refs []string, from, to time.Time, limit int) ([]topology.Change, int, error) {
	if len(refs) == 0 {
		return nil, 0, nil
	}
	pg, err := t.Changes(ctx, topology.ChangeQuery{Refs: refs, From: from.UTC().Format(time.RFC3339), To: to.UTC().Format(time.RFC3339)},
		topology.Page{Limit: limit})
	if err != nil {
		return nil, 0, err
	}
	return pg.Rows, pg.Total, nil
}

func hasPF(ts []PlanTarget) bool {
	for _, t := range ts {
		switch t.Kind {
		case "sds", "pfpd", "pfpool", "pfgateway":
			return true
		}
	}
	return false
}

func leadInt(s string) int {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	v, _ := strconv.Atoi(s[:i])
	return v
}

// followUp builds the report. withMetrics: also read latency before vs after
// (the single-plan view; the list skips it).
func (s *Server) followUp(ctx context.Context, t *topology.Snapshot, p SavedPlan, all []SavedPlan, withMetrics bool) (*FollowReport, error) {
	key := "followup|" + p.ID + "|" + p.Saved.Format(time.RFC3339Nano) + "|" + strconv.FormatBool(withMetrics) + "|" + strconv.Itoa(len(all))
	v, err := s.pageCache.get(t, key, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		return s.buildFollowUp(ctx, t, p, all, withMetrics)
	})
	if err != nil {
		return nil, err
	}
	return v.(*FollowReport), nil
}

func (s *Server) buildFollowUp(ctx context.Context, t *topology.Snapshot, p SavedPlan, all []SavedPlan, withMetrics bool) (*FollowReport, error) {
	now := time.Now()
	rep := &FollowReport{Plan: p, Status: windowStatus(p, now), Unplanned: []topology.Change{}, Regressions: []Regression{}}
	n, err := t.PlanNames(ctx)
	if err != nil {
		return nil, err
	}
	sgNames, err := t.StorageGroupNames(ctx)
	if err != nil {
		return nil, err
	}
	if len(p.Steps) == 0 && strings.TrimSpace(p.Text) != "" {
		p.Steps = parsePlan(p.Text, n) // a plan written to the store by hand (or the demo)
		rep.Plan.Steps = p.Steps
	}
	from, to := p.From, p.To.Add(planBuildSlack)
	if to.After(now) {
		to = now
	}
	if rep.Status == "in window" {
		rep.Note = "The window is still open: steps not done yet may still come."
	}
	matched := map[int64]bool{}
	scopeSet := map[string]bool{}
	var touchedSGs []string
	var touchedHosts []string
	for _, st := range p.Steps {
		if rollbackLineRe.MatchString(st.Text) {
			continue // how to back out, not a step to have happened
		}
		fs := FollowStep{N: st.N, Text: st.Text}
		sgs := stepSGs(st.Text, sgNames)
		var arrays []string
		for _, m := range sgs {
			a, _, _ := strings.Cut(m.Ref, "/")
			if !slices.Contains(arrays, a) {
				arrays = append(arrays, a)
			}
			if !slices.Contains(touchedSGs, m.Ref) {
				touchedSGs = append(touchedSGs, m.Ref)
			}
		}
		var devs []topology.DevSG
		var missingIDs []string
		if ids := stepDevIDs(st.Text); len(ids) > 0 && len(sgs) > 0 {
			devs, err = t.DevicesByID(ctx, arrays, ids)
			if err != nil {
				return nil, err
			}
			got := map[string]bool{}
			for _, d := range devs {
				got[strings.ToUpper(d.DevID)] = true
			}
			for _, id := range ids {
				if !got[id] {
					missingIDs = append(missingIDs, id)
				}
			}
		}
		var luns []string
		for _, tg := range st.Targets {
			switch tg.Kind {
			case "lun":
				luns = append(luns, tg.Value)
			case "host":
				touchedHosts = append(touchedHosts, tg.Value)
			case "cluster":
				touchedHosts = append(touchedHosts, n.Clusters[tg.Value]...)
			}
		}
		if len(luns) > 0 && len(sgs) > 0 && len(devs) == 0 {
			if devs, err = t.DevicesByNAA(ctx, luns); err != nil {
				return nil, err
			}
		}
		refs, scope, err := stepRefs(ctx, t, n, st, sgs, devs)
		if err != nil {
			return nil, err
		}
		for _, r := range scope {
			scopeSet[r] = true
		}
		if rep.Status == "scheduled" {
			fs.Verdict, fs.Detail = "not checked", "Followed up once the window starts."
			rep.Steps = append(rep.Steps, fs)
			continue
		}
		rows, total, err := windowChanges(ctx, t, refs, from, to, maxFollowRows)
		if err != nil {
			return nil, err
		}
		rows = slices.DeleteFunc(rows, func(c topology.Change) bool { return c.Kind == topology.ChangeProblem })
		for _, c := range rows {
			matched[c.ID] = true
		}
		fs.Changes = rows
		switch {
		case len(sgs) > 0 && (moveWordRe.MatchString(st.Text) || addWordRe.MatchString(st.Text) || removeRe.MatchString(st.Text) || len(devs) > 0):
			fs.Verdict, fs.Detail = sgVerdict(st.Text, sgs, devs, missingIDs, rows)
		case len(luns) > 0 && st.Action == "remove":
			counts, err := t.LUNHostCounts(ctx, luns)
			if err != nil {
				return nil, err
			}
			fs.Verdict, fs.Detail = removeVerdict(luns, counts)
		case zoneWordRe.MatchString(st.Text):
			var zr []topology.Change
			for _, c := range rows {
				if c.Kind == topology.ChangeZone {
					zr = append(zr, c)
				}
			}
			if len(zr) > 0 {
				fs.Verdict, fs.Detail = "done", fmt.Sprintf("%s in the window: %s", pl(len(zr), "zone change", "zone changes"), clip(zr[0].Detail, 160))
			} else {
				fs.Verdict, fs.Detail = "not done", "No zone change on these objects in the window."
			}
		case len(refs) == 0 && hasPF(st.Targets):
			fs.Verdict, fs.Detail = "not checked", "The change history has no PowerFlex SDS, domain or gateway changes: look at the system on the PowerFlex page."
		case len(refs) == 0:
			fs.Verdict, fs.Detail = "not checked", "The step names nothing SANset knows, so it cannot be matched."
		case len(rows) > 0:
			fs.Verdict = "done"
			fs.Detail = fmt.Sprintf("%s in the window, e.g. %s", pl(total, "change", "changes"), clip(rows[0].Detail, 160))
		default:
			fs.Verdict = "no trace"
			fs.Detail = "Nothing in the change history for it. A reboot or swap shorter than one inventory build (hourly) can leave no trace; the state now is under Regressions."
		}
		rep.Steps = append(rep.Steps, fs)
	}
	// Unplanned: changes in the window on the same objects, fabrics or arrays
	// that no step accounts for. Problems go to regressions.
	var scope []string
	for r := range scopeSet {
		scope = append(scope, r)
	}
	sort.Strings(scope)
	rows, _, err := windowChanges(ctx, t, scope, from, to, 500)
	if err != nil {
		return nil, err
	}
	for _, c := range rows {
		switch {
		case c.Kind == topology.ChangeProblem:
			if c.Action == "appeared" {
				rep.Regressions = append(rep.Regressions, Regression{"Problem appeared " + c.At, c.Detail})
			}
		case !matched[c.ID]:
			rep.UnplannedTotal++
			if len(rep.Unplanned) < maxFollowRows {
				rep.Unplanned = append(rep.Unplanned, c)
			}
		}
	}
	// The hosts the plan names: an HBA logged out or unzoned now.
	slices.Sort(touchedHosts)
	for _, h := range slices.Compact(touchedHosts) {
		for _, d := range n.HostProblems[h] {
			rep.Regressions = append(rep.Regressions, Regression{hostShort(h) + " now", d})
		}
	}
	if withMetrics && rep.Status == "ended" {
		lat, note := s.sgLatencyDelta(ctx, touchedSGs, p.From, p.To, now)
		rep.Latency = lat
		for _, l := range lat {
			if l.Off {
				rep.Regressions = append(rep.Regressions, Regression{"Latency " + l.Object,
					fmt.Sprintf("write latency %.1f ms after vs %.1f ms before the window", l.After, l.Before)})
			}
		}
		if note != "" {
			rep.Note = strings.TrimSpace(rep.Note + " " + note)
		}
	}
	rep.Gaps = s.savedPlanGaps(ctx, t, n, p, all)
	rep.Summary, rep.Worst = followSummary(rep)
	if rep.Status == "scheduled" {
		rep.Summary, rep.Worst = "Scheduled: SANset follows it up once the window starts.", "ok"
		if withMetrics {
			rep.Quiet = s.quietWindows(ctx, t, n, p.Steps, now)
		}
	}
	return rep, nil
}

// sgVerdict: devices moved into (or out of) storage groups as the step says.
func sgVerdict(text string, sgs []sgMention, devs []topology.DevSG, missing []string, rows []topology.Change) (string, string) {
	var src, dst []string // sg names
	for _, m := range sgs {
		_, name, _ := strings.Cut(m.Ref, "/")
		switch m.Role {
		case "from":
			src = append(src, name)
		case "to":
			dst = append(dst, name)
		}
	}
	removing := removeRe.MatchString(text) && len(dst) == 0
	if len(src) == 0 && len(dst) == 0 {
		// One group, no "from"/"to": removing takes devices out of it, else into it.
		_, name, _ := strings.Cut(sgs[0].Ref, "/")
		if removing {
			src = []string{name}
		} else {
			dst = []string{name}
		}
	}
	moving := moveWordRe.MatchString(text) || removing
	if len(devs) > 0 {
		var bad []string
		done := 0
		for _, d := range devs {
			ok := true
			var why string
			for _, g := range dst {
				if !slices.Contains(d.SGs, g) {
					ok, why = false, "not in "+g
				}
			}
			if moving {
				for _, g := range src {
					if slices.Contains(d.SGs, g) {
						ok, why = false, "still in "+g
					}
				}
			}
			if ok {
				done++
			} else {
				bad = append(bad, d.DevID+" "+why)
			}
		}
		total := len(devs) + len(missing)
		verb := map[bool]string{true: "moved", false: "added"}[moving]
		if removing {
			verb = "removed"
		}
		det := fmt.Sprintf("%d of %d LUNs %s", done, total, verb)
		if len(bad) > 0 {
			det += "; " + strings.Join(bad[:min(4, len(bad))], ", ")
			if len(bad) > 4 {
				det += fmt.Sprintf(" and %d more", len(bad)-4)
			}
		}
		if len(missing) > 0 {
			det += "; not in the snapshot: " + strings.Join(missing[:min(4, len(missing))], ", ")
		}
		switch {
		case done == total:
			return "done", det + "."
		case done == 0:
			return "not done", det + "."
		}
		return "partly", det + "."
	}
	// No device list: count what the history says went into (or out of) the groups.
	want := 0
	if m := countRe.FindStringSubmatch(text); m != nil {
		want, _ = strconv.Atoi(m[1])
	}
	act, groups := "LUNs added", dst
	if len(dst) == 0 {
		act, groups = "LUNs removed", src
	}
	got := 0
	for _, c := range rows {
		if c.Kind != topology.ChangeSG || c.Action != act {
			continue
		}
		for _, g := range groups {
			if strings.Contains(c.Detail, "storage group "+g+" ") {
				got += leadInt(c.Detail)
			}
		}
	}
	verb := map[string]string{"LUNs added": "added to", "LUNs removed": "removed from"}[act]
	switch {
	case got == 0:
		return "not done", fmt.Sprintf("No LUNs %s %s in the window.", verb, strings.Join(groups, ", "))
	case want > 0 && got < want:
		return "partly", fmt.Sprintf("%d of %d LUNs %s %s.", got, want, verb, strings.Join(groups, ", "))
	}
	return "done", fmt.Sprintf("%s %s %s in the window.", pl(got, "LUN", "LUNs"), verb, strings.Join(groups, ", "))
}

// removeVerdict: LUNs a removal step names that hosts still see.
func removeVerdict(luns []string, counts map[string]int) (string, string) {
	var still []string
	for _, l := range luns {
		if counts[l] > 0 {
			still = append(still, fmt.Sprintf("%s still seen by %s", l, pl(counts[l], "host", "hosts")))
		}
	}
	done := len(luns) - len(still)
	det := fmt.Sprintf("%d of %d LUNs no longer seen by any host", done, len(luns))
	if len(still) > 0 {
		det += "; " + strings.Join(still[:min(3, len(still))], ", ")
		if len(still) > 3 {
			det += fmt.Sprintf(" and %d more", len(still)-3)
		}
	}
	switch {
	case len(still) == 0:
		return "done", det + "."
	case done == 0:
		return "not done", det + "."
	}
	return "partly", det + "."
}

func followSummary(rep *FollowReport) (string, string) {
	c := map[string]int{}
	for _, st := range rep.Steps {
		c[st.Verdict]++
	}
	var parts []string
	for _, v := range []string{"done", "partly", "not done", "no trace", "not checked"} {
		if c[v] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", c[v], v))
		}
	}
	if len(parts) == 0 {
		parts = append(parts, "no steps")
	}
	sum := strings.Join(parts, ", ")
	if rep.UnplannedTotal > 0 {
		sum += "; " + pl(rep.UnplannedTotal, "unplanned change", "unplanned changes")
	}
	if len(rep.Regressions) > 0 {
		sum += "; " + pl(len(rep.Regressions), "regression", "regressions")
	}
	worst := "ok"
	switch {
	case len(rep.Regressions) > 0:
		worst = "regression"
	case c["not done"] > 0:
		worst = "not done"
	case c["partly"] > 0 || rep.UnplannedTotal > 0:
		worst = "partly"
	}
	return sum + ".", worst
}

// sgLatencyDelta compares each storage group's write latency in the 2 hours
// before the window with the 2 hours after it.
func (s *Server) sgLatencyDelta(ctx context.Context, sgs []string, from, to, now time.Time) ([]LatencyDelta, string) {
	if len(sgs) == 0 {
		return nil, ""
	}
	if s.Metrics == nil {
		return nil, "No metrics database: latency before vs after was not compared."
	}
	if now.Sub(to) < 30*time.Minute {
		return nil, "Latency after the window is compared from 30 minutes after it ends."
	}
	if len(sgs) > maxFollowSGs {
		sgs = sgs[:maxFollowSGs]
	}
	var names []string
	for _, r := range sgs {
		_, n, _ := strings.Cut(r, "/")
		names = append(names, regexp.QuoteMeta(n))
	}
	q := `sanset_powermax_storage_group_write_response_time{id=~"` + strings.Join(names, "|") + `"}`
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	avg := func(a, b time.Time) (map[string]float64, error) {
		ser, err := s.Metrics.QueryRange(ctx, q, a, b, 5*time.Minute)
		if err != nil {
			return nil, err
		}
		out := map[string]float64{}
		for _, x := range ser {
			sum, k := 0.0, 0
			for _, pt := range x.Points {
				if !math.IsNaN(pt[1]) {
					sum += pt[1]
					k++
				}
			}
			if k > 0 {
				out[x.Labels["array"]+"/"+x.Labels["id"]] = sum / float64(k)
			}
		}
		return out, nil
	}
	end := to.Add(2 * time.Hour)
	if end.After(now) {
		end = now
	}
	before, err := avg(from.Add(-2*time.Hour), from)
	if err != nil {
		return nil, "Latency not compared: " + shortErr(err)
	}
	after, err := avg(to, end)
	if err != nil {
		return nil, "Latency not compared: " + shortErr(err)
	}
	var out []LatencyDelta
	for _, r := range sgs {
		b, ok1 := before[r]
		a, ok2 := after[r]
		if !ok1 || !ok2 {
			continue
		}
		out = append(out, LatencyDelta{Object: r, Before: math.Round(b*100) / 100, After: math.Round(a*100) / 100, Off: a > 1.5*b && a-b > 0.5})
	}
	return out, ""
}
