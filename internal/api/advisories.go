package api

// The Advisories page: a signed pack of vendor advisories, release-note bugs
// and end-of-support dates (internal/advisory), matched against the versions
// SANset polls. Upload and draft review on the same page, admins only.
// docs/advisories.md.

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/advisory"
	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/upgrade"
)

// AdvisoryConf is where the pack is kept and which keys may sign one.
type AdvisoryConf struct {
	Store SettingsStore                       // shared by every api pod (a ConfigMap)
	Keys  func() ([]ed25519.PublicKey, error) // trusted signing keys
	Demo  bool                                // the sample pack, in memory
	Off   string                              // why the page cannot load packs ("" = it can)

	mu    sync.Mutex
	at    time.Time
	state *advState
	ver   string
}

// advState is what the store keeps: the verified pack and the drafts.
type advState struct {
	Pack     *advisory.Pack       `json:"pack,omitempty"`
	LoadedAt time.Time            `json:"loaded_at"`
	LoadedBy string               `json:"loaded_by"`
	Drafts   map[string]*advDraft `json:"drafts"` // by doc id
}

// advDraft is a model-drafted rule and what an admin did with it. Only an
// "active" draft is matched; the model never makes one active.
type advDraft struct {
	advisory.Draft
	Status string    `json:"status"` // draft | active | rejected
	By     string    `json:"by"`     // who drafted or decided last
	At     time.Time `json:"at"`
	Model  string    `json:"model,omitempty"`
}

// maxAdvStateBytes keeps the state under a ConfigMap's 1 MiB.
const maxAdvStateBytes = 900 << 10

func (s *Server) advisoryConf() *AdvisoryConf {
	if s.Advisories != nil {
		return s.Advisories
	}
	s.advMu.Lock()
	defer s.advMu.Unlock()
	var c config.Advisories
	if s.Settings != nil && s.Settings.Demo {
		c.Demo = true
	} else if s.Settings != nil && s.Settings.Base != nil {
		if b, err := s.Settings.Base(); err == nil {
			c = b.API.Advisories
		}
	}
	c = c.WithDefaults()
	if s.advAuto == nil || c != s.advFrom {
		s.advAuto, s.advFrom = NewAdvisoryConf(c), c
	}
	return s.advAuto
}

// NewAdvisoryConf builds the store and key loader from config.
func NewAdvisoryConf(c config.Advisories) *AdvisoryConf {
	c = c.WithDefaults()
	if c.Demo {
		return demoAdvisoryConf()
	}
	ac := &AdvisoryConf{Keys: func() ([]ed25519.PublicKey, error) {
		b, err := os.ReadFile(c.KeysFile)
		if err != nil {
			return nil, fmt.Errorf("no trusted key (%s): %w", c.KeysFile, err)
		}
		return upgrade.ParsePublicKeys(b)
	}}
	if c.ConfigMap != "" {
		cm, err := InClusterConfigMap(c.Namespace, c.ConfigMap, "advisories.json")
		if err != nil {
			ac.Off = err.Error()
			ac.Store = &MemStore{}
			return ac
		}
		ac.Store = cm
	} else {
		ac.Store = &FileStore{Path: c.File}
	}
	return ac
}

// demoAdvisoryConf: the sample pack signed by a key made up at start, with
// one model draft waiting for review (the demo has no model).
func demoAdvisoryConf() *AdvisoryConf {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	ac := &AdvisoryConf{Demo: true, Store: &MemStore{}, Keys: func() ([]ed25519.PublicKey, error) { return []ed25519.PublicKey{pub}, nil }}
	files := advisory.SampleFiles()
	if err := advisory.SignFiles(files, advisory.Manifest{Name: "Storage advisories (sample)", Version: "2026-12-01", BuiltBy: "demo"}, priv); err != nil {
		ac.Off = err.Error()
		return ac
	}
	pk, err := advisory.FromFiles(files, []ed25519.PublicKey{pub})
	if err != nil {
		ac.Off = err.Error()
		return ac
	}
	st := &advState{Pack: pk, LoadedAt: time.Now().Add(-26 * time.Hour).UTC(), LoadedBy: "gilad", Drafts: map[string]*advDraft{}}
	for _, d := range pk.Docs {
		if d.ID == "VMSA-2026-0021" {
			// Drafted from the text and confirmed by an admin: it matches the
			// hosts still on 8.0U3b (ESXi builds from the kuparashit export).
			raw := map[string]any{"applies": true, "id": d.ID, "kind": "advisory", "vendor": "VMware", "product": "esxi",
				"title": "ESXi: storage stack PSOD with a high number of paths", "severity": "high",
				"summary":  "Hosts with more than 4,096 storage paths may stop with a purple screen during a rescan.",
				"affected": []any{map[string]any{"from": "8.0", "to": "", "below": "8.0U3c", "prefix": ""}},
				"fixed_in": []any{"8.0U3c"}, "models": []any{}, "features": []any{},
				"workaround": "Keep hosts under 4,096 paths; do not rescan during busy hours.",
				"evidence":   "Affected: ESXi 8.0 before 8.0 Update 3c. Fixed in ESXi 8.0 Update 3c."}
			if dr, err := advisory.ParseDraft(raw, d); err == nil {
				st.Drafts[d.ID] = &advDraft{Draft: dr, Status: "active", By: "gilad", At: time.Now().Add(-20 * time.Hour).UTC(), Model: "claude (demo)"}
			}
			continue
		}
		if d.ID != "NTAP-20261201-0003" {
			continue
		}
		raw := map[string]any{"applies": true, "id": d.ID, "kind": "advisory", "vendor": "NetApp", "product": "ontap",
			"title": "ONTAP: LUN may go offline after a volume move to a FabricPool aggregate", "severity": "high",
			"summary":  "A LUN in a volume moved to a FabricPool aggregate may go offline until the volume is remounted.",
			"affected": []any{map[string]any{"from": "9.15.1", "to": "9.15.1P2", "below": "", "prefix": ""}, map[string]any{"from": "", "to": "", "below": "", "prefix": "9.16.1"}},
			"fixed_in": []any{"9.15.1P3", "9.16.1P1"}, "models": []any{}, "features": []any{},
			"workaround": "Do not move SAN volumes to FabricPool aggregates until fixed.",
			"evidence":   "Affected releases: ONTAP 9.15.1 through 9.15.1P2, and ONTAP 9.16.1."}
		if dr, err := advisory.ParseDraft(raw, d); err == nil {
			st.Drafts[d.ID] = &advDraft{Draft: dr, Status: "draft", By: "model", At: time.Now().Add(-25 * time.Hour).UTC(), Model: "claude (demo)"}
		}
	}
	b, _ := json.Marshal(st)
	if _, err := ac.Store.Write(context.Background(), b, hashVersion(nil)); err != nil {
		ac.Off = err.Error()
	}
	return ac
}

// load reads the state, at most every 30 s per pod (other pods' uploads show
// up within that).
func (c *AdvisoryConf) load(ctx context.Context, fresh bool) (*advState, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !fresh && c.state != nil && time.Since(c.at) < 30*time.Second {
		return c.state, c.ver, nil
	}
	b, ver, err := c.Store.Read(ctx)
	if err != nil {
		return nil, "", err
	}
	st := &advState{}
	if len(b) > 0 {
		if err := json.Unmarshal(b, st); err != nil {
			return nil, "", fmt.Errorf("advisories store: %w", err)
		}
	}
	if st.Drafts == nil {
		st.Drafts = map[string]*advDraft{}
	}
	c.state, c.ver, c.at = st, ver, time.Now()
	return st, ver, nil
}

// save writes the state if nobody saved in between.
func (c *AdvisoryConf) save(ctx context.Context, st *advState, ver string) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if len(b) > maxAdvStateBytes {
		return fmt.Errorf("the pack and drafts take %d KiB; at most %d KiB fit (a ConfigMap): carry fewer or shorter docs", len(b)>>10, maxAdvStateBytes>>10)
	}
	nv, err := c.Store.Write(ctx, b, ver)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.state, c.ver, c.at = st, nv, time.Now()
	c.mu.Unlock()
	return nil
}

// activeRules: the pack's rules and every confirmed draft.
func (st *advState) activeRules() []advisory.Rule {
	if st == nil || st.Pack == nil {
		return nil
	}
	out := slices.Clone(st.Pack.Rules)
	for _, d := range st.Pack.Docs {
		if dr := st.Drafts[d.ID]; dr != nil && dr.Status == "active" {
			out = append(out, dr.Rule)
		}
	}
	return out
}

type advPackInfo struct {
	Name, Version, Built, BuiltBy, Notes, Signer string
	LoadedAt                                     time.Time
	LoadedBy                                     string
	Rules, EOS, Docs, Active                     int
}

type advDocView struct {
	ID, Title, Vendor, Product, Link string
	Status                           string // none | draft | active | rejected
	Draft                            *advDraft
	Excerpt                          string
}

type advCoverage struct {
	Product   string
	Name      string
	Known     int    // objects with a version
	NoVersion int    // objects SANset knows with no version
	Note      string // what is not polled
}

type advisoriesResp struct {
	Pack     *advPackInfo
	Matches  []advisory.Result
	EOS      []advisory.EOSResult
	Docs     []advDocView
	Coverage []advCoverage
	Counts   map[string]int // affected matches by severity
	CanEdit  bool
	Why      string
	Model    string // the model that drafts rules; "" = none
	Where    string
	Demo     bool
	Off      string `json:",omitempty"`
	Errors   []string
	At       time.Time
}

// advisoryView builds the page's answer (matching is SANset's own code).
func (s *Server) advisoryView(ctx context.Context) (*advisoriesResp, *advState, error) {
	ac := s.advisoryConf()
	out := &advisoriesResp{Matches: []advisory.Result{}, EOS: []advisory.EOSResult{}, Docs: []advDocView{}, Coverage: []advCoverage{},
		Counts: map[string]int{}, Where: ac.Store.Where(), Demo: ac.Demo, Off: ac.Off, Errors: []string{}, At: time.Now().UTC()}
	if m := s.aiModel(); m != nil {
		out.Model = m.Name()
	}
	st, _, err := ac.load(ctx, false)
	if err != nil {
		return nil, nil, err
	}
	est, err := s.advEstate(ctx)
	if err != nil {
		return nil, nil, err
	}
	out.Coverage, out.Errors = est.coverage, append(out.Errors, est.errors...)
	if st.Pack == nil {
		return out, st, nil
	}
	m := st.Pack.Manifest
	out.Pack = &advPackInfo{Name: m.Name, Version: m.Version, Built: m.Built, BuiltBy: m.BuiltBy, Notes: m.Notes, Signer: st.Pack.Signer,
		LoadedAt: st.LoadedAt, LoadedBy: st.LoadedBy, Rules: len(st.Pack.Rules), EOS: len(st.Pack.EOS), Docs: len(st.Pack.Docs)}
	rules := st.activeRules()
	out.Pack.Active = len(rules)
	out.Matches = advisory.Match(rules, est.objects)
	for _, r := range out.Matches {
		if r.Affected > 0 {
			out.Counts[r.Rule.Severity]++
		}
	}
	out.EOS = advisory.EndOfSupport(st.Pack.EOS, est.objects, time.Now())
	for _, d := range st.Pack.Docs {
		v := advDocView{ID: d.ID, Title: d.Title, Vendor: d.Vendor, Product: d.Product, Link: d.Link, Status: "none", Excerpt: advisory.Clip(d.Text, 600)}
		if dr := st.Drafts[d.ID]; dr != nil {
			v.Status, v.Draft = dr.Status, dr
		}
		out.Docs = append(out.Docs, v)
	}
	return out, st, nil
}

func (s *Server) advisoryRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/advisories", s.getAdvisories)
	mux.HandleFunc("GET /api/advisories/docs/{id}", s.getAdvisoryDoc)
	mux.HandleFunc("POST /api/advisories/pack", s.postAdvisoryPack)
	mux.HandleFunc("DELETE /api/advisories/pack", s.deleteAdvisoryPack)
	mux.HandleFunc("POST /api/advisories/docs/{id}/draft", s.draftAdvisory)
	mux.HandleFunc("PUT /api/advisories/docs/{id}", s.reviewAdvisory)
}

func (s *Server) getAdvisories(w http.ResponseWriter, r *http.Request) {
	out, _, err := s.advisoryView(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	out.CanEdit, out.Why, _ = s.canEditAdvisories(r)
	writeJSON(w, out)
}

func (s *Server) getAdvisoryDoc(w http.ResponseWriter, r *http.Request) {
	st, _, err := s.advisoryConf().load(r.Context(), false)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	if st.Pack != nil {
		for _, d := range st.Pack.Docs {
			if d.ID == r.PathValue("id") {
				writeJSON(w, map[string]any{"Doc": d, "Draft": st.Drafts[d.ID]})
				return
			}
		}
	}
	writeErr(w, http.StatusNotFound, errors.New("no such doc in the loaded pack"))
}

// canEditAdvisories: the same people who may change Settings (admins).
func (s *Server) canEditAdvisories(r *http.Request) (bool, string, string) {
	if s.Settings == nil {
		return false, "The Settings screen is off here (api.settings), so nobody can load packs from the UI.", "anonymous"
	}
	if ac := s.advisoryConf(); ac.Off != "" {
		return false, ac.Off, "anonymous"
	}
	return s.canEditSettings(r)
}

func (s *Server) postAdvisoryPack(w http.ResponseWriter, r *http.Request) {
	can, why, user := s.canEditAdvisories(r)
	if !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return
	}
	// A form on another site cannot send this type without asking first (CORS).
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/octet-stream") {
		writeErr(w, http.StatusUnsupportedMediaType, errors.New("send the file as application/octet-stream"))
		return
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, advisory.MaxPackBytes))
	if err != nil {
		writeErr(w, http.StatusRequestEntityTooLarge, fmt.Errorf("upload: %w", err))
		return
	}
	ac := s.advisoryConf()
	keys, err := ac.Keys()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	pk, err := advisory.Read(b, keys)
	if err != nil {
		slog.Warn("advisory pack refused", "user", user, "err", err)
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	st, ver, err := ac.load(r.Context(), true)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	if st.Pack != nil && advisory.Compare(pk.Manifest.Version, st.Pack.Manifest.Version) < 0 && r.URL.Query().Get("older") != "1" {
		writeErr(w, http.StatusConflict, fmt.Errorf("this pack (%s) is older than the loaded one (%s)", pk.Manifest.Version, st.Pack.Manifest.Version))
		return
	}
	// Drafts carry over for docs still in the new pack.
	ns := &advState{Pack: pk, LoadedAt: time.Now().UTC(), LoadedBy: user, Drafts: map[string]*advDraft{}}
	for _, d := range pk.Docs {
		if dr := st.Drafts[d.ID]; dr != nil {
			ns.Drafts[d.ID] = dr
		}
	}
	if err := ac.save(r.Context(), ns, ver); err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	slog.Info("advisory pack loaded", "user", user, "name", pk.Manifest.Name, "version", pk.Manifest.Version,
		"signer", pk.Signer, "rules", len(pk.Rules), "eos", len(pk.EOS), "docs", len(pk.Docs))
	s.advCache.reset()
	s.getAdvisories(w, r)
}

func (s *Server) deleteAdvisoryPack(w http.ResponseWriter, r *http.Request) {
	can, why, user := s.canEditAdvisories(r)
	if !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return
	}
	ac := s.advisoryConf()
	_, ver, err := ac.load(r.Context(), true)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	if err := ac.save(r.Context(), &advState{Drafts: map[string]*advDraft{}}, ver); err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	slog.Info("advisory pack removed", "user", user)
	s.getAdvisories(w, r)
}

// advisoryDraftTool is the forced tool the model fills from an advisory's text.
var advisoryDraftTool = Tool{Name: "advisory_rule", Description: "The advisory as a structured rule SANset can match.", Schema: advisory.DraftSchema()}

// draftAdvisory asks the model to draft a rule from one doc. The draft waits
// for an admin; it is never matched before that.
func (s *Server) draftAdvisory(w http.ResponseWriter, r *http.Request) {
	can, why, user := s.canEditAdvisories(r)
	if !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return
	}
	asst := s.assistant()
	if asst == nil || asst.Model == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no model is set (api.ai): write the rule by hand, or add it to the pack as structured JSON"))
		return
	}
	ac := s.advisoryConf()
	st, _, err := ac.load(r.Context(), true)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	doc, ok := st.doc(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, errors.New("no such doc in the loaded pack"))
		return
	}
	if !asst.acquire() {
		writeErr(w, http.StatusTooManyRequests, errBusy)
		return
	}
	defer asst.release()
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	prompt := fmt.Sprintf("Advisory %s: %s\nVendor: %s\nProduct hint: %s\n\n%s", doc.ID, doc.Title, doc.Vendor, doc.Product, doc.Text)
	raw, err := asst.Model.Extract(ctx, advisory.DraftSystem, prompt, advisoryDraftTool)
	if err != nil {
		writeErr(w, http.StatusBadGateway, fmt.Errorf("model: %s", shortErr(err)))
		return
	}
	dr, err := advisory.ParseDraft(raw, doc)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	// Save on the freshest state (someone may have reviewed in the 90 s).
	st, ver, err := ac.load(r.Context(), true)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	if old := st.Drafts[doc.ID]; old != nil && old.Status == "active" {
		writeErr(w, http.StatusConflict, errors.New("this doc's rule is already confirmed; reset it first"))
		return
	}
	ns := st.clone()
	ns.Drafts[doc.ID] = &advDraft{Draft: dr, Status: "draft", By: user, At: time.Now().UTC(), Model: asst.Model.Name()}
	if err := ac.save(r.Context(), ns, ver); err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	slog.Info("advisory draft", "user", user, "doc", doc.ID, "problem", dr.Problem, "evidence_found", dr.EvidenceFound)
	writeJSON(w, ns.Drafts[doc.ID])
}

type advReview struct {
	Action string         // confirm | reject | reset
	Rule   *advisory.Rule // the rule as the admin edited it (confirm)
}

// reviewAdvisory: an admin confirms (with edits), rejects or resets a draft.
// A confirmed rule must validate; only then is it matched.
func (s *Server) reviewAdvisory(w http.ResponseWriter, r *http.Request) {
	can, why, user := s.canEditAdvisories(r)
	if !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return
	}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		writeErr(w, http.StatusUnsupportedMediaType, errors.New("send JSON"))
		return
	}
	var in advReview
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	ac := s.advisoryConf()
	st, ver, err := ac.load(r.Context(), true)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	doc, ok := st.doc(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, errors.New("no such doc in the loaded pack"))
		return
	}
	ns := st.clone()
	cur := ns.Drafts[doc.ID]
	now := time.Now().UTC()
	switch in.Action {
	case "confirm":
		var rule advisory.Rule
		switch {
		case in.Rule != nil:
			rule = *in.Rule
		case cur != nil:
			rule = cur.Rule
		default:
			writeErr(w, http.StatusBadRequest, errors.New("no rule to confirm"))
			return
		}
		rule.Source, rule.Link = "draft:"+doc.ID, firstNonEmpty(rule.Link, doc.Link)
		if err := rule.Validate(); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		if slices.ContainsFunc(st.Pack.Rules, func(x advisory.Rule) bool { return x.ID == rule.ID }) {
			writeErr(w, http.StatusConflict, fmt.Errorf("the pack already has a rule %s", rule.ID))
			return
		}
		d := &advDraft{Status: "active", By: user, At: now}
		if cur != nil {
			d.Draft, d.Model = cur.Draft, cur.Model
		}
		d.Rule, d.Problem = rule, ""
		ns.Drafts[doc.ID] = d
	case "reject":
		if cur == nil {
			cur = &advDraft{}
		}
		d := *cur
		d.Status, d.By, d.At = "rejected", user, now
		ns.Drafts[doc.ID] = &d
	case "reset":
		delete(ns.Drafts, doc.ID)
	default:
		writeErr(w, http.StatusBadRequest, errors.New("action is confirm, reject or reset"))
		return
	}
	if err := ac.save(r.Context(), ns, ver); err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	slog.Info("advisory review", "user", user, "doc", doc.ID, "action", in.Action)
	s.getAdvisories(w, r)
}

func (st *advState) doc(id string) (advisory.Doc, bool) {
	if st.Pack == nil {
		return advisory.Doc{}, false
	}
	for _, d := range st.Pack.Docs {
		if d.ID == id {
			return d, true
		}
	}
	return advisory.Doc{}, false
}

// clone copies the drafts map (the cached state is shared by readers).
func (st *advState) clone() *advState {
	ns := *st
	ns.Drafts = make(map[string]*advDraft, len(st.Drafts))
	for k, v := range st.Drafts {
		ns.Drafts[k] = v
	}
	return &ns
}

// advisoryProblems: critical advisories with affected systems, for Home.
func (s *Server) advisoryProblems(ctx context.Context) []Problem {
	out, _, err := s.advisoryView(ctx)
	if err != nil || out.Pack == nil {
		return nil
	}
	var ps []Problem
	for _, m := range out.Matches {
		if m.Rule.Severity != "critical" || m.Affected == 0 {
			continue
		}
		p := Problem{Rule: "advisory", Category: catComp, Title: m.Line(), Detail: m.Rule.Title, Link: "/advisories", Count: m.Affected}
		for _, h := range m.Hits {
			if h.Status == "affected" && len(p.Objects) < problemObjectsMax {
				p.Objects = append(p.Objects, h.Name)
			}
		}
		ps = append(ps, p)
	}
	return ps
}

type advToolHit struct {
	Line       string
	Severity   string
	Title      string
	Link       string `json:",omitempty"`
	Workaround string `json:",omitempty"`
	Affected   []string
	Check      []string `json:",omitempty"` // systems to check by hand, with why
	Source     string   // pack, or the confirmed draft
}

// advisoriesTool is the MCP answer: lines first, systems listed, no text docs.
func (s *Server) advisoriesTool(ctx context.Context, product, severity, id string) (any, error) {
	v, _, err := s.advisoryView(ctx)
	if err != nil {
		return nil, err
	}
	if v.Pack == nil {
		return map[string]any{"Pack": nil, "Note": "No advisory pack is loaded (Advisories page, admins).", "Coverage": v.Coverage}, nil
	}
	maxRank := len(advisory.Severities)
	if severity != "" {
		maxRank = advisory.SevRank(severity)
	}
	var hits []advToolHit
	for _, m := range v.Matches {
		if product != "" && m.Rule.Product != product || advisory.SevRank(m.Rule.Severity) > maxRank || id != "" && !strings.EqualFold(m.Rule.ID, id) {
			continue
		}
		h := advToolHit{Line: m.Line(), Severity: m.Rule.Severity, Title: m.Rule.Title, Link: m.Rule.Link, Workaround: m.Rule.Workaround, Source: m.Rule.Source, Affected: []string{}}
		for _, x := range m.Hits {
			if x.Status == "affected" {
				h.Affected = append(h.Affected, x.Name+" "+x.Version)
			} else {
				h.Check = append(h.Check, x.Name+" "+x.Version+": "+x.Why)
			}
		}
		if id == "" && len(h.Affected) > 30 {
			h.Affected = append(h.Affected[:30], fmt.Sprintf("and %d more", len(h.Affected)-30))
		}
		hits = append(hits, h)
	}
	var eos []string
	for _, e := range v.EOS {
		if product == "" || e.EOS.Product == product {
			eos = append(eos, e.Line())
		}
	}
	pending := 0
	for _, d := range v.Docs {
		if d.Status == "none" || d.Status == "draft" {
			pending++
		}
	}
	return map[string]any{"Pack": v.Pack.Name + " " + v.Pack.Version, "Matches": hits, "EndOfSupport": eos, "Coverage": v.Coverage,
		"DocsNotReviewed": pending, "Errors": v.Errors}, nil
}
