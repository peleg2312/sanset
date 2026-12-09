package upgrade

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// oneAgent is an agent on node-1 of a fake cluster, not serving HTTP.
func oneAgent(t *testing.T) (*Agent, *fakeCluster) {
	t.Helper()
	c := newFakeCluster("node-1", "node-2", "node-3")
	root := t.TempDir()
	cfg := &AgentConfig{NodeName: "node-1", StateDir: filepath.Join(root, "state"), ImagesDir: filepath.Join(root, "images"),
		SelfPath: filepath.Join(root, "sanset-upgrade"), PollEvery: time.Millisecond, HealthTimeout: 50 * time.Millisecond}
	for _, d := range []string{cfg.StateDir, cfg.ImagesDir} {
		os.MkdirAll(d, 0o755)
	}
	a := NewAgent(cfg, &fakeRunner{c: c, node: "node-1"}, "v1.0.0")
	a.Log = quietLog()
	return a, c
}

func TestCompareK3s(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"v1.36.7+k3s1", "v1.36.7+k3s1", 0},
		{"v1.36.7+k3s1", "v1.36.7+k3s2", -1},
		{"v1.36.8+k3s1", "v1.36.7+k3s3", 1},
		{"v1.35.9+k3s1", "v1.36.0+k3s1", -1},
	} {
		if got, err := compareK3s(c.a, c.b); err != nil || got != c.want {
			t.Errorf("%s vs %s = %d %v", c.a, c.b, got, err)
		}
	}
	if _, err := compareK3s("", "v1.36.7+k3s1"); err == nil {
		t.Error("empty version compared")
	}
	if v := parseK3sVersion("k3s version v1.36.7+k3s1 (abcdef)\ngo version go1.26"); v != "v1.36.7+k3s1" {
		t.Error(v)
	}
}

func TestConfigCheck(t *testing.T) {
	a, c := oneAgent(t)
	for _, tc := range []struct {
		mode string
		want int
	}{
		{"usage", checkSkipped},
		{"ok", checkOK},
		{"reject:", checkRejected},
	} {
		c.checkMode = tc.mode
		got, msg, err := a.configCheck(context.Background(), "/x/v1.2.0/bin/sanset")
		if err != nil || got != tc.want {
			t.Errorf("%s: %d %q %v", tc.mode, got, msg, err)
		}
	}
	if c.called("config check -config") != 3 || c.called(" -settings ") != 3 {
		t.Errorf("calls %v", c.calls)
	}
	delete(c.cms, "sanset-settings") // settings screen off: no -settings
	c.checkMode = "ok"
	a.configCheck(context.Background(), "/x/bin/sanset")
	if c.called(" -settings ") != 3 {
		t.Error("-settings passed without a settings ConfigMap")
	}
	delete(c.cms, "sanset-config")
	if _, _, err := a.configCheck(context.Background(), "/x/bin/sanset"); err == nil {
		t.Error("no config.yaml accepted")
	}
}

func TestCheckHealth(t *testing.T) {
	a, c := oneAgent(t)
	r := &run{a: a}
	ok, why, err := r.checkHealth(context.Background(), "1.2.0")
	if ok || err != nil || !strings.Contains(why, "not on 1.2.0") {
		t.Errorf("old image: %v %q %v", ok, why, err)
	}
	c.deploy("1.2.0")
	c.unhealthy = "1.2.0"
	if ok, why, _ := r.checkHealth(context.Background(), "v1.2.0"); ok || !strings.Contains(why, "not ready") {
		t.Errorf("not ready: %q", why)
	}
	c.pullFails = true
	if ok, why, _ := r.checkHealth(context.Background(), "v1.2.0"); ok || !strings.Contains(why, "ImagePullBackOff") || !strings.Contains(why, "sanset:1.2.0") {
		t.Errorf("a pod that cannot pull its image must say so: %q", why)
	}
	c.pullFails = false
	c.unhealthy = ""
	c.leases["sanset-collector"].Spec.RenewTime = time.Now().Add(-2 * time.Hour).UTC().Format(microTime)
	if ok, why, _ := r.checkHealth(context.Background(), "v1.2.0"); ok || !strings.Contains(why, "lease") {
		t.Errorf("no lease: %q", why)
	}
	c.leases["sanset-collector"].Spec.RenewTime = time.Now().UTC().Format(microTime)
	if ok, why, _ := r.checkHealth(context.Background(), "v1.2.0"); !ok {
		t.Errorf("healthy: %q", why)
	}
	c.unhealthy = "1.2.0"
	if _, err := r.health(context.Background(), "1.2.0"); err == nil || !strings.Contains(err.Error(), "not healthy after") {
		t.Errorf("timeout: %v", err)
	}
}

func TestLock(t *testing.T) {
	a, c := oneAgent(t)
	k := a.kube
	ctx := context.Background()
	if err := k.lock(ctx, "sanset-upgrade", "node-1#a", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := k.lock(ctx, "sanset-upgrade", "node-1#a", time.Minute); err != nil {
		t.Fatalf("renew: %v", err)
	}
	err := k.lock(ctx, "sanset-upgrade", "node-2#b", time.Minute)
	if !errors.Is(err, ErrLocked) || !strings.Contains(err.Error(), "on node-1") {
		t.Fatalf("taken: %v", err)
	}
	// Another run on the same node does not free it.
	k.unlock(ctx, "sanset-upgrade", func(h string) bool { return h == "node-1#other" })
	if c.leases["sanset-upgrade"] == nil {
		t.Fatal("freed by another run")
	}
	// Expired: taken over.
	c.leases["sanset-upgrade"].Spec.RenewTime = time.Now().Add(-time.Hour).UTC().Format(microTime)
	if err := k.lock(ctx, "sanset-upgrade", "node-2#b", time.Minute); err != nil {
		t.Fatalf("expired: %v", err)
	}
	k.unlock(ctx, "sanset-upgrade", func(h string) bool { return h == "node-2#b" })
	if c.leases["sanset-upgrade"] != nil {
		t.Fatal("not freed")
	}
}

func TestPruneAndSelfUpdate(t *testing.T) {
	a, _ := oneAgent(t)
	for _, v := range []string{"v1.0.0", "v1.1.0", "v1.2.0"} {
		os.MkdirAll(a.releaseDir(v), 0o755)
		os.WriteFile(filepath.Join(a.Cfg.ImagesDir, imageTarName(v, "images.tar")), nil, 0o644)
	}
	os.WriteFile(filepath.Join(a.Cfg.ImagesDir, "k3s-airgap-images-amd64.tar.zst"), nil, 0o644)
	removed := a.prune([]string{"v1.2.0", "v1.1.0"})
	if len(removed) != 1 || removed[0] != "v1.0.0" {
		t.Errorf("removed %v", removed)
	}
	if got := strings.Join(a.staged(), ","); got != "v1.1.0,v1.2.0" {
		t.Errorf("staged %s", got)
	}
	ents, _ := os.ReadDir(a.Cfg.ImagesDir)
	if len(ents) != 3 {
		t.Errorf("images dir %v", ents)
	}

	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "bin"), 0o755)
	os.WriteFile(filepath.Join(dir, "bin", "sanset"), []byte("new"), 0o755)
	rel := &Release{Version: "v1.0.0", Binary: "bin/sanset", Files: map[string]string{"bin/sanset": fileSHA256(filepath.Join(dir, "bin", "sanset"))}}
	if msg, _ := a.selfUpdate(rel, dir); msg != "" {
		t.Errorf("same version updated: %s", msg)
	}
	rel.Version = "v1.3.0"
	if msg, err := a.selfUpdate(rel, dir); err != nil || msg == "" {
		t.Fatalf("newer: %q %v", msg, err)
	}
	if st, _ := os.Stat(a.Cfg.SelfPath); st == nil || st.Mode().Perm() != 0o755 {
		t.Errorf("self path %v", st)
	}
	if msg, _ := a.selfUpdate(rel, dir); msg != "" {
		t.Error("updated twice")
	}
	a.Version = "dev"
	os.Remove(a.Cfg.SelfPath)
	if msg, _ := a.selfUpdate(rel, dir); msg != "" {
		t.Error("dev build replaced")
	}
}

func TestPreflightStopsEarly(t *testing.T) {
	h := newHarness(t)
	h.c.mu.Lock()
	h.c.node("node-3").ready = false
	h.c.mu.Unlock()
	if _, err := h.upload("node-1", h.bundle("v1.2.0", bundleOpts{}), UploadOptions{}); err != nil {
		t.Fatal(err)
	}
	st := h.wait("node-1")
	if st.State != StateFailed || st.Step(StepPreflight).State != StepFailed || !strings.Contains(st.Error, "node-3") {
		t.Fatalf("%s %+v", stepStates(st), st)
	}
	if h.c.called("ctr") != 0 || h.c.called("helm upgrade") != 0 {
		t.Error("ran past preflight")
	}

	// The new version cannot read the current settings: stopped too.
	h.c.mu.Lock()
	h.c.node("node-3").ready = true
	h.c.checkMode = "reject:v1.2.0"
	h.c.mu.Unlock()
	if _, err := h.upload("node-1", h.bundle("v1.2.0", bundleOpts{}), UploadOptions{}); err != nil {
		t.Fatal(err)
	}
	st = h.wait("node-1")
	if st.State != StateFailed || !strings.Contains(st.Error, "cannot read the current settings") || len(st.History) != 2 {
		t.Fatalf("%+v", st)
	}
}

func TestHistoryCapped(t *testing.T) {
	var s Status
	for i := 0; i < MaxHistory+5; i++ {
		s.addHistory(HistoryEntry{To: "v1.0." + string(rune('0'+i%10))})
	}
	if len(s.History) != MaxHistory {
		t.Fatal(len(s.History))
	}
}

func TestImageTag(t *testing.T) {
	rel := &Release{ImageList: []string{"victoriametrics/vmagent:v1", "registry:5000/sanset/sanset:1.2.0"}}
	if got := imageTag(rel, "v1.2.0"); got != "1.2.0" {
		t.Error(got)
	}
	if got := imageTag(&Release{}, "v1.2.0"); got != "v1.2.0" {
		t.Error(got)
	}
	if repo, tag := splitImage("registry:5000/sanset/sanset@sha256:abc"); repo != "registry:5000/sanset/sanset" || tag != "" {
		t.Error(repo, tag)
	}
}
