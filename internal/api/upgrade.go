package api

// Upgrades from Settings > System (docs/upgrades.md). The api pod stays
// unprivileged: it reads the status ConfigMap the node agents write and
// forwards an uploaded file, streamed, to the upgrade agent on its own node
// (HTTPS on port 9440, verified against the cluster CA, bearer token). The agent checks the signature itself.

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

// maxUpgradeBytes is the largest upgrade file the api forwards.
const maxUpgradeBytes = 8 << 30

// upgradeStatus is status.json as the agents write it (docs/upgrades.md,
// "Status JSON"). internal/upgrade has its own copy; times stay strings
// because the agents write "" for a time not reached yet.
type upgradeStatus struct {
	Installed string        `json:"installed"`
	Previous  string        `json:"previous"`
	State     string        `json:"state"` // idle | running | done | failed | rolled_back
	Target    string        `json:"target"`
	By        string        `json:"by"`
	Leader    string        `json:"leader"`
	Started   string        `json:"started"`
	Finished  string        `json:"finished"`
	Steps     []upgradeStep `json:"steps"`
	Nodes     []upgradeNode `json:"nodes"`
	Error     string        `json:"error"`
	History   []upgradeRun  `json:"history"`
}

type upgradeStep struct {
	Name     string `json:"name"`  // verify, preflight, stage, backup, k3s, apply, health
	State    string `json:"state"` // pending | running | done | failed | skipped
	Detail   string `json:"detail"`
	Started  string `json:"started"`
	Finished string `json:"finished"`
}

type upgradeNode struct {
	Name   string   `json:"name"`
	Agent  string   `json:"agent"`
	K3s    string   `json:"k3s"`
	Staged []string `json:"staged"`
	Seen   string   `json:"seen"`
}

type upgradeRun struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Result string `json:"result"`
	At     string `json:"at"`
	By     string `json:"by"`
}

// UpgradeConf connects the api to the upgrade agent on its node.
type UpgradeConf struct {
	Enabled bool
	Off     string // why upgrades are off here, for the screen
	Demo    bool   // made-up upgrades (browser and local demo)
	// Agent is the base URL of this node's agent, e.g. https://10.0.0.7:9440.
	Agent func() (string, error)
	// Token is the agent's bearer token, read on each call.
	Token func() (string, error)
	// Status reads status.json from the status ConfigMap; nil asks the agent.
	Status func(ctx context.Context) ([]byte, error)
	// Client talks to the agent; nil is a client with no proxy and no
	// overall timeout (an 8 GiB upload takes minutes) that trusts CAFile.
	Client *http.Client
	// CAFile holds the CA the agents' certificates are issued by (the
	// chart mounts kube-root-ca.crt, which k3s fills with its server CA).
	CAFile string

	demoOnce  sync.Once
	demo      *fakeUpgrade
	demoMu    sync.Mutex
	demoParts map[string]int64 // demo: bytes held per upload in parts
	now       func() time.Time // demo clock; nil is time.Now
}

// NewUpgradeConf builds the connection from api.upgrade. A status ConfigMap
// outside Kubernetes turns upgrades off (with the reason), not the api.
func NewUpgradeConf(c config.Upgrade) *UpgradeConf {
	c = c.WithDefaults()
	if c.Demo {
		return &UpgradeConf{Enabled: true, Demo: true}
	}
	if !c.Enabled {
		return &UpgradeConf{Off: "Upgrades from this screen are off (api.upgrade.enabled in the Helm values)."}
	}
	u := &UpgradeConf{Enabled: true, CAFile: c.CAFile,
		Agent: func() (string, error) {
			host := os.Getenv(c.HostIPEnv)
			if host == "" {
				return "", fmt.Errorf("%s is not set, so the api does not know its node's address", c.HostIPEnv)
			}
			return "https://" + net.JoinHostPort(host, strconv.Itoa(c.AgentPort)), nil
		},
		Token: func() (string, error) {
			b, err := os.ReadFile(c.TokenFile)
			if err != nil {
				return "", fmt.Errorf("upgrade token: %w", err)
			}
			t := strings.TrimSpace(string(b))
			if t == "" {
				return "", fmt.Errorf("upgrade token: %s is empty", c.TokenFile)
			}
			return t, nil
		},
	}
	if c.StatusConfigMap != "" {
		cm, err := InClusterConfigMap(c.Namespace, c.StatusConfigMap, "status.json")
		if err != nil {
			return &UpgradeConf{Off: "Upgrades need Kubernetes: " + err.Error()}
		}
		u.Status = func(ctx context.Context) ([]byte, error) {
			b, _, err := cm.Read(ctx)
			return b, err
		}
	}
	return u
}

// client talks to the agent over HTTPS, trusting only CAFile (the
// cluster CA the agents' certificates come from); read on each call, so a
// rotated CA needs no restart. Never an unverified connection.
func (u *UpgradeConf) client() (*http.Client, error) {
	if u.Client != nil {
		return u.Client, nil
	}
	b, err := os.ReadFile(u.CAFile)
	if err != nil {
		return nil, fmt.Errorf("upgrade agent CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(b) {
		return nil, fmt.Errorf("upgrade agent CA: no certificate in %s", u.CAFile)
	}
	// A dial timeout: a port that firewalld drops fails in 15 s with a reason
	// instead of holding the upload until the kernel gives up.
	return &http.Client{Transport: &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig:     &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 30 * time.Minute, IdleConnTimeout: time.Minute}}, nil
}

// errPlainAgent: the node's agent is one from before TLS (it is replaced
// at its next restart after the upgrade that brought this api).
var errPlainAgent = errors.New("the upgrade agent on this node is an older one that speaks plain HTTP. " +
	"Restart it once on each node (sudo systemctl restart sanset-upgrade-agent, or sudo ./install.sh agent " +
	"from the new bundle); until then use sudo sanset-upgrade on the node (docs/upgrades.md, Agent security)")

func (u *UpgradeConf) do(req *http.Request) (*http.Response, error) {
	c, err := u.client()
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	if err != nil && strings.Contains(err.Error(), "server gave HTTP response to HTTPS client") {
		return nil, errPlainAgent
	}
	return resp, err
}

func (u *UpgradeConf) fake() *fakeUpgrade {
	u.demoOnce.Do(func() {
		now := u.now
		if now == nil {
			now = time.Now
		}
		u.demo = newFakeUpgrade(now)
	})
	return u.demo
}

// agentRequest builds a call to this node's agent with the token.
func (u *UpgradeConf) agentRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	base, err := u.Agent()
	if err != nil {
		return nil, err
	}
	tok, err := u.Token()
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")
	return req, nil
}

func (u *UpgradeConf) read(ctx context.Context) (upgradeStatus, error) {
	var st upgradeStatus
	if u.Demo {
		return u.fake().status(), nil
	}
	var b []byte
	if u.Status != nil {
		var err error
		if b, err = u.Status(ctx); err != nil {
			return st, err
		}
	} else {
		req, err := u.agentRequest(ctx, http.MethodGet, "/v1/status", nil)
		if err != nil {
			return st, err
		}
		resp, err := u.do(req)
		if err != nil {
			return st, fmt.Errorf("the upgrade agent on this node does not answer: %w", err)
		}
		defer resp.Body.Close()
		b, _ = io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if resp.StatusCode/100 != 2 {
			return st, errors.New(agentMessage(b, resp.Status))
		}
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return st, nil // no upgrade yet
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return st, fmt.Errorf("upgrade status: %w", err)
	}
	return st, nil
}

// upgradeConf is s.Upgrade, or one built from config.yaml's api.upgrade
// (read through the Settings screen's Base), or the demo's.
func (s *Server) upgradeConf() *UpgradeConf {
	if s.Upgrade != nil {
		return s.Upgrade
	}
	s.upgradeMu.Lock()
	defer s.upgradeMu.Unlock()
	var uc config.Upgrade
	if s.Settings != nil && s.Settings.Demo {
		uc.Demo = true
	} else if s.Settings != nil && s.Settings.Base != nil {
		if b, err := s.Settings.Base(); err == nil {
			uc = b.API.Upgrade
		}
	}
	uc = uc.WithDefaults()
	if s.upgradeAuto == nil || uc != s.upgradeFrom {
		s.upgradeAuto, s.upgradeFrom = NewUpgradeConf(uc), uc
	}
	return s.upgradeAuto
}

// version is this binary's version.
func (s *Server) version() string { return firstNonEmpty(s.Version, "dev") }

// versionInfo: this binary and the topology schema it reads; snapshot_schema
// is the loaded snapshot's (0: none loaded yet). A snapshot only loads when
// its schema matches, so the two differ only before the first load.
func (s *Server) versionInfo() map[string]any {
	out := map[string]any{"version": s.version(), "topology_schema": topology.SchemaVersion, "snapshot_schema": 0}
	if s.Snaps != nil {
		if _, err := s.Snaps.Get(); err == nil {
			out["snapshot_schema"] = topology.SchemaVersion
		}
	}
	return out
}

func (s *Server) canUpgrade(r *http.Request, u *UpgradeConf) (bool, string, string) {
	if !u.Enabled {
		return false, firstNonEmpty(u.Off, "Upgrades from this screen are off here."), "anonymous"
	}
	if s.Settings == nil {
		return false, "The Settings screen is off in this build.", "anonymous"
	}
	can, why, user := s.canEditSettings(r)
	if !can {
		why = strings.Replace(why, "change settings", "upgrade or roll back", 1)
	}
	return can, why, user
}

type upgradeResp struct {
	upgradeStatus
	Enabled    bool   `json:"enabled"`
	Demo       bool   `json:"demo,omitempty"`
	Version    string `json:"version"` // this api pod's binary
	CanUpgrade bool   `json:"can_upgrade"`
	Why        string `json:"why,omitempty"`
	ReadError  string `json:"read_error,omitempty"` // the status could not be read
}

func (s *Server) getUpgrade(w http.ResponseWriter, r *http.Request) {
	u := s.upgradeConf()
	can, why, _ := s.canUpgrade(r, u)
	out := upgradeResp{Enabled: u.Enabled, Demo: u.Demo, Version: s.version(), CanUpgrade: can, Why: why}
	if u.Enabled {
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		st, err := u.read(ctx)
		if err != nil {
			out.ReadError = err.Error()
		}
		out.upgradeStatus = st
	}
	if out.Installed == "" {
		out.Installed = s.version()
	}
	if out.State == "" {
		out.State = "idle"
	}
	if out.Steps == nil {
		out.Steps = []upgradeStep{}
	}
	if out.Nodes == nil {
		out.Nodes = []upgradeNode{}
	}
	if out.History == nil {
		out.History = []upgradeRun{}
	}
	writeJSON(w, out)
}

// postUpgrade streams the uploaded file to the agent on this node.
func (s *Server) postUpgrade(w http.ResponseWriter, r *http.Request) {
	u := s.upgradeConf()
	if !u.Enabled {
		writeErr(w, http.StatusNotFound, errors.New(firstNonEmpty(u.Off, "Upgrades from this screen are off here.")))
		return
	}
	can, why, user := s.canUpgrade(r, u)
	if !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return
	}
	sample := r.URL.Query().Get("sample") == "1"
	// A form on another site cannot send this type without asking first (CORS),
	// as the JSON-only settings saves.
	if !sample && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/octet-stream") {
		writeErr(w, http.StatusUnsupportedMediaType, errors.New("send the file as application/octet-stream"))
		return
	}
	if r.ContentLength > maxUpgradeBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, errors.New("the file is larger than 8 GiB"))
		return
	}
	body := &countReader{r: http.MaxBytesReader(w, r.Body, maxUpgradeBytes)}
	if u.Demo {
		if !sample {
			if _, err := io.Copy(io.Discard, body); err != nil {
				writeErr(w, http.StatusBadRequest, fmt.Errorf("upload: %w", err))
				return
			}
		}
		if err := u.fake().upload(r.URL.Query().Get("name"), user); err != nil {
			writeErr(w, err.code, err.err)
			return
		}
		slog.Info("upgrade file uploaded (demo)", "user", user, "bytes", body.n.Load(), "sample", sample)
		writeJSON(w, u.fake().status())
		return
	}
	if sample {
		writeErr(w, http.StatusBadRequest, errors.New("a sample upgrade is only in the demo"))
		return
	}
	if r.ContentLength == 0 {
		writeErr(w, http.StatusBadRequest, errors.New("the file is empty"))
		return
	}
	req, err := u.agentRequest(r.Context(), http.MethodPost, "/v1/upload?by="+url.QueryEscape(user), body)
	if err != nil {
		slog.Error("upgrade upload", "user", user, "err", err)
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	req.ContentLength = r.ContentLength // -1 (unknown) is sent chunked
	req.Header.Set("Content-Type", "application/octet-stream")
	slog.Info("upgrade file upload started", "user", user, "bytes", r.ContentLength)
	resp, err := u.do(req)
	sent := body.stop()
	if err != nil {
		slog.Error("upgrade upload failed", "user", user, "sent", sent, "err", err)
		writeErr(w, http.StatusBadGateway, fmt.Errorf("the upgrade agent on this node did not take the file: %w", err))
		return
	}
	defer resp.Body.Close()
	slog.Info("upgrade file uploaded", "user", user, "bytes", sent, "agent_status", resp.StatusCode)
	relayAgent(w, resp)
}

// checkUpgrade says, before the file is sent, whether an upload of size
// bytes would be taken (GET /api/system/upgrade/check?size=N). A refused
// upload is answered while the browser is still sending, so the browser
// sees only a dropped connection; the UI asks here first, and again after a
// dropped upload, to show the reason. An agent from before this check (404)
// is not asked.
func (s *Server) checkUpgrade(w http.ResponseWriter, r *http.Request) {
	u := s.upgradeConf()
	if !u.Enabled {
		writeErr(w, http.StatusNotFound, errors.New(firstNonEmpty(u.Off, "Upgrades from this screen are off here.")))
		return
	}
	if can, why, _ := s.canUpgrade(r, u); !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return
	}
	size, _ := strconv.ParseInt(r.URL.Query().Get("size"), 10, 64)
	if size > maxUpgradeBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, errors.New("the file is larger than 8 GiB"))
		return
	}
	if u.Demo {
		writeJSON(w, map[string]any{"ok": true})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	req, err := u.agentRequest(ctx, http.MethodGet, "/v1/upload/check?size="+strconv.FormatInt(size, 10), nil)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	resp, err := u.do(req)
	if err != nil {
		writeErr(w, http.StatusBadGateway, fmt.Errorf("the upgrade agent on this node does not answer: %w", err))
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		writeJSON(w, map[string]any{"ok": true, "unchecked": true}) // an older agent
		return
	}
	relayAgent(w, resp)
}

// upgradeParts passes an upload in parts on to this node's agent (see
// internal/upgrade, "upload in parts"): GET the size held, PUT a part at an
// offset, POST finish. Each part is a short request the UI tries again on its
// own, so a drop costs one part, not the whole file. The api Service keeps a
// browser on one pod (sessionAffinity), so all parts reach one agent; if the
// pod changes, the new agent says it holds less and the UI goes on from there.
// An agent from before parts answers 404 and the UI sends the file whole.
func (s *Server) upgradeParts(w http.ResponseWriter, r *http.Request) {
	u := s.upgradeConf()
	if !u.Enabled {
		writeErr(w, http.StatusNotFound, errors.New(firstNonEmpty(u.Off, "Upgrades from this screen are off here.")))
		return
	}
	can, why, user := s.canUpgrade(r, u)
	if !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return
	}
	id := r.PathValue("id")
	if !uploadID.MatchString(id) {
		writeErr(w, http.StatusBadRequest, errors.New("bad upload id"))
		return
	}
	finish := strings.HasSuffix(r.URL.Path, "/finish")
	q := r.URL.Query()
	if r.Method == http.MethodPut && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/octet-stream") {
		writeErr(w, http.StatusUnsupportedMediaType, errors.New("send the part as application/octet-stream"))
		return
	}
	if u.Demo {
		s.demoParts(w, r, u, id, finish, user)
		return
	}
	path := "/v1/upload/parts/" + id
	var body io.Reader
	switch {
	case finish:
		path += "/finish?" + url.Values{"size": {q.Get("size")}, "by": {user}}.Encode()
		slog.Info("upgrade file upload in parts finished", "user", user, "bytes", q.Get("size"), "name", q.Get("name"))
	case r.Method == http.MethodPut:
		path += "?offset=" + url.QueryEscape(q.Get("offset"))
		body = r.Body
	}
	ctx := r.Context()
	if !finish { // finish waits for the file check, as the whole upload does
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
	}
	req, err := u.agentRequest(ctx, r.Method, path, body)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	if body != nil {
		req.ContentLength = r.ContentLength
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	resp, err := u.do(req)
	if err != nil {
		writeErr(w, http.StatusBadGateway, fmt.Errorf("the upgrade agent on this node did not answer: %w", err))
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusConflict {
		// The size held goes back with the reason, so the UI can go on.
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		var m struct {
			Size *int64 `json:"size"`
		}
		if json.Unmarshal(b, &m) == nil && m.Size != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(map[string]any{"Error": agentMessage(b, resp.Status), "size": *m.Size})
			return
		}
		writeErr(w, http.StatusConflict, errors.New(agentMessage(b, resp.Status)))
		return
	}
	relayAgent(w, resp)
}

var uploadID = regexp.MustCompile(`^[a-f0-9]{16,64}$`)

// demoParts: an upload in parts in the demo; only the sizes are kept.
func (s *Server) demoParts(w http.ResponseWriter, r *http.Request, u *UpgradeConf, id string, finish bool, user string) {
	u.demoMu.Lock()
	if u.demoParts == nil {
		u.demoParts = map[string]int64{}
	}
	have := u.demoParts[id]
	u.demoMu.Unlock()
	q := r.URL.Query()
	switch {
	case finish:
		if size, _ := strconv.ParseInt(q.Get("size"), 10, 64); size != have || have == 0 {
			writeErr(w, http.StatusConflict, fmt.Errorf("this node holds %d bytes of the file, not %d", have, size))
			return
		}
		u.demoMu.Lock()
		delete(u.demoParts, id)
		u.demoMu.Unlock()
		if err := u.fake().upload(q.Get("name"), user); err != nil {
			writeErr(w, err.code, err.err)
			return
		}
		writeJSON(w, u.fake().status())
	case r.Method == http.MethodPut:
		if off, _ := strconv.ParseInt(q.Get("offset"), 10, 64); off != have {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(map[string]any{"Error": "offset", "size": have})
			return
		}
		n, err := io.Copy(io.Discard, http.MaxBytesReader(w, r.Body, 64<<20))
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		u.demoMu.Lock()
		u.demoParts[id] = have + n
		u.demoMu.Unlock()
		writeJSON(w, map[string]int64{"size": have + n})
	default:
		writeJSON(w, map[string]int64{"size": have})
	}
}

// postRollback asks the agent to go back to the previous version.
func (s *Server) postRollback(w http.ResponseWriter, r *http.Request) {
	u := s.upgradeConf()
	if !u.Enabled {
		writeErr(w, http.StatusNotFound, errors.New(firstNonEmpty(u.Off, "Upgrades from this screen are off here.")))
		return
	}
	can, why, user := s.canUpgrade(r, u)
	if !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return
	}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		writeErr(w, http.StatusUnsupportedMediaType, errors.New("send JSON"))
		return
	}
	if u.Demo {
		if err := u.fake().rollback(user); err != nil {
			writeErr(w, err.code, err.err)
			return
		}
		slog.Info("upgrade rollback asked (demo)", "user", user)
		writeJSON(w, u.fake().status())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	req, err := u.agentRequest(ctx, http.MethodPost, "/v1/rollback?by="+url.QueryEscape(user), nil)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	resp, err := u.do(req)
	if err != nil {
		slog.Error("upgrade rollback failed", "user", user, "err", err)
		writeErr(w, http.StatusBadGateway, fmt.Errorf("the upgrade agent on this node does not answer: %w", err))
		return
	}
	defer resp.Body.Close()
	slog.Info("upgrade rollback asked", "user", user, "agent_status", resp.StatusCode)
	relayAgent(w, resp)
}

// relayAgent passes the agent's answer on: its status code, and its error as
// the api's own {"Error": ...}.
func relayAgent(w http.ResponseWriter, resp *http.Response) {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 == 2 {
		if !json.Valid(b) {
			b = []byte("{}")
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(resp.StatusCode)
		w.Write(b)
		return
	}
	writeErr(w, resp.StatusCode, errors.New(agentMessage(b, resp.Status)))
}

// agentMessage is the reason in an agent's error answer.
func agentMessage(b []byte, status string) string {
	var m map[string]any
	if json.Unmarshal(b, &m) == nil {
		for _, k := range []string{"error", "Error", "message"} {
			if v, ok := m[k].(string); ok && v != "" {
				return v
			}
		}
	}
	if t := strings.TrimSpace(string(b)); t != "" && len(t) < 500 && !strings.HasPrefix(t, "{") {
		return t
	}
	return "upgrade agent: " + status
}

// countReader counts what the agent read. The client's transport may still
// be reading it after Do returns (the agent answered early, e.g. 400), so
// the count is atomic and stop ends further reads.
type countReader struct {
	r       io.Reader
	n       atomic.Int64
	stopped atomic.Bool
}

func (c *countReader) Read(p []byte) (int, error) {
	if c.stopped.Load() {
		return 0, io.EOF
	}
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

func (c *countReader) stop() int64 { c.stopped.Store(true); return c.n.Load() }

func (s *Server) upgradeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/version", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, s.versionInfo()) })
	mux.HandleFunc("GET /api/system/upgrade", s.getUpgrade)
	mux.HandleFunc("POST /api/system/upgrade", s.postUpgrade)
	mux.HandleFunc("GET /api/system/upgrade/check", s.checkUpgrade)
	mux.HandleFunc("GET /api/system/upgrade/parts/{id}", s.upgradeParts)
	mux.HandleFunc("PUT /api/system/upgrade/parts/{id}", s.upgradeParts)
	mux.HandleFunc("POST /api/system/upgrade/parts/{id}/finish", s.upgradeParts)
	mux.HandleFunc("POST /api/system/upgrade/rollback", s.postRollback)
	mux.HandleFunc("GET /api/system/backups", s.getBackups) // settings backups (upgrade_backups.go)
	mux.HandleFunc("POST /api/system/backups/{id}/restore", s.postRestore)
	mux.HandleFunc("GET /api/system/health", s.getSelfHealth) // own health strip (selfhealth.go)
}
