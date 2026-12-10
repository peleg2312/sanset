package api

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

// statusDoc is the example of docs/upgrades.md.
const statusDoc = `{
  "installed": "v1.4.0", "previous": "v1.3.0", "state": "running",
  "target": "v1.5.0", "by": "gilad", "leader": "node-1",
  "started": "2026-12-08T12:00:00Z", "finished": "",
  "steps": [{"name": "verify", "state": "done", "detail": "signed by key 1a2b...", "started": "2026-12-08T12:00:00Z", "finished": "2026-12-08T12:00:05Z"},
            {"name": "stage", "state": "running", "detail": "node-2", "started": "2026-12-08T12:00:30Z", "finished": ""}],
  "nodes": [{"name": "node-1", "agent": "v1.5.0", "k3s": "v1.36.7+k3s1", "staged": ["v1.4.0", "v1.5.0"], "seen": "2026-12-08T12:01:00Z"}],
  "error": "",
  "history": [{"from": "v1.3.0", "to": "v1.4.0", "result": "done", "at": "2026-11-01T10:00:00Z", "by": "gilad"}]
}`

// fakeAgent is the node's upgrade agent: it records each call.
type fakeAgent struct {
	mu     sync.Mutex
	calls  []string // "POST /v1/upload by=x"
	auth   string
	got    int64
	ctype  string
	code   int
	answer string
}

func (a *fakeAgent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n, _ := io.Copy(io.Discard, r.Body)
	a.mu.Lock()
	a.calls = append(a.calls, r.Method+" "+r.URL.Path+" by="+r.URL.Query().Get("by"))
	a.auth, a.got, a.ctype = r.Header.Get("Authorization"), n, r.Header.Get("Content-Type")
	code, answer := a.code, a.answer
	a.mu.Unlock()
	if code == 0 {
		code, answer = http.StatusAccepted, `{"state":"running"}`
	}
	w.WriteHeader(code)
	io.WriteString(w, answer)
}

func upgradeServer(t *testing.T, editors string, agent *fakeAgent) (*Server, http.Handler) {
	t.Helper()
	s, _ := settingsServer(t, editors)
	s.Version = "v1.4.0"
	srv := httptest.NewTLSServer(agent)
	t.Cleanup(srv.Close)
	s.Upgrade = &UpgradeConf{Enabled: true, CAFile: caFileOf(t, srv),
		Agent:  func() (string, error) { return srv.URL, nil },
		Token:  func() (string, error) { return "s3cret", nil },
		Status: func(context.Context) ([]byte, error) { return []byte(statusDoc), nil },
	}
	return s, s.Handler()
}

func send(t *testing.T, h http.Handler, method, path, ctype string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	h.ServeHTTP(rec, req)
	return rec
}

func errOf(rec *httptest.ResponseRecorder) string {
	var e struct{ Error string }
	json.Unmarshal(rec.Body.Bytes(), &e)
	return e.Error
}

func TestUpgradeStatusDecode(t *testing.T) {
	_, h := upgradeServer(t, "everyone", &fakeAgent{})
	var got upgradeResp
	if code := get(t, h, "/api/system/upgrade", &got); code != 200 {
		t.Fatalf("code %d", code)
	}
	if !got.Enabled || !got.CanUpgrade || got.Installed != "v1.4.0" || got.Previous != "v1.3.0" || got.State != "running" || got.Target != "v1.5.0" ||
		len(got.Steps) != 2 || got.Steps[1].Detail != "node-2" || len(got.Nodes) != 1 || got.Nodes[0].Staged[1] != "v1.5.0" ||
		len(got.History) != 1 || got.History[0].By != "gilad" || got.Version != "v1.4.0" {
		t.Fatalf("decoded %+v", got)
	}
}

func TestUpgradeRefusedForNonAdmin(t *testing.T) {
	agent := &fakeAgent{}
	_, h := upgradeServer(t, "admins", agent) // no sign-in: nobody is an admin
	var got upgradeResp
	get(t, h, "/api/system/upgrade", &got)
	if got.CanUpgrade || !strings.Contains(got.Why, "sign-in") {
		t.Fatalf("status for non-admin: %+v", got)
	}
	if rec := send(t, h, "POST", "/api/system/upgrade", "application/octet-stream", []byte("file")); rec.Code != 403 {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	if rec := send(t, h, "POST", "/api/system/upgrade/rollback", "application/json", []byte("{}")); rec.Code != 403 {
		t.Fatalf("rollback: %d %s", rec.Code, rec.Body)
	}
	if len(agent.calls) != 0 {
		t.Fatalf("agent called: %v", agent.calls)
	}
	// Nobody may edit: the reason says so.
	_, h = upgradeServer(t, "nobody", agent)
	get(t, h, "/api/system/upgrade", &got)
	if got.CanUpgrade || !strings.Contains(got.Why, "view-only") {
		t.Fatalf("nobody: %+v", got)
	}
}

func TestUpgradeUploadRelayed(t *testing.T) {
	agent := &fakeAgent{}
	_, h := upgradeServer(t, "everyone", agent)
	srv := httptest.NewServer(h) // a real server: the body streams through
	defer srv.Close()
	file := bytes.Repeat([]byte("sanset"), 1<<20) // 6 MiB
	resp, err := http.Post(srv.URL+"/api/system/upgrade", "application/octet-stream", bytes.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted || !strings.Contains(string(b), "running") {
		t.Fatalf("upload: %d %s", resp.StatusCode, b)
	}
	if agent.got != int64(len(file)) || agent.auth != "Bearer s3cret" || agent.ctype != "application/octet-stream" ||
		len(agent.calls) != 1 || agent.calls[0] != "POST /v1/upload by=anonymous" {
		t.Fatalf("agent saw %+v", agent)
	}

	// Rollback goes to the agent too.
	if rec := send(t, h, "POST", "/api/system/upgrade/rollback", "application/json", []byte("{}")); rec.Code != http.StatusAccepted || agent.calls[1] != "POST /v1/rollback by=anonymous" {
		t.Fatalf("rollback: %d %v", rec.Code, agent.calls)
	}
	// A cross-site form cannot send these types.
	if rec := send(t, h, "POST", "/api/system/upgrade", "multipart/form-data", file[:10]); rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("form upload: %d", rec.Code)
	}
	if rec := send(t, h, "POST", "/api/system/upgrade/rollback", "text/plain", nil); rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("form rollback: %d", rec.Code)
	}
	if rec := send(t, h, "POST", "/api/system/upgrade?sample=1", "", nil); rec.Code != 400 {
		t.Fatalf("sample outside the demo: %d", rec.Code)
	}
}

func TestUpgradeAgentErrorsRelayed(t *testing.T) {
	tests := []struct {
		name, answer string
		code         int
		want         string
	}{
		{"refused file", `{"error":"signature does not match a trusted key"}`, 400, "signature does not match a trusted key"},
		{"one running", "an upgrade is already running\n", 409, "an upgrade is already running"},
		{"no text", "", 500, "upgrade agent: 500 Internal Server Error"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, h := upgradeServer(t, "everyone", &fakeAgent{code: tc.code, answer: tc.answer})
			rec := send(t, h, "POST", "/api/system/upgrade", "application/octet-stream", []byte("file"))
			if rec.Code != tc.code || errOf(rec) != tc.want {
				t.Fatalf("got %d %s", rec.Code, rec.Body)
			}
		})
	}
	// Agent down: 502 with a plain reason.
	s, h := upgradeServer(t, "everyone", &fakeAgent{})
	s.Upgrade.Agent = func() (string, error) { return "http://127.0.0.1:1", nil }
	if rec := send(t, h, "POST", "/api/system/upgrade", "application/octet-stream", []byte("file")); rec.Code != 502 || !strings.Contains(errOf(rec), "did not take the file") {
		t.Fatalf("agent down: %d %s", rec.Code, rec.Body)
	}
}

func TestUpgradeStatusFromAgent(t *testing.T) {
	agent := &fakeAgent{code: 200, answer: statusDoc}
	s, h := upgradeServer(t, "everyone", agent)
	s.Upgrade.Status = nil // no ConfigMap: ask the agent
	var got upgradeResp
	if get(t, h, "/api/system/upgrade", &got); got.Target != "v1.5.0" || agent.calls[0] != "GET /v1/status by=" || agent.auth != "Bearer s3cret" {
		t.Fatalf("got %+v, agent %+v", got, agent)
	}
	// An unreadable status still answers, with the reason.
	s.Upgrade.Status = func(context.Context) ([]byte, error) { return nil, io.ErrUnexpectedEOF }
	if get(t, h, "/api/system/upgrade", &got); got.ReadError == "" || got.Installed != "v1.4.0" {
		t.Fatalf("read error: %+v", got)
	}
}

func TestUpgradeOff(t *testing.T) {
	s, _ := settingsServer(t, "everyone")
	s.Version = "v2.0.0"
	h := s.Handler() // api.upgrade not set in config.yaml: off
	var got upgradeResp
	if get(t, h, "/api/system/upgrade", &got); got.Enabled || got.CanUpgrade || got.Installed != "v2.0.0" || got.State != "idle" || got.Why == "" || got.History == nil {
		t.Fatalf("off: %+v", got)
	}
	if rec := send(t, h, "POST", "/api/system/upgrade", "application/octet-stream", []byte("x")); rec.Code != 404 {
		t.Fatalf("upload when off: %d", rec.Code)
	}
	// Enabled with a status ConfigMap, outside Kubernetes: off, with the reason.
	u := NewUpgradeConf(config.Upgrade{Enabled: true, StatusConfigMap: "sanset-upgrade-status"})
	if u.Enabled || !strings.Contains(u.Off, "Kubernetes") {
		t.Fatalf("outside Kubernetes: %+v", u)
	}
	// Enabled without a ConfigMap: the agent's address from HOST_IP, the token from its file.
	tok := t.TempDir() + "/token"
	os.WriteFile(tok, []byte("abc\n"), 0o600)
	t.Setenv("NODE_IP", "10.1.2.3")
	u = NewUpgradeConf(config.Upgrade{Enabled: true, TokenFile: tok, HostIPEnv: "NODE_IP"})
	base, err := u.Agent()
	tk, err2 := u.Token()
	if base != "https://10.1.2.3:9440" || tk != "abc" || err != nil || err2 != nil {
		t.Fatalf("agent %q %v token %q %v", base, err, tk, err2)
	}
}

func TestUpgradeDemo(t *testing.T) {
	s, _ := settingsServer(t, "everyone")
	clock := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	s.Upgrade = &UpgradeConf{Enabled: true, Demo: true, now: func() time.Time { return clock }}
	h := s.Handler()
	var got upgradeResp
	get(t, h, "/api/system/upgrade", &got)
	if !got.Demo || got.Installed != "v1.0.0" || got.Previous != "v0.9.0" || got.State != "done" || len(got.History) != 4 || len(got.Steps) != 7 || len(got.Nodes) != 3 {
		t.Fatalf("demo start: %+v", got)
	}
	if rec := send(t, h, "POST", "/api/system/upgrade?name=sanset-bundle-v0.9.5.tar.gz", "application/octet-stream", []byte("x")); rec.Code != 400 || !strings.Contains(errOf(rec), "older") {
		t.Fatalf("older file: %d %s", rec.Code, rec.Body)
	}
	if rec := send(t, h, "POST", "/api/system/upgrade?name=sanset-bundle-v1.2.0.tar.gz", "application/octet-stream", []byte("any file")); rec.Code != 200 {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	if rec := send(t, h, "POST", "/api/system/upgrade?sample=1", "", nil); rec.Code != 409 {
		t.Fatalf("second upload while running: %d", rec.Code)
	}
	clock = clock.Add(8 * time.Second) // inside stage
	get(t, h, "/api/system/upgrade", &got)
	if got.State != "running" || got.Target != "v1.2.0" || got.Steps[0].State != "done" || got.Steps[2].State != "running" || got.Steps[2].Detail == "" || got.Nodes[0].Agent != "v1.2.0" {
		t.Fatalf("running: %+v", got)
	}
	clock = clock.Add(13 * time.Second)
	get(t, h, "/api/system/upgrade", &got)
	if got.State != "done" || got.Installed != "v1.2.0" || got.Previous != "v1.0.0" || got.Steps[4].State != "skipped" || len(got.History) != 5 ||
		got.History[4].To != "v1.2.0" || got.Nodes[2].Staged[1] != "v1.2.0" {
		t.Fatalf("done: %+v", got)
	}
	if rec := send(t, h, "POST", "/api/system/upgrade/rollback", "application/json", []byte("{}")); rec.Code != 200 {
		t.Fatalf("rollback: %d %s", rec.Code, rec.Body)
	}
	clock = clock.Add(time.Minute)
	get(t, h, "/api/system/upgrade", &got)
	if got.State != "rolled_back" || got.Installed != "v1.0.0" || got.History[5].Result != "rolled_back" {
		t.Fatalf("rolled back: %+v", got)
	}
	// The sample (browser demo): no file, the next minor version.
	if rec := send(t, h, "POST", "/api/system/upgrade?sample=1", "", nil); rec.Code != 200 {
		t.Fatalf("sample: %d %s", rec.Code, rec.Body)
	}
	if get(t, h, "/api/system/upgrade", &got); got.Target != "v1.1.0" {
		t.Fatalf("sample target %q", got.Target)
	}
}

func TestUpgradeDemoFromSettings(t *testing.T) {
	s := &Server{Settings: &SettingsConf{Demo: true, Store: &MemStore{}, Base: func() (*config.Config, error) { return &config.Config{}, nil }}}
	var got upgradeResp
	if get(t, s.Handler(), "/api/system/upgrade", &got); !got.Demo || !got.CanUpgrade || got.Installed != "v1.0.0" {
		t.Fatalf("browser demo: %+v", got)
	}
}

func TestVersionAndHealthz(t *testing.T) {
	s := &Server{Snaps: &Snapshots{}, Version: "v1.5.0"}
	h := s.Handler()
	var v map[string]any
	if code := get(t, h, "/api/version", &v); code != 200 || v["version"] != "v1.5.0" || v["topology_schema"] == float64(0) || v["snapshot_schema"] != float64(0) {
		t.Fatalf("version: %d %v", code, v)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/healthz", nil)
	req.Header.Set("Accept", "application/json")
	h.ServeHTTP(rec, req)
	if rec.Code != 503 || !strings.Contains(rec.Body.String(), `"version":"v1.5.0"`) {
		t.Fatalf("healthz without a snapshot: %d %s", rec.Code, rec.Body)
	}
}

// caFileOf writes the test server's certificate as the CA file the api trusts.
func caFileOf(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(f, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o644); err != nil {
		t.Fatal(err)
	}
	return f
}

// The api talks to its node's agent over HTTPS verified against the CA
// file only: another CA, no CA file or a plain-HTTP (pre-TLS) agent are
// errors, the last with what to do.
func TestUpgradeAgentTLS(t *testing.T) {
	good := httptest.NewTLSServer(&fakeAgent{})
	defer good.Close()
	plain := httptest.NewServer(&fakeAgent{})
	defer plain.Close()
	tests := []struct {
		name, url, ca, want string
	}{
		{"same CA", good.URL, caFileOf(t, good), ""},
		{"another CA", good.URL, otherCA(t), "certificate"},
		{"no CA file", good.URL, filepath.Join(t.TempDir(), "none"), "upgrade agent CA"},
		{"old plain agent", "https://" + strings.TrimPrefix(plain.URL, "http://"), caFileOf(t, good), "older one that speaks plain HTTP"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			u := &UpgradeConf{Enabled: true, CAFile: tc.ca,
				Agent: func() (string, error) { return tc.url, nil },
				Token: func() (string, error) { return "s3cret", nil }}
			_, err := u.read(context.Background())
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("err %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("err %v, want %q", err, tc.want)
			}
		})
	}
	// The real config: https to the host IP, the chart's CA path.
	t.Setenv("HOST_IP", "10.0.0.7")
	u := NewUpgradeConf(config.Upgrade{Enabled: true})
	if got, _ := u.Agent(); got != "https://10.0.0.7:9440" {
		t.Errorf("agent URL %s", got)
	}
	if u.CAFile != "/etc/sanset/upgrade/ca.crt" {
		t.Errorf("CA file %s", u.CAFile)
	}
}

// otherCA writes a CA file with a self-signed certificate of its own.
func otherCA(t *testing.T) string {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "other"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "other.crt")
	os.WriteFile(f, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
	return f
}

// The check before an upload relays the agent's reason, passes an older
// agent without the check, and answers a down agent plainly.
func TestUpgradeCheck(t *testing.T) {
	s, h := upgradeServer(t, "everyone", &fakeAgent{code: 507, answer: `{"error":"refused: the disk at /var/lib/sanset-upgrade/incoming has 3.0 GB free"}`})
	if rec := send(t, h, "GET", "/api/system/upgrade/check?size=400000000", "", nil); rec.Code != 507 || !strings.Contains(errOf(rec), "GB free") {
		t.Fatalf("disk: %d %s", rec.Code, rec.Body)
	}
	if rec := send(t, h, "GET", "/api/system/upgrade/check?size=99999999999", "", nil); rec.Code != 413 {
		t.Fatalf("too big: %d %s", rec.Code, rec.Body)
	}
	_, h = upgradeServer(t, "everyone", &fakeAgent{code: 404, answer: "404 page not found"})
	if rec := send(t, h, "GET", "/api/system/upgrade/check?size=1", "", nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), "unchecked") {
		t.Fatalf("older agent: %d %s", rec.Code, rec.Body)
	}
	_, h = upgradeServer(t, "everyone", &fakeAgent{code: 200, answer: `{"ok":true}`})
	if rec := send(t, h, "GET", "/api/system/upgrade/check?size=1", "", nil); rec.Code != 200 {
		t.Fatalf("ok: %d %s", rec.Code, rec.Body)
	}
	s.Upgrade.Agent = func() (string, error) { return "https://127.0.0.1:1", nil }
	if rec := send(t, s.Handler(), "GET", "/api/system/upgrade/check?size=1", "", nil); rec.Code != 502 || !strings.Contains(errOf(rec), "does not answer") {
		t.Fatalf("agent down: %d %s", rec.Code, rec.Body)
	}
	_, h = upgradeServer(t, "admins", &fakeAgent{}) // no sign-in: nobody is an admin
	if rec := send(t, h, "GET", "/api/system/upgrade/check?size=1", "", nil); rec.Code != 403 {
		t.Fatalf("not admin: %d %s", rec.Code, rec.Body)
	}
}
