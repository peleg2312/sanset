package upgrade

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/peleg2312/sanset/internal/httpx"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Agent is the per-node upgrade agent (docs/upgrades.md). The agent that
// gets a file leads the upgrade; the others stage files and k3s for it.
type Agent struct {
	Cfg     *AgentConfig
	Exec    Runner
	Version string // this binary's version
	Log     *slog.Logger
	// HTTP calls the other agents. Default: a client with no overall
	// timeout (calls carry their own deadlines).
	HTTP *http.Client

	kube *kube
	ctx  context.Context // the agent's lifetime; runs use it, not the request's

	mu   sync.Mutex
	st   Status
	busy bool // this agent leads a run

	nodeMu  sync.Mutex // one stage, k3s or prune at a time on this node
	writeMu sync.Mutex // status writes in order

	certs   *certSource
	partsMu sync.Mutex // the upload parts in incoming/
	allow   *allowList // nil: everyone (Handler used without Serve, tests)

	tokMu sync.Mutex
	token string
	tokAt time.Time // when token was read
}

// NewAgent makes an agent. cfg gets its defaults filled.
func NewAgent(cfg *AgentConfig, run Runner, version string) *Agent {
	cfg.Defaults()
	if run == nil {
		run = ExecRunner{}
	}
	return &Agent{
		Cfg: cfg, Exec: run, Version: version,
		Log:  slog.Default().With("component", "upgrade-agent", "node", cfg.NodeName),
		HTTP: &http.Client{}, // its transport trusts the agent CA (setupTLS)
		kube: &kube{run: run, k3s: cfg.K3s, ns: cfg.Namespace},
		st:   Status{State: StateIdle},
	}
}

// Run listens on this node's IP and loopback (or Cfg.Listen) and serves
// HTTPS until ctx ends.
func (a *Agent) Run(ctx context.Context) error {
	var lns []net.Listener
	closeAll := func() {
		for _, l := range lns {
			l.Close()
		}
		lns = nil
	}
	for _, addr := range a.listenAddrs(ctx) {
		ln, err := net.Listen("tcp", addr)
		if err == nil {
			lns = append(lns, ln)
			continue
		}
		closeAll()
		if addr == a.Cfg.Listen {
			return err
		}
		// The node IP is not up yet, or moved: all addresses rather than no
		// agent; the allow-list and firewalld still apply.
		a.Log.Warn("cannot listen on the node IP; listening on all addresses", "addr", addr, "err", err)
		ln, err = net.Listen("tcp", fmt.Sprintf(":%d", a.Cfg.Port))
		if err != nil {
			return err
		}
		lns = append(lns, ln)
		break
	}
	return a.ServeAll(ctx, lns...)
}

// Serve serves the agent API over TLS on ln until ctx ends.
func (a *Agent) Serve(ctx context.Context, ln net.Listener) error { return a.ServeAll(ctx, ln) }

// ServeAll serves the agent API over TLS on every listener until ctx ends.
// A run left "running" by this node before a restart is marked failed
// first; it is never retried. It waits for the CA (k3s writes it at its
// first start) before it answers anything.
func (a *Agent) ServeAll(ctx context.Context, lns ...net.Listener) error {
	closeAll := func() {
		for _, ln := range lns {
			ln.Close()
		}
	}
	a.ctx = ctx
	for _, d := range []string{a.releasesDir(), a.incomingDir(), a.backupsDir()} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			closeAll()
			return err
		}
	}
	if err := a.setupTLS(ctx); err != nil {
		closeAll()
		return err
	}
	allow, errs := newAllowList(a.Cfg, a.nodeIPs)
	for _, err := range errs {
		a.Log.Warn("agent config", "err", err)
	}
	a.allow = allow
	uctx, ucancel := context.WithTimeout(ctx, 15*time.Second)
	if err := allow.update(uctx); err != nil {
		a.Log.Warn("cannot list the nodes yet; the other nodes are let in once k3s answers", "err", err)
	}
	ucancel()
	go a.refreshAllow(ctx)
	a.cleanTemp()
	if !a.recover(ctx) {
		go a.recoverLater(ctx)
	}
	srv := &http.Server{Handler: httpx.IdleReads(a.Handler(), 60*time.Second), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second,
		TLSConfig: a.certs.serverTLS(), ErrorLog: slog.NewLogLogger(a.Log.Handler(), slog.LevelDebug)}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	errc := make(chan error, len(lns))
	for _, ln := range lns {
		a.Log.Info("upgrade agent listening (https)", "addr", ln.Addr().String(), "version", a.Version)
		go func(ln net.Listener) { errc <- srv.ServeTLS(ln, "", "") }(ln)
	}
	var first error
	for range lns {
		if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) && first == nil {
			first = err
			srv.Close()
		}
	}
	return first
}

// setupTLS makes the serving certificate (waiting until the CA can be
// read) and the client that calls the other agents with the same CA.
func (a *Agent) setupTLS(ctx context.Context) error {
	a.certs = &certSource{cfg: a.Cfg, sans: a.sans, now: time.Now}
	for warned := false; ; {
		_, err := a.certs.get()
		var pool *x509.CertPool
		if err == nil {
			pool, err = CAPool(a.Cfg.TLSCA)
		}
		if err == nil {
			if a.HTTP == nil {
				a.HTTP = &http.Client{}
			}
			if a.HTTP.Transport == nil {
				a.HTTP.Transport = AgentTransport(pool)
			}
			return nil
		}
		if !warned {
			a.Log.Error("no TLS certificate for the agent yet; waiting (k3s server CA, or tls_cert/tls_key in the agent config)", "err", err)
			warned = true
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Second):
		}
	}
}

// refreshAllow reads the nodes' IPs every minute.
func (a *Agent) refreshAllow(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
		rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		a.allow.update(rctx)
		cancel()
	}
}

func (a *Agent) releasesDir() string { return filepath.Join(a.Cfg.StateDir, "releases") }
func (a *Agent) incomingDir() string { return filepath.Join(a.Cfg.StateDir, "incoming") }
func (a *Agent) backupsDir() string  { return filepath.Join(a.Cfg.StateDir, "backups") }
func (a *Agent) statusFile() string  { return filepath.Join(a.Cfg.StateDir, "status.json") }
func (a *Agent) releaseDir(v string) string {
	return filepath.Join(a.releasesDir(), v)
}

// cleanTemp removes uploads and fetches a crash left half done.
func (a *Agent) cleanTemp() {
	os.RemoveAll(a.incomingDir())
	os.MkdirAll(a.incomingDir(), 0o700)
	ents, _ := os.ReadDir(a.releasesDir())
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".") {
			os.RemoveAll(filepath.Join(a.releasesDir(), e.Name()))
		}
	}
}

func (a *Agent) keys() ([]ed25519.PublicKey, error) {
	b, err := os.ReadFile(a.Cfg.TrustFile)
	if err != nil {
		return nil, fmt.Errorf("trusted keys: %w", err)
	}
	return ParsePublicKeys(b)
}

// Token returns the shared token: the token file, else the Secret.
func (a *Agent) Token(ctx context.Context) (string, error) {
	a.tokMu.Lock()
	defer a.tokMu.Unlock()
	if a.token != "" && time.Since(a.tokAt) < tokenTTL {
		return a.token, nil
	}
	// Read again now and then: a token rotated by deleting the Secret and
	// running helm upgrade must reach the agents without restarting them.
	// While k3s is down (its own upgrade) the last token stays in use.
	rctx := ctx
	if a.token != "" {
		var cancel context.CancelFunc
		rctx, cancel = context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
	}
	t, err := ReadToken(rctx, a.Cfg, a.Exec)
	if err != nil {
		if a.token != "" {
			return a.token, nil
		}
		return "", err
	}
	a.token, a.tokAt = t, time.Now()
	return t, nil
}

// tokenTTL is how long the agent trusts the token it read.
const tokenTTL = time.Minute

// ReadToken reads the agents' token from cfg.TokenFile, or from the Secret
// <release>-upgrade with kubectl when there is no file.
func ReadToken(ctx context.Context, cfg *AgentConfig, run Runner) (string, error) {
	if cfg.TokenFile != "" {
		b, err := os.ReadFile(cfg.TokenFile)
		if err == nil {
			if t := strings.TrimSpace(string(b)); t != "" {
				return t, nil
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	k := &kube{run: run, k3s: cfg.K3s, ns: cfg.Namespace}
	return k.secretKey(ctx, cfg.TokenSecret(), "token")
}

func tokenEqual(a, b string) bool {
	ha, hb := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}

// Handler is the agent API. Callers outside the allow-list are refused;
// every call needs the bearer token.
func (a *Agent) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/upload", a.handleUpload)
	mux.HandleFunc("GET /v1/upload/check", a.handleUploadCheck)
	mux.HandleFunc("GET /v1/upload/parts/{id}", a.handlePartSize)
	mux.HandleFunc("PUT /v1/upload/parts/{id}", a.handlePart)
	mux.HandleFunc("POST /v1/upload/parts/{id}/finish", a.handlePartsFinish)
	mux.HandleFunc("GET /v1/status", a.handleStatus)
	mux.HandleFunc("POST /v1/rollback", a.handleRollback)
	mux.HandleFunc("GET /v1/releases/{version}/{path...}", a.handleReleaseFile)
	mux.HandleFunc("POST /v1/stage", a.handleStage)
	mux.HandleFunc("POST /v1/k3s", a.handleK3s)
	mux.HandleFunc("POST /v1/prune", a.handlePrune)
	mux.HandleFunc("GET /v1/node", a.handleNode)
	mux.HandleFunc("GET /v1/backups", a.handleBackups)
	mux.HandleFunc("POST /v1/backups/{id}/restore", a.handleRestore)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.allow != nil && !a.allow.allowed(r.Context(), r.RemoteAddr) {
			a.Log.Warn("refused a caller outside the allow-list", "remote", r.RemoteAddr, "path", r.URL.Path)
			writeErr(w, http.StatusForbidden, "this address may not call the upgrade agent")
			return
		}
		want, err := a.Token(r.Context())
		if err != nil {
			a.Log.Error("no token", "err", err)
			writeErr(w, http.StatusServiceUnavailable, "agent has no token yet: "+err.Error())
			return
		}
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || !tokenEqual(got, want) {
			writeErr(w, http.StatusUnauthorized, "wrong or missing token")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// --- status ---------------------------------------------------------------

// Status returns the status: this agent's own while it leads, else the
// shared ConfigMap (another node may lead), else the last one known.
func (a *Agent) Status(ctx context.Context) Status {
	a.mu.Lock()
	busy := a.busy
	a.mu.Unlock()
	if !busy {
		if st, err := a.readShared(ctx); err == nil && st != nil {
			a.mu.Lock()
			if !a.busy {
				a.st = *st
			}
			a.mu.Unlock()
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	c := a.st.clone()
	c.normalize()
	return c
}

func (a *Agent) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.Status(r.Context()))
}

// readShared reads the status ConfigMap; nil, nil when there is none yet.
func (a *Agent) readShared(ctx context.Context) (*Status, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	data, err := a.kube.configMap(ctx, a.Cfg.StatusConfigMap())
	if err != nil || data == nil || data["status.json"] == "" {
		return nil, err
	}
	return DecodeStatus([]byte(data["status.json"]))
}

// DecodeStatus reads status.json (the ConfigMap key or an agent answer).
func DecodeStatus(b []byte) (*Status, error) {
	var st Status
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("status.json: %w", err)
	}
	st.normalize()
	return &st, nil
}

func (a *Agent) readLocal() *Status {
	b, err := os.ReadFile(a.statusFile())
	if err != nil {
		return nil
	}
	st, err := DecodeStatus(b)
	if err != nil {
		return nil
	}
	return st
}

// update changes the in-memory status and writes it out (local file and
// ConfigMap). A ConfigMap write that fails (k3s restarting) is logged;
// the next update writes it again.
func (a *Agent) update(f func(*Status)) { a.updateIdle(f, false) }

// updateIdle is update that can also end the run in the same step, so no
// caller sees a finished status while the agent still counts as busy.
// Writes go out in the order the changes were made.
func (a *Agent) updateIdle(f func(*Status), idle bool) {
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	a.mu.Lock()
	f(&a.st)
	a.st.normalize()
	snap := a.st.clone()
	if idle {
		a.busy = false
	}
	a.mu.Unlock()
	a.save(snap)
}

// save writes the status out; the caller holds writeMu.
func (a *Agent) save(st Status) {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	if err := writeFileAtomic(a.statusFile(), b, 0o600); err != nil {
		a.Log.Warn("status file", "err", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := a.kube.applyConfigMap(ctx, a.Cfg.StatusConfigMap(), map[string]string{"status.json": string(b)}); err != nil {
		a.Log.Warn("status configmap", "err", err)
	}
}

// recover marks a run this node led as failed when the agent restarted in
// the middle of it. No automatic retry: someone looks first. It returns
// false when the shared status could not be read (k3s not up yet), so the
// check is done again later.
func (a *Agent) recover(ctx context.Context) bool {
	shared := true
	st, err := a.readShared(ctx)
	if err != nil || st == nil {
		if err != nil {
			shared = false
			a.Log.Warn("cannot read the shared status; using the local copy", "err", err)
		}
		st = a.readLocal()
	}
	if st == nil {
		return shared
	}
	a.mu.Lock()
	if a.busy {
		a.mu.Unlock()
		return true
	}
	a.st = *st
	a.mu.Unlock()
	if !st.Running() || st.Leader != a.Cfg.NodeName {
		return shared
	}
	step := st.CurrentStep()
	msg := "agent restarted during " + step
	a.Log.Error("run interrupted", "step", step, "target", st.Target)
	now := stamp(time.Now())
	a.update(func(s *Status) {
		if p := s.Step(step); p != nil && p.State == StepRunning {
			p.State, p.Detail, p.Finished = StepFailed, msg, now
		}
		s.State, s.Error, s.Finished = StateFailed, msg+"; nothing was retried, check and run it again", now
		s.addHistory(HistoryEntry{From: s.Installed, To: s.Target, Result: StateFailed, At: now, By: s.By})
	})
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	a.kube.unlock(ctx, a.Cfg.LockName(), func(h string) bool { return holderNode(h) == a.Cfg.NodeName })
	return shared
}

func (a *Agent) recoverLater(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Second):
		}
		if a.recover(ctx) {
			return
		}
	}
}

// installed is the version running now: the shared status, else the local
// copy, else <state>/installed written by `install.sh agent`.
func (a *Agent) installed(ctx context.Context) (installed, previous string) {
	if st, err := a.readShared(ctx); err == nil && st != nil && st.Installed != "" {
		return st.Installed, st.Previous
	}
	if st := a.readLocal(); st != nil && st.Installed != "" {
		return st.Installed, st.Previous
	}
	b, _ := os.ReadFile(filepath.Join(a.Cfg.StateDir, "installed"))
	return strings.TrimSpace(string(b)), ""
}

// --- helpers --------------------------------------------------------------

func writeFileAtomic(name string, b []byte, mode os.FileMode) error {
	tmp := fmt.Sprintf("%s.tmp-%s", name, randHex(4))
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, name); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// copyFileAtomic copies src to dst through a temporary file in dst's
// folder, so dst is either the old or the whole new file.
func copyFileAtomic(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	// .part: k3s imports only known archive names from its images folder.
	tmp := fmt.Sprintf("%s.%s.part", dst, randHex(4))
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, mode)
	}
	if err == nil {
		err = os.Rename(tmp, dst)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

func fileSHA256(p string) string {
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}
