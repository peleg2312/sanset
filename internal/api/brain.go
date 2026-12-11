package api

// The storage team's Claude Code brain inside SANset (docs/brain.md): the
// Settings > Brain tab, Sync now, the GitLab token, and the brain's skills,
// notes and read-only MCP servers as tools for Ask SANset.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/brain"
	"github.com/peleg2312/sanset/internal/config"
)

// BrainConf wires the brain into the api.
type BrainConf struct {
	Runtime *brain.Runtime
	// TokenStore keeps the GitLab token typed on Settings > Brain; nil:
	// the token is set outside SANset (the Secret or file at token_file).
	TokenStore TokenStore
	// Token reads the token now (for the collector access key).
	Token func() string
	// SharedKeyFile is the secret the collector also has (the session
	// key), for the access key when there is no GitLab token (brain.Key).
	SharedKeyFile string
}

// TokenStore writes the brain's GitLab token where both SANset pods read it.
type TokenStore interface {
	Write(ctx context.Context, token string) error
	Where() string
}

// FileTokenStore writes the token file directly (one process, dev).
type FileTokenStore struct{ Path string }

func (f *FileTokenStore) Where() string { return "file " + f.Path }
func (f *FileTokenStore) Write(_ context.Context, token string) error {
	if err := os.MkdirAll(filepath.Dir(f.Path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(f.Path, []byte(token+"\n"), 0o600)
}

// SecretTokenStore writes key gitlab-token of one Secret through the
// Kubernetes API (the api's Role may get and update that Secret only).
// Every SANset pod mounts it; the kubelet refreshes the file within about
// a minute.
type SecretTokenStore struct{ cm *ConfigMapStore }

// InClusterSecret builds the store for Secret name in the pod's namespace.
func InClusterSecret(namespace, name string) (*SecretTokenStore, error) {
	cm, err := InClusterConfigMap(namespace, name, "gitlab-token")
	if err != nil {
		return nil, err
	}
	return &SecretTokenStore{cm: cm}, nil
}

func (s *SecretTokenStore) Where() string { return "Secret " + s.cm.Namespace + "/" + s.cm.Name }

func (s *SecretTokenStore) Write(ctx context.Context, token string) error {
	u := s.cm.APIServer + "/api/v1/namespaces/" + s.cm.Namespace + "/secrets/" + s.cm.Name
	tok, err := s.cm.Token()
	if err != nil {
		return err
	}
	do := func(method string, body []byte) (map[string]any, error) {
		var rd io.Reader
		if body != nil {
			rd = bytes.NewReader(body)
		}
		req, _ := http.NewRequestWithContext(ctx, method, u, rd)
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Accept", "application/json")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := s.cm.Client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if resp.StatusCode/100 != 2 {
			return nil, fmt.Errorf("secret %s: %s", s.cm.Name, resp.Status) // the body may echo the Secret: never logged
		}
		var m map[string]any
		return m, json.Unmarshal(b, &m)
	}
	sec, err := do(http.MethodGet, nil)
	if err != nil {
		return err
	}
	data, _ := sec["data"].(map[string]any)
	if data == nil {
		data = map[string]any{}
	}
	data["gitlab-token"] = base64.StdEncoding.EncodeToString([]byte(token))
	sec["data"] = data
	delete(sec, "stringData")
	body, _ := json.Marshal(sec)
	_, err = do(http.MethodPut, body)
	return err
}

func (s *Server) brainRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/brain", s.getBrain)
	mux.HandleFunc("POST /api/brain/sync", s.brainSync)
	mux.HandleFunc("PUT /api/brain/token", s.brainToken)
	mux.HandleFunc("POST /api/brain/test", s.brainTest)
	mux.HandleFunc("GET /api/brain/file", s.brainFile)
	mux.HandleFunc("GET /api/brain/related", s.brainRelated)
	mux.HandleFunc("GET /api/brain/live", s.liveKinds)
	mux.HandleFunc("POST /api/brain/live", s.brainLive)
}

type brainFileView struct {
	Path, Kind, Name, Description string
	Bytes                         int
	Off                           bool `json:",omitempty"`
}

type brainView struct {
	On         bool
	Ask        bool // Ask SANset uses it
	Demo       bool
	Status     brain.Status
	Fetched    time.Time // when this api replica last read the collector
	FetchError string    `json:",omitempty"`
	Token      bool      // a token file is there
	TokenWhere string    // where Settings writes it ("" = not from the screen)
	Bundle     *struct {
		Project, Ref, Commit, Message, Author, Plugin, Name, Version, Description, TeamTitle string
		CommittedAt                                                                          time.Time
		Layout                                                                               brain.Layout
		Skipped                                                                              int
		Bytes                                                                                int64
		Counts                                                                               map[string]int
	} `json:",omitempty"`
	Skills  []brainFileView
	Agents  []brainFileView
	Docs    []brainFileView // knowledge and rules, newest folders first
	Hooks   []brain.Hook
	Servers []brain.ServerView
	Pending []string
	// Self is what the brain's .mcp.json needs to use SANset (its /mcp).
	SelfMCP bool
}

func (s *Server) brainRuntime() *brain.Runtime {
	if s.Brain == nil {
		return nil
	}
	return s.Brain.Runtime
}

func (s *Server) getBrain(w http.ResponseWriter, r *http.Request) {
	rt := s.brainRuntime()
	out := brainView{Skills: []brainFileView{}, Agents: []brainFileView{}, Docs: []brainFileView{}, Hooks: []brain.Hook{}, Servers: []brain.ServerView{}, Pending: []string{}, SelfMCP: s.MCP != nil}
	if rt == nil {
		writeJSON(w, out)
		return
	}
	cfg := rt.Config()
	st := rt.State()
	out.On, out.Ask, out.Demo, out.Status = cfg.On(), cfg.UseInAsk(), cfg.Demo, st.Status
	out.Fetched, out.FetchError = rt.Fetched()
	if s.Brain.Token != nil {
		out.Token = s.Brain.Token() != ""
	}
	if ts := s.Brain.TokenStore; ts != nil {
		out.TokenWhere = ts.Where()
	}
	if b := rt.Bundle(); b != nil {
		v := &struct {
			Project, Ref, Commit, Message, Author, Plugin, Name, Version, Description, TeamTitle string
			CommittedAt                                                                          time.Time
			Layout                                                                               brain.Layout
			Skipped                                                                              int
			Bytes                                                                                int64
			Counts                                                                               map[string]int
		}{Project: b.Project, Ref: b.Ref, Commit: b.Commit, Message: b.Message, Author: b.Author, Plugin: b.Plugin, Name: b.Name, Version: b.Version,
			Description: b.Description, TeamTitle: b.TeamTitle, CommittedAt: b.CommittedAt, Layout: b.Layout, Skipped: b.Skipped, Bytes: b.Bytes, Counts: map[string]int{}}
		for _, f := range b.Files {
			v.Counts[f.Kind]++
			fv := brainFileView{Path: f.Path, Kind: f.Kind, Name: f.Name, Description: f.Description, Bytes: f.Bytes, Off: f.Off}
			switch f.Kind {
			case "skill":
				out.Skills = append(out.Skills, fv)
			case "agent":
				out.Agents = append(out.Agents, fv)
			case "knowledge", "rules":
				out.Docs = append(out.Docs, fv)
			}
		}
		if v.Layout.SkillDirs == nil {
			v.Layout.SkillDirs, v.Layout.AgentDirs, v.Layout.DocDirs = []string{}, []string{}, []string{}
		}
		if v.Layout.Notes == nil {
			v.Layout.Notes = []string{}
		}
		out.Bundle = v
		out.Hooks = b.Hooks
		out.Servers = rt.Servers()
		if b.Pending != nil {
			out.Pending = b.Pending
		}
	}
	writeJSON(w, out)
}

// brainFile shows one synced file (skills, notes) on Settings > Brain.
func (s *Server) brainFile(w http.ResponseWriter, r *http.Request) {
	rt := s.brainRuntime()
	var b *brain.Bundle
	if rt != nil {
		b = rt.Bundle()
	}
	if b == nil {
		writeErr(w, http.StatusNotFound, errors.New("no brain synced"))
		return
	}
	f := b.File(r.URL.Query().Get("path"))
	if f == nil {
		writeErr(w, http.StatusNotFound, errors.New("no such file in the brain"))
		return
	}
	writeJSON(w, map[string]any{"Path": f.Path, "Kind": f.Kind, "Text": f.Text})
}

func (s *Server) brainSync(w http.ResponseWriter, r *http.Request) {
	if s.Settings == nil {
		writeErr(w, http.StatusNotFound, errors.New("the Settings screen is off"))
		return
	}
	can, why, user := s.canEditSettings(r)
	if !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return
	}
	rt := s.brainRuntime()
	if rt == nil || !rt.Config().On() {
		writeErr(w, http.StatusBadRequest, errors.New("set the brain's GitLab repository first"))
		return
	}
	if rt.Config().Demo || s.Settings.Demo {
		writeJSON(w, map[string]string{"Note": "Demo: the sample brain is always in sync."})
		return
	}
	if s.CollectorURL == "" {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no collector to sync from (api.collector_url)"))
		return
	}
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, strings.TrimRight(s.CollectorURL, "/")+"/brain/sync", nil)
	if k := brain.Key(s.Brain.Token(), s.Brain.SharedKeyFile); k != "" {
		req.Header.Set("Authorization", "Bearer "+k)
	}
	hc := s.CollectorClient
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{Proxy: nil}}
	}
	resp, err := hc.Do(req)
	if err != nil {
		writeErr(w, http.StatusBadGateway, fmt.Errorf("collector: %w", err))
		return
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if resp.StatusCode != http.StatusAccepted {
		writeErr(w, resp.StatusCode, errors.New(strings.TrimSpace(string(b))))
		return
	}
	slog.Info("brain: sync now", "user", user)
	writeJSON(w, map[string]string{"Note": "Checking GitLab now. The new brain shows here within a minute."})
}

func (s *Server) brainToken(w http.ResponseWriter, r *http.Request) {
	if s.Settings == nil {
		writeErr(w, http.StatusNotFound, errors.New("the Settings screen is off"))
		return
	}
	can, why, user := s.canEditSettings(r)
	if !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return
	}
	var in struct{ Token string }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("send {Token}"))
		return
	}
	in.Token = strings.TrimSpace(in.Token)
	if strings.ContainsAny(in.Token, " \t\r\n") || len(in.Token) > 512 {
		writeErr(w, http.StatusBadRequest, errors.New("that does not look like a GitLab token"))
		return
	}
	if s.Settings.Demo {
		writeJSON(w, map[string]string{"Note": "Demo: the token is not kept."})
		return
	}
	if s.Brain == nil || s.Brain.TokenStore == nil {
		writeErr(w, http.StatusBadRequest, errors.New("the token is set outside SANset here: put it in brain.token_file (the brain Secret)"))
		return
	}
	if err := s.Brain.TokenStore.Write(r.Context(), in.Token); err != nil {
		slog.Error("brain: token save failed", "user", user, "err", err)
		writeErr(w, http.StatusBadGateway, fmt.Errorf("could not save the token: %w", err))
		return
	}
	what := "GitLab token replaced"
	if in.Token == "" {
		what = "GitLab token removed"
	}
	slog.Info("brain: "+what, "user", user, "where", s.Brain.TokenStore.Where())
	s.noteHistory(r.Context(), user, "Brain: "+what)
	writeJSON(w, map[string]string{"Note": "Saved. SANset uses the new token within about a minute."})
}

// noteHistory adds a line to the Settings history (best effort).
func (s *Server) noteHistory(ctx context.Context, user, what string) {
	sc := s.Settings
	sc.mu.Lock()
	defer sc.mu.Unlock()
	data, ver, err := sc.Store.Read(ctx)
	if err != nil {
		return
	}
	ov, err := config.ParseOverlay(data)
	if err != nil {
		return
	}
	ov.History = append(ov.History, config.Change{At: time.Now().UTC().Truncate(time.Second), User: user, What: what})
	if n := len(ov.History); n > config.MaxHistory {
		ov.History = ov.History[n-config.MaxHistory:]
	}
	if b, err := config.MarshalOverlay(ov); err == nil {
		sc.Store.Write(ctx, b, ver)
	}
}

// brainTest reads the repository once with the settings on the screen
// (and a token typed there, which is not kept): two GitLab calls.
func (s *Server) brainTest(w http.ResponseWriter, r *http.Request) {
	if s.Settings == nil {
		writeErr(w, http.StatusNotFound, errors.New("the Settings screen is off"))
		return
	}
	if can, why, _ := s.canEditSettings(r); !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return
	}
	var in struct {
		Brain config.Brain `json:"brain"`
		Token string       `json:"token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	c := in.Brain
	if err := c.Validate(); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if !c.On() {
		writeErr(w, http.StatusBadRequest, errors.New("enter the GitLab URL and the project"))
		return
	}
	type check struct {
		What, Detail string
		OK           bool
		Ms           int64
	}
	var checks []check
	var layout *brain.Layout
	counts := map[string]int{}
	if s.Settings.Demo {
		b, _ := brain.SampleBundle()
		checks = append(checks, check{"GitLab", "demo: not called; the sample brain is shown", true, 0})
		layout = &b.Layout
		for _, f := range b.Files {
			counts[f.Kind]++
		}
		counts["servers"] = len(b.Servers)
		writeJSON(w, map[string]any{"Checks": checks, "Layout": layout, "Counts": counts})
		return
	}
	cfg := c.WithDefaults()
	tok := strings.TrimSpace(in.Token)
	if tok == "" && s.Brain != nil && s.Brain.Token != nil {
		// The kept token goes only to the GitLab it was saved for: a test
		// leaves no trace in the change history, so it must not send the
		// token to an address typed on the screen.
		saved := ""
		if rt := s.brainRuntime(); rt != nil {
			saved = rt.Config().GitLabURL
		}
		if !sameURLOrigin(saved, cfg.GitLabURL) {
			writeErr(w, http.StatusBadRequest, errors.New("type the token to test another GitLab address: the saved token is sent only to "+firstNonEmpty(originOf(saved), "the saved address")))
			return
		}
		tok = s.Brain.Token()
	}
	// CA files only from the allowed folders (as a save would).
	if cfg.CAFile != "" {
		if base, err := s.Settings.Base(); err == nil {
			if err := config.CheckOverlay(base, &config.Overlay{Brain: &cfg}); err != nil {
				writeErr(w, http.StatusBadRequest, err)
				return
			}
		}
	}
	hc, err := brain.HTTPClient(cfg.CAFile, cfg.Insecure, time.Minute)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	g := brain.NewGitLab(cfg, tok, hc)
	t0 := time.Now()
	head, err := g.Head(ctx)
	if err != nil {
		checks = append(checks, check{"Branch " + cfg.Ref, err.Error(), false, time.Since(t0).Milliseconds()})
		writeJSON(w, map[string]any{"Checks": checks})
		return
	}
	checks = append(checks, check{"Branch " + cfg.Ref, fmt.Sprintf("commit %.8s by %s, %s: %s", head.ID, head.AuthorName, head.CommittedAt.Format("2006-01-02 15:04"), head.Title), true, time.Since(t0).Milliseconds()})
	t0 = time.Now()
	b, err := g.Archive(ctx, head.ID, cfg.Plugin, cfg.Docs)
	if err != nil {
		checks = append(checks, check{"Read the repository", err.Error(), false, time.Since(t0).Milliseconds()})
		writeJSON(w, map[string]any{"Checks": checks})
		return
	}
	for _, f := range b.Files {
		counts[f.Kind]++
	}
	counts["servers"] = len(b.Servers)
	counts["hooks"] = len(b.Hooks)
	checks = append(checks, check{"Read the repository", fmt.Sprintf("%d skills, %d agents, %d notes, %d MCP servers, %d hooks (%.1f MB read)",
		counts["skill"], counts["agent"], counts["knowledge"]+counts["rules"], len(b.Servers), len(b.Hooks), float64(g.Bytes)/(1<<20)), true, time.Since(t0).Milliseconds()})
	writeJSON(w, map[string]any{"Checks": checks, "Layout": b.Layout, "Counts": counts})
}

// setBrainSection saves the brain section of the overlay.
func setBrainSection(ov *config.Overlay, v json.RawMessage, reset bool, before *config.Config) (string, error) {
	if reset {
		if ov.Brain == nil {
			return "", nil
		}
		ov.Brain = nil
		return "Brain back to config.yaml", nil
	}
	var in config.Brain
	d := json.NewDecoder(bytes.NewReader(v))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return "", fmt.Errorf("brain: %w", err)
	}
	in.GitLabURL = strings.TrimRight(strings.TrimSpace(in.GitLabURL), "/")
	in.Project = strings.Trim(strings.TrimSpace(in.Project), "/")
	in.Ref, in.Plugin = strings.TrimSpace(in.Ref), strings.Trim(strings.TrimSpace(in.Plugin), "/")
	// A GitLab project URL pasted whole: split it.
	if u := in.GitLabURL; strings.Count(u, "/") > 2 && in.Project == "" {
		i := strings.Index(u[8:], "/") + 8
		in.GitLabURL, in.Project = u[:i], strings.TrimSuffix(strings.Trim(u[i:], "/"), ".git")
	}
	in.Docs = slices.DeleteFunc(in.Docs, func(d string) bool { return strings.TrimSpace(d) == "" })
	in.Servers = slices.DeleteFunc(in.Servers, func(x config.BrainServer) bool {
		return !x.Disabled && x.CallsPerMinute == 0 && x.MaxConcurrent == 0 && len(x.Deny) == 0 // all defaults: not worth a line
	})
	if err := in.Validate(); err != nil {
		return "", err
	}
	cur := before.Brain
	cur.TokenFile, cur.Demo = "", false
	cmp := in
	if fmt.Sprint(cmp) == fmt.Sprint(cur) {
		return "", nil
	}
	ov.Brain = &in
	if !in.On() {
		return "Brain: off", nil
	}
	what := "Brain: " + in.GitLabURL + "/" + in.Project + " @ " + firstNonEmpty(in.Ref, "main")
	var off []string
	for _, x := range in.Servers {
		if x.Disabled {
			off = append(off, x.Name)
		}
	}
	if len(off) > 0 {
		what += ", servers off: " + strings.Join(off, ", ")
	}
	if in.Ask != nil && !*in.Ask {
		what += ", not used by Ask"
	}
	return what, nil
}

// brainRelated finds the team's notes, runbooks, past incidents and skills
// that match what a page shows (GET /api/brain/related?q=...): no model,
// the team's own words with their paths.
func (s *Server) brainRelated(w http.ResponseWriter, r *http.Request) {
	rt := s.brainRuntime()
	out := map[string]any{"Hits": []brain.Hit{}}
	if rt == nil || rt.Bundle() == nil {
		writeJSON(w, out)
		return
	}
	b := rt.Bundle()
	q := r.URL.Query().Get("q")
	if len(q) > 500 {
		q = q[:500]
	}
	limit := 5
	if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n > 0 && n <= 20 {
		limit = n
	}
	// Matched on the cause and the objects: a note that shares only generic
	// storage words with the page (LUN, volume, host) is not about it.
	hits := rt.SearchRelated(q, []string{"knowledge", "rules", "skill"}, limit)
	// Weak matches are noise next to a verdict: keep hits that match at
	// least half of the best one's score.
	var keep []brain.Hit
	for _, h := range hits {
		if h.Score >= hits[0].Score/2 {
			keep = append(keep, h)
		}
	}
	if keep == nil {
		keep = []brain.Hit{}
	}
	out["Hits"], out["Project"], out["Commit"] = keep, b.Project, b.Commit
	writeJSON(w, out)
}

// liveKinds says which "Check live" buttons can work now: a mapping whose
// server is used and offers the tool.
func (s *Server) liveKinds(w http.ResponseWriter, r *http.Request) {
	out := map[string]string{}
	rt := s.brainRuntime()
	if rt != nil && rt.Bundle() != nil {
		// Every page asks this on load: never wait long on a brain server
		// that hangs. Its tool list keeps loading in the background; the
		// buttons show at the next ask.
		ctx, cancel := context.WithTimeout(r.Context(), liveListWait)
		defer cancel()
		for _, k := range []string{"sg", "array_port", "switch_port", "wwpn"} {
			if l, _ := s.liveTool(ctx, rt, k); l != nil {
				out[k] = l.Server + " " + l.Tool
			}
		}
	}
	writeJSON(w, map[string]any{"Kinds": out})
}

// liveListWait bounds how long GET /api/brain/live waits for brain servers' tool lists.
var liveListWait = 4 * time.Second

// liveNeeds are the placeholders that say which object a live read is
// about. Names repeat across arrays and switches (SG_ORA on 6 arrays), so
// a read without them could show another array's object: it is refused.
var liveNeeds = []string{"array", "switch", "system"}

var rePlaceholder = regexp.MustCompile(`\{([a-z_]+)\}`)

func (s *Server) liveTool(ctx context.Context, rt *brain.Runtime, kind string) (*config.BrainLive, *brain.MCPClient) {
	for _, l := range rt.Config().LiveFor(kind) {
		c, err := rt.Client(l.Server)
		if err != nil {
			continue
		}
		tools, err := c.Tools(ctx)
		if err != nil {
			continue
		}
		for _, t := range tools {
			if t.Name == l.Tool && t.Hidden == "" {
				return &l, c
			}
		}
	}
	return nil, nil
}

// brainLive reads one object live through the brain's servers (POST
// /api/brain/live {Kind, Name, Array, Director, Port, Switch, Interface,
// WWPN}): the raw answer, which server and tool, and when. One call, inside
// the server's budget.
func (s *Server) brainLive(w http.ResponseWriter, r *http.Request) {
	rt := s.brainRuntime()
	if rt == nil || rt.Bundle() == nil {
		writeErr(w, http.StatusNotFound, errors.New("the team brain is not connected"))
		return
	}
	var in map[string]string
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("send {Kind, Name, Array, ...}"))
		return
	}
	l, c := s.liveTool(r.Context(), rt, in["Kind"])
	if l == nil {
		writeErr(w, http.StatusNotFound, fmt.Errorf("no brain server offers a live read for %q", in["Kind"]))
		return
	}
	vals := map[string]string{}
	for k, v := range in {
		vals[strings.ToLower(k)] = strings.TrimSpace(v)
	}
	args := map[string]any{}
	for k, tpl := range l.Args {
		missing := false
		for _, m := range rePlaceholder.FindAllStringSubmatch(tpl, -1) {
			if vals[m[1]] != "" {
				continue
			}
			if slices.Contains(liveNeeds, m[1]) {
				writeErr(w, http.StatusBadRequest, fmt.Errorf("say which %s: names repeat across them, so SANset does not read %s without it", m[1], l.Tool))
				return
			}
			missing = true
		}
		if missing {
			continue // a value the page did not send: leave the argument out
		}
		// One pass: a value that holds "{array}" is kept as typed, never filled in again.
		v := rePlaceholder.ReplaceAllStringFunc(tpl, func(ph string) string { return vals[ph[1:len(ph)-1]] })
		switch v {
		case "true":
			args[k] = true
		case "false":
			args[k] = false
		case "":
		default:
			args[k] = v
		}
	}
	t0 := time.Now()
	text, isErr, err := c.Call(r.Context(), l.Tool, args)
	countCall("brain-live-"+c.Name, l.Tool, err != nil || isErr)
	res := map[string]any{"Server": c.Name, "Tool": l.Tool, "Args": args, "At": time.Now().UTC(), "Ms": time.Since(t0).Milliseconds()}
	if err != nil {
		res["Error"] = err.Error()
	} else if isErr {
		res["Error"] = clipText(text, 2000)
	} else {
		res["Text"] = text
	}
	writeJSON(w, res)
}

// originOf is scheme://host[:port] of an address, "" when it has none.
func originOf(s string) string {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Scheme + "://" + u.Host)
}

// sameURLOrigin says whether two addresses have the same scheme, host and port.
func sameURLOrigin(a, b string) bool {
	return originOf(a) != "" && originOf(a) == originOf(b)
}
