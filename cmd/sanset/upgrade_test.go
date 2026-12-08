package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/peleg2312/sanset/internal/upgrade"
)

func TestUpgradeAlias(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"/usr/local/bin/sanset-upgrade apply f.tgz -force", "/usr/local/bin/sanset-upgrade upgrade apply f.tgz -force"},
		{"sanset-upgrade status", "sanset-upgrade upgrade status"},
		{"sanset-upgrade upgrade-agent -config x", "sanset-upgrade upgrade-agent -config x"},
		{"sanset apply x", "sanset apply x"},
		{"sanset-upgrade", "sanset-upgrade"},
	} {
		if got := strings.Join(upgradeAlias(strings.Fields(c.in)), " "); got != c.want {
			t.Errorf("%q -> %q", c.in, got)
		}
	}
}

func TestReleaseCommands(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "k")
	var out bytes.Buffer
	if err := runRelease([]string{"keygen", "-out", name}, &out); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(name + ".key"); st == nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("key file %v", st)
	}
	if err := runRelease([]string{"keygen", "-out", name}, &out); err == nil {
		t.Fatal("overwrote a key")
	}
	rel := filepath.Join(dir, "r")
	os.MkdirAll(filepath.Join(rel, "bin"), 0o755)
	os.WriteFile(filepath.Join(rel, "chart.tgz"), []byte("c"), 0o644)
	os.WriteFile(filepath.Join(rel, "images.tar"), []byte("i"), 0o644)
	os.WriteFile(filepath.Join(rel, "bin", "sanset"), []byte("b"), 0o755)
	list := filepath.Join(dir, "images.txt")
	os.WriteFile(list, []byte("sanset/sanset:1.2.0\n# c\nvictoriametrics/vmagent:v1\n"), 0o644)
	err := runRelease([]string{"sign", "-key", name + ".key", "-dir", rel, "-version", "v1.2.0", "-min-from", "v1.0.0",
		"-chart", "chart.tgz", "-images", "images.tar", "-binary", "bin/sanset", "-image-list", list, "-schema", "3"}, &out)
	if err != nil {
		t.Fatal(err)
	}
	// Signing again replaces the old signature instead of hashing it.
	if err := runRelease([]string{"sign", "-key", name + ".key", "-dir", rel, "-version", "v1.2.0", "-chart", "chart.tgz", "-images", "images.tar"}, &out); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runRelease([]string{"verify", rel, "-keys", name + ".pub"}, &out); err != nil || !strings.Contains(out.String(), "ok: sanset v1.2.0") {
		t.Fatalf("%v %s", err, out.String())
	}
	os.WriteFile(filepath.Join(rel, "chart.tgz"), []byte("evil"), 0o644)
	if err := runRelease([]string{"verify", "-keys", name + ".pub", rel}, &out); err == nil {
		t.Fatal("tampered release verified")
	}
}

func TestFormatStatus(t *testing.T) {
	st := &upgrade.Status{Installed: "v1.0.0", State: upgrade.StateRunning, Target: "v1.2.0", By: "gilad", Leader: "node-1",
		Steps: []upgrade.Step{{Name: "verify", State: "done", Detail: "signed"}, {Name: "preflight", State: "running"}, {Name: "k3s", State: "skipped", Detail: "none"}, {Name: "apply", State: "pending"}}}
	got := formatStatus(st)
	want := "SANset v1.0.0 to v1.2.0: running (by gilad, led by node-1)\n" +
		"  [x] verify     signed\n  [>] preflight\n  [-] k3s        none\n  [ ] apply\n"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	idle := formatStatus(&upgrade.Status{Installed: "v1.2.0", Previous: "v1.0.0", State: "idle",
		History: []upgrade.HistoryEntry{{From: "v1.0.0", To: "v1.2.0", Result: "rolled_back", At: "t"}}})
	if !strings.Contains(idle, "v1.2.0 installed (previous v1.0.0)") || !strings.Contains(idle, "rolled back") {
		t.Error(idle)
	}
}

// fakeAgent answers like an agent: running on the first status, then done.
func fakeAgent(t *testing.T) (cfgPath string, uploads *atomic.Int32) {
	t.Helper()
	uploads = &atomic.Int32{}
	var polls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		st := upgrade.Status{Installed: "v1.0.0", State: upgrade.StateRunning, Target: "v1.2.0",
			Steps: []upgrade.Step{{Name: "verify", State: "done"}, {Name: "apply", State: "running"}}}
		switch r.URL.Path {
		case "/v1/upload":
			b, _ := io.ReadAll(r.Body)
			if string(b) != "bundle" || r.URL.Query().Get("force") != "true" || r.URL.Query().Get("by") != "me" {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "bad upload"})
				return
			}
			uploads.Add(1)
		case "/v1/status":
			if polls.Add(1) > 1 {
				st.State, st.Installed, st.Steps[1].State = upgrade.StateDone, "v1.2.0", "done"
			}
		}
		json.NewEncoder(w).Encode(st)
	}))
	t.Cleanup(srv.Close)
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "https://"))
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "token"), []byte("tok\n"), 0o600)
	// The agent's CA: here the test server's own certificate.
	ca := filepath.Join(dir, "ca.crt")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o644)
	cfgPath = filepath.Join(dir, "agent.yaml")
	os.WriteFile(cfgPath, []byte("port: "+port+"\ntoken_file: "+filepath.Join(dir, "token")+"\ntls_ca: "+ca+"\n"), 0o644)
	return cfgPath, uploads
}

func TestUpgradeApplyFollows(t *testing.T) {
	cfg, uploads := fakeAgent(t)
	file := filepath.Join(t.TempDir(), "b.tgz")
	os.WriteFile(file, []byte("bundle"), 0o644)
	var out bytes.Buffer
	err := runUpgrade(context.Background(), []string{"apply", file, "-force", "-by", "me", "-config", cfg, "-every", "1ms"}, &out)
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if uploads.Load() != 1 || !strings.Contains(out.String(), "[>] apply") || !strings.Contains(out.String(), ": done") {
		t.Errorf("output:\n%s", out.String())
	}
	out.Reset()
	if err := runUpgrade(context.Background(), []string{"status", "-config", cfg}, &out); err != nil || !strings.Contains(out.String(), "done") {
		t.Errorf("status: %v %s", err, out.String())
	}
	if err := runUpgrade(context.Background(), []string{"apply", "-config", cfg}, &out); err == nil {
		t.Error("apply without a file")
	}
}
