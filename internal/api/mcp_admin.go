package api

// Settings > MCP server (docs/mcp-plugin.md): turn /mcp on or off, make and
// revoke client tokens, list what the server gives, and download the Claude
// Code plugin with this site's URL (and a new token) filled in.
//
// Tokens are shown once. Only their SHA-256 is kept, in the Secret
// <release>-mcp (key clients.json) through the Kubernetes API, or a file in
// one-process mode. Tokens are never logged; the audit names the client.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/mcpplugin"
)

// MCPClient is one token's record. The token itself is never kept.
type MCPClient struct {
	Name    string    `json:"name"`
	Hash    string    `json:"hash"` // hex SHA-256 of the token
	Hint    string    `json:"hint"` // its last 4 characters
	Created time.Time `json:"created"`
	By      string    `json:"by"`
	Expires time.Time `json:"expires,omitzero"`
}

// MCPState is what Settings > MCP saves.
type MCPState struct {
	On      *bool       `json:"on,omitempty"` // nil: on when api.mcp.tokens_file is set (how it was before)
	Clients []MCPClient `json:"clients"`
}

// MCPStore keeps the state where every api replica reads it.
type MCPStore interface {
	Load(ctx context.Context) (MCPState, error)
	Save(ctx context.Context, st MCPState) error
	Where() string
}

// MemMCPStore keeps it in memory (the browser demo, tests).
type MemMCPStore struct {
	mu sync.Mutex
	st MCPState
}

func (m *MemMCPStore) Where() string { return "memory (demo)" }
func (m *MemMCPStore) Load(context.Context) (MCPState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.st
	st.Clients = slices.Clone(st.Clients)
	return st, nil
}
func (m *MemMCPStore) Save(_ context.Context, st MCPState) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.st = st
	return nil
}

// FileMCPStore keeps it in a file (one process, dev).
type FileMCPStore struct{ Path string }

func (f *FileMCPStore) Where() string { return "file " + f.Path }
func (f *FileMCPStore) Load(context.Context) (MCPState, error) {
	var st MCPState
	b, err := os.ReadFile(f.Path)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	return st, json.Unmarshal(b, &st)
}
func (f *FileMCPStore) Save(_ context.Context, st MCPState) error {
	if err := os.MkdirAll(filepath.Dir(f.Path), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(st, "", "  ")
	tmp := f.Path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, f.Path)
}

// SecretMCPStore keeps it in key clients.json of one Secret (the api's
// Role may get and update that Secret only).
type SecretMCPStore struct{ cm *ConfigMapStore }

const mcpSecretKey = "clients.json"

// InClusterMCPSecret builds the store for Secret name in the pod's namespace.
func InClusterMCPSecret(namespace, name string) (*SecretMCPStore, error) {
	cm, err := InClusterConfigMap(namespace, name, mcpSecretKey)
	if err != nil {
		return nil, err
	}
	return &SecretMCPStore{cm: cm}, nil
}

func (s *SecretMCPStore) Where() string { return "Secret " + s.cm.Namespace + "/" + s.cm.Name }

func (s *SecretMCPStore) do(ctx context.Context, method string, body []byte) (map[string]any, error) {
	u := s.cm.APIServer + "/api/v1/namespaces/" + s.cm.Namespace + "/secrets/" + s.cm.Name
	tok, err := s.cm.Token()
	if err != nil {
		return nil, err
	}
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
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("secret %s: %s", s.cm.Name, resp.Status) // the body may echo the Secret: never logged
	}
	var m map[string]any
	return m, json.Unmarshal(b, &m)
}

func (s *SecretMCPStore) Load(ctx context.Context) (MCPState, error) {
	var st MCPState
	sec, err := s.do(ctx, http.MethodGet, nil)
	if err != nil {
		return st, err
	}
	data, _ := sec["data"].(map[string]any)
	enc, _ := data[mcpSecretKey].(string)
	if enc == "" {
		return st, nil
	}
	b, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return st, err
	}
	return st, json.Unmarshal(b, &st)
}

func (s *SecretMCPStore) Save(ctx context.Context, st MCPState) error {
	sec, err := s.do(ctx, http.MethodGet, nil)
	if err != nil {
		return err
	}
	data, _ := sec["data"].(map[string]any)
	if data == nil {
		data = map[string]any{}
	}
	b, _ := json.Marshal(st)
	data[mcpSecretKey] = base64.StdEncoding.EncodeToString(b)
	sec["data"] = data
	delete(sec, "stringData")
	body, _ := json.Marshal(sec)
	_, err = s.do(ctx, http.MethodPut, body) // resourceVersion kept: a concurrent edit fails with 409, not lost
	return err
}

// mcpState reads the saved state, cached 30 s (every replica sees a change
// within 30 s; the replica that saved it at once).
func (c *MCPConfig) mcpState(ctx context.Context) MCPState {
	if c.Store == nil {
		return MCPState{}
	}
	c.mu.Lock()
	fresh := c.stRead.After(time.Now().Add(-30 * time.Second))
	st := c.st
	c.mu.Unlock()
	if fresh {
		return st
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	got, err := c.Store.Load(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		slog.Error("mcp clients", "where", c.Store.Where(), "err", err) // keep the last good state
	} else {
		c.st = got
	}
	c.stRead = time.Now()
	return c.st
}

func (c *MCPConfig) setState(st MCPState) {
	c.mu.Lock()
	c.st, c.stRead = st, time.Now()
	c.mu.Unlock()
}

// enabled says whether /mcp answers.
func (c *MCPConfig) enabled(st MCPState) bool {
	if c.Open {
		return true
	}
	if st.On != nil {
		return *st.On
	}
	return c.TokensFile != ""
}

// stateClient finds the Settings client whose token this is.
func stateClient(st MCPState, tok string, now time.Time) (string, bool) {
	sum := sha256.Sum256([]byte(tok))
	h := hex.EncodeToString(sum[:])
	for _, cl := range st.Clients {
		if subtle.ConstantTimeCompare([]byte(cl.Hash), []byte(h)) == 1 {
			if !cl.Expires.IsZero() && now.After(cl.Expires) {
				return "", false
			}
			return cl.Name, true
		}
	}
	return "", false
}

var mcpNameRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,40}$`)

func newMCPToken() string {
	b := make([]byte, 32)
	rand.Read(b)
	return "sanset_mcp_" + base64.RawURLEncoding.EncodeToString(b)
}

// mcpToolGroup puts a tool in a group for Settings > MCP.
func mcpToolGroup(name string) string {
	has := func(p ...string) bool {
		return slices.ContainsFunc(p, func(x string) bool { return strings.Contains(name, x) })
	}
	switch {
	case has("capacity", "reclaim", "idle_storage", "pvc_fullness", "headroom", "netapp_volume_sizes", "decommission", "migration", "recurring"):
		return "Capacity and headroom"
	case has("fabric", "port", "switch", "optics", "drain", "path_latency", "nvme"):
		return "Fabric and paths"
	case has("change", "impact", "failure_pairs", "what_if", "rollouts", "definition"):
		return "Changes and maintenance"
	case has("incident", "investigate", "notes", "triage", "rank_causes", "similar", "make_ticket"):
		return "Incidents and notes"
	case has("vm", "host", "lun", "diagnose", "latency", "hurting", "neighbour", "outlier", "slow", "openshift", "as_of"):
		return "VMs, hosts and LUNs"
	case has("source", "metrics", "query", "settings_backups"):
		return "Sources and metrics"
	case has("search", "estate", "problems", "headline", "brief", "daily", "insights"):
		return "Overview"
	}
	return "Health, risk and vendors"
}

type mcpClientView struct {
	Name, Hint, Created, By, Expires string
	Expired                          bool
	From                             string
}

type mcpView struct {
	On, Managed, CanEdit, Demo bool
	Where, Why, EditWhy        string
	URL, Endpoint              string
	Clients                    []mcpClientView
	Tools                      []map[string]string
	Prompts                    []map[string]string
	Resources                  []map[string]string
	Skills                     []mcpplugin.Skill
	Agents                     []mcpplugin.Agent
}

func (s *Server) mcpAdminRoutes(mux *http.ServeMux) {
	if s.MCP == nil {
		s.MCP = &MCPConfig{} // off, no tokens: the screen still lists what it would give
	}
	mux.HandleFunc("GET /api/mcp", s.getMCP)
	mux.HandleFunc("PUT /api/mcp/on", s.putMCPOn)
	mux.HandleFunc("POST /api/mcp/tokens", s.postMCPToken)
	mux.HandleFunc("DELETE /api/mcp/tokens/{name}", s.deleteMCPToken)
	mux.HandleFunc("POST /api/mcp/plugin", s.postMCPPlugin)
}

// baseURL is how the browser reached SANset (behind the ingress too).
func baseURL(r *http.Request) string {
	proto := "http"
	if r.TLS != nil {
		proto = "https"
	}
	if p := r.Header.Get("X-Forwarded-Proto"); p == "https" || p == "http" {
		proto = p
	}
	host := r.Host
	if h := r.Header.Get("X-Forwarded-Host"); h != "" && !strings.ContainsAny(h, " ,/") {
		host = h
	}
	return proto + "://" + host
}

func (s *Server) mcpView(r *http.Request) mcpView {
	c := s.MCP
	st := c.mcpState(r.Context())
	v := mcpView{On: c.enabled(st), Managed: c.Store != nil, URL: baseURL(r)}
	v.Endpoint = mcpplugin.MCPURL(v.URL)
	if c.Store != nil {
		v.Where = c.Store.Where()
	} else {
		v.Why = "Tokens are set outside SANset here (api.mcp.tokens_file). Install with the Helm chart to make them on this screen."
	}
	if s.Settings != nil {
		v.Demo = s.Settings.Demo
		v.CanEdit, v.EditWhy, _ = s.canEditSettings(r)
	} else {
		v.EditWhy = "The Settings screen is off."
	}
	if c.Store == nil && v.CanEdit {
		v.CanEdit, v.EditWhy = false, v.Why
	}
	now := time.Now()
	for _, cl := range st.Clients {
		cv := mcpClientView{Name: cl.Name, Hint: cl.Hint, Created: cl.Created.UTC().Format(time.RFC3339), By: cl.By, From: "settings"}
		if !cl.Expires.IsZero() {
			cv.Expires = cl.Expires.UTC().Format(time.RFC3339)
			cv.Expired = now.After(cl.Expires)
		}
		v.Clients = append(v.Clients, cv)
	}
	if c.TokensFile != "" {
		if m, err := readTokens(c.TokensFile); err == nil {
			names := make([]string, 0, len(m))
			for _, n := range m {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, n := range names {
				v.Clients = append(v.Clients, mcpClientView{Name: n, From: "file"})
			}
		}
	}
	for _, t := range toolList {
		v.Tools = append(v.Tools, map[string]string{"Name": t.Name, "Title": t.Title, "Description": t.Description, "Group": mcpToolGroup(t.Name)})
	}
	for _, r := range recipeList {
		v.Prompts = append(v.Prompts, map[string]string{"Name": r.Name, "Title": r.Title, "Description": r.Description})
	}
	for _, x := range mcpResourceList {
		v.Resources = append(v.Resources, map[string]string{"URI": x.URI, "Title": x.Title, "Description": x.Description})
	}
	v.Skills, v.Agents = mcpplugin.Skills(), mcpplugin.Agents()
	return v
}

func (s *Server) getMCP(w http.ResponseWriter, r *http.Request) {
	if s.MCP == nil {
		writeErr(w, http.StatusNotFound, errors.New("the MCP server is not built into this SANset"))
		return
	}
	writeJSON(w, s.mcpView(r))
}

// mcpEdit checks the caller may change MCP settings and returns the user.
func (s *Server) mcpEdit(w http.ResponseWriter, r *http.Request) (string, bool) {
	if s.MCP == nil || s.Settings == nil {
		writeErr(w, http.StatusNotFound, errors.New("the Settings screen is off"))
		return "", false
	}
	can, why, user := s.canEditSettings(r)
	if !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return "", false
	}
	if s.MCP.Store == nil {
		writeErr(w, http.StatusBadRequest, errors.New("tokens are set outside SANset here (api.mcp.tokens_file)"))
		return "", false
	}
	return user, true
}

// mcpUpdate loads the saved state fresh, changes it and saves it.
func (s *Server) mcpUpdate(ctx context.Context, change func(*MCPState) error) error {
	c := s.MCP
	c.edit.Lock()
	defer c.edit.Unlock()
	st, err := c.Store.Load(ctx)
	if err != nil {
		return fmt.Errorf("could not read the MCP clients: %w", err)
	}
	if err := change(&st); err != nil {
		return err
	}
	if err := c.Store.Save(ctx, st); err != nil {
		return fmt.Errorf("could not save: %w", err)
	}
	c.setState(st)
	return nil
}

func (s *Server) putMCPOn(w http.ResponseWriter, r *http.Request) {
	user, ok := s.mcpEdit(w, r)
	if !ok {
		return
	}
	var in struct{ On bool }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("send {On}"))
		return
	}
	if err := s.mcpUpdate(r.Context(), func(st *MCPState) error { st.On = &in.On; return nil }); err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	what := "MCP server turned off"
	if in.On {
		what = "MCP server turned on"
	}
	slog.Info(what, "user", user)
	s.noteHistory(r.Context(), user, what)
	writeJSON(w, s.mcpView(r))
}

func (s *Server) postMCPToken(w http.ResponseWriter, r *http.Request) {
	user, ok := s.mcpEdit(w, r)
	if !ok {
		return
	}
	var in struct {
		Name string
		Days int
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("send {Name, Days}"))
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if !mcpNameRE.MatchString(in.Name) {
		writeErr(w, http.StatusBadRequest, errors.New("name: 1-40 letters, digits, '.', '_' or '-'"))
		return
	}
	if in.Days < 0 || in.Days > 3650 {
		writeErr(w, http.StatusBadRequest, errors.New("days: 0 (never) to 3650"))
		return
	}
	tok := newMCPToken()
	sum := sha256.Sum256([]byte(tok))
	cl := MCPClient{Name: in.Name, Hash: hex.EncodeToString(sum[:]), Hint: tok[len(tok)-4:], Created: time.Now().UTC(), By: user}
	if in.Days > 0 {
		cl.Expires = cl.Created.AddDate(0, 0, in.Days)
	}
	err := s.mcpUpdate(r.Context(), func(st *MCPState) error {
		if slices.ContainsFunc(st.Clients, func(x MCPClient) bool { return strings.EqualFold(x.Name, in.Name) }) {
			return fmt.Errorf("a client named %q exists: revoke it first or pick another name", in.Name)
		}
		if len(st.Clients) >= 100 {
			return errors.New("100 clients at most: revoke unused ones")
		}
		st.Clients = append(st.Clients, cl)
		return nil
	})
	if err != nil {
		code := http.StatusBadGateway
		if strings.Contains(err.Error(), "exists") || strings.Contains(err.Error(), "at most") {
			code = http.StatusConflict
		}
		writeErr(w, code, err)
		return
	}
	slog.Info("mcp token created", "user", user, "client", in.Name, "days", in.Days) // never the token
	s.noteHistory(r.Context(), user, "MCP: token created for "+in.Name)
	cv := mcpClientView{Name: cl.Name, Hint: cl.Hint, Created: cl.Created.Format(time.RFC3339), By: cl.By, From: "settings"}
	if !cl.Expires.IsZero() {
		cv.Expires = cl.Expires.Format(time.RFC3339)
	}
	note := "Copy it now: SANset keeps only a hash."
	if !s.MCP.enabled(s.MCP.mcpState(r.Context())) {
		note += " The MCP server is off: turn it on to use the token."
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, map[string]any{"Token": tok, "Client": cv, "Note": note})
}

func (s *Server) deleteMCPToken(w http.ResponseWriter, r *http.Request) {
	user, ok := s.mcpEdit(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	err := s.mcpUpdate(r.Context(), func(st *MCPState) error {
		n := len(st.Clients)
		st.Clients = slices.DeleteFunc(st.Clients, func(x MCPClient) bool { return x.Name == name })
		if len(st.Clients) == n {
			return fmt.Errorf("no client named %q", name)
		}
		return nil
	})
	if err != nil {
		code := http.StatusBadGateway
		if strings.HasPrefix(err.Error(), "no client") {
			code = http.StatusNotFound
		}
		writeErr(w, code, err)
		return
	}
	slog.Info("mcp token revoked", "user", user, "client", name)
	s.noteHistory(r.Context(), user, "MCP: token revoked for "+name)
	writeJSON(w, map[string]string{"Note": "Revoked. Every SANset pod refuses it within 30 seconds."})
}

func (s *Server) postMCPPlugin(w http.ResponseWriter, r *http.Request) {
	if s.MCP == nil {
		writeErr(w, http.StatusNotFound, errors.New("the MCP server is not built into this SANset"))
		return
	}
	var in struct{ URL, Token, Client string }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("send {URL, Token, Client}"))
		return
	}
	base := baseURL(r)
	if in.URL != "" {
		u, err := mcpplugin.CheckURL(in.URL)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		base = u
	}
	in.Token = strings.TrimSpace(in.Token)
	if in.Token != "" {
		// Only a token SANset accepts goes into a plugin (and only to its
		// holder: they just typed or received it).
		name, ok := stateClient(s.MCP.mcpState(r.Context()), in.Token, time.Now())
		if !ok {
			writeErr(w, http.StatusBadRequest, errors.New("that token is not a current SANset MCP token"))
			return
		}
		in.Client = name
	}
	o := mcpplugin.Options{URL: base, Token: in.Token, Client: in.Client, Version: s.Version, CA: strings.HasPrefix(base, "https://")}
	for _, t := range toolList {
		o.Tools = append(o.Tools, mcpplugin.Tool{Name: t.Name, Title: t.Title, Description: t.Description})
	}
	for _, rc := range recipeList {
		o.Prompts = append(o.Prompts, mcpplugin.Prompt{Name: rc.Name, Description: rc.Description})
	}
	b, err := mcpplugin.Zip(o)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	slog.Info("mcp plugin downloaded", "client", in.Client, "with_token", in.Token != "")
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="sanset-claude-plugin.zip"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}
