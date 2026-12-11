package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// backupAgent answers the agent's backup calls and records them.
type backupAgent struct {
	mu    sync.Mutex
	calls []string
}

func (a *backupAgent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	a.calls = append(a.calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
	a.mu.Unlock()
	switch {
	case r.Method == "GET" && r.URL.Path == "/v1/backups":
		w.Write([]byte(`{"backups":[{"id":"20261201T100000Z","node":"node-2","taken":"2026-12-01T10:00:00Z","kind":"upgrade","from":"v1.3.0","target":"v1.4.0",
			"configmaps":["settings","incidents"],"secrets":[{"name":"sanset-session","keys":["key"]}]}],"errors":["node-3: no answer"]}`))
	case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/restore"):
		if r.URL.Path != "/v1/backups/20261201T100000Z/restore" {
			w.WriteHeader(404)
			w.Write([]byte(`{"error":"backup is not on node node-1"}`))
			return
		}
		w.Write([]byte(`{"restored":["settings"],"saved":"20261211T100000Z","detail":"put back settings"}`))
	default:
		w.WriteHeader(404)
	}
}

func backupServer(t *testing.T, editors string) (*backupAgent, http.Handler) {
	t.Helper()
	s, _ := settingsServer(t, editors)
	a := &backupAgent{}
	srv := httptest.NewTLSServer(a)
	t.Cleanup(srv.Close)
	s.Upgrade = &UpgradeConf{Enabled: true, CAFile: caFileOf(t, srv),
		Agent:  func() (string, error) { return srv.URL, nil },
		Token:  func() (string, error) { return "s3cret", nil },
		Status: func(context.Context) ([]byte, error) { return []byte(statusDoc), nil },
	}
	return a, s.Handler()
}

func TestBackupsListAndRestore(t *testing.T) {
	cases := []struct {
		name, editors, path, ctype, body string
		code                             int
		want                             string // in the answer
		agentCalls                       int
	}{
		{"restore relayed with node and user", "everyone", "/api/system/backups/20261201T100000Z/restore", "application/json", `{"node":"node-2"}`, 200, "put back settings", 1},
		{"agent refusal relayed", "everyone", "/api/system/backups/20261202T100000Z/restore", "application/json", `{}`, 404, "not on node", 1},
		{"bad id", "everyone", "/api/system/backups/..%2Fx/restore", "application/json", `{}`, 400, "no such backup", 0},
		{"not JSON", "everyone", "/api/system/backups/20261201T100000Z/restore", "text/plain", `{}`, 415, "", 0},
		{"non-admin", "admins", "/api/system/backups/20261201T100000Z/restore", "application/json", `{}`, 403, "", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a, h := backupServer(t, c.editors)
			rec := send(t, h, "POST", c.path, c.ctype, []byte(c.body))
			if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.want) {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			if len(a.calls) != c.agentCalls {
				t.Fatalf("agent calls %v", a.calls)
			}
			if c.code == 200 && a.calls[0] != "POST /v1/backups/20261201T100000Z/restore?by=anonymous&node=node-2" {
				t.Errorf("call %q", a.calls[0])
			}
		})
	}
	_, h := backupServer(t, "admins")
	var got backupsResp
	if code := get(t, h, "/api/system/backups", &got); code != 200 {
		t.Fatal(code)
	}
	if got.CanRestore || got.Why == "" || len(got.Backups) != 1 || got.Backups[0].Node != "node-2" || len(got.Errors) != 1 || got.Backups[0].Secrets[0].Keys[0] != "key" {
		t.Fatalf("%+v", got)
	}
}

func TestBackupsDemo(t *testing.T) {
	s, _ := settingsServer(t, "everyone")
	clock := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	s.Upgrade = &UpgradeConf{Enabled: true, Demo: true, now: func() time.Time { return clock }}
	h := s.Handler()
	var got backupsResp
	get(t, h, "/api/system/backups", &got)
	if !got.Demo || !got.CanRestore || len(got.Backups) != 4 || got.Backups[0].Target != "v1.0.0" || len(got.Backups[0].Secrets) == 0 {
		t.Fatalf("%+v", got)
	}
	id := got.Backups[1].ID
	if rec := send(t, h, "POST", "/api/system/backups/"+id+"/restore", "application/json", []byte(`{"node":"node-1"}`)); rec.Code != 200 || !strings.Contains(rec.Body.String(), "demo") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	get(t, h, "/api/system/backups", &got)
	if len(got.Backups) != 5 || got.Backups[0].Kind != "restore" || got.Backups[0].Target != id {
		t.Fatalf("after %+v", got.Backups)
	}
	if rec := send(t, h, "POST", "/api/system/backups/20200101T000000Z/restore", "application/json", []byte(`{}`)); rec.Code != 404 {
		t.Fatalf("unknown %d", rec.Code)
	}
}
