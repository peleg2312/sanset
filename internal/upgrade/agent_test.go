package upgrade

import (
	"context"
	"crypto/ed25519"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUpgradeGood(t *testing.T) {
	h := newHarness(t)
	// v1.0.0 -> v1.2.0, skipping v1.1.0, with a newer k3s.
	h.c.k3sNext = "v1.36.8+k3s1"
	file := h.bundle("v1.2.0", bundleOpts{min: "v1.0.0", k3s: "v1.36.8+k3s1"})
	st, err := h.upload("node-1", file, UploadOptions{By: "gilad"})
	if err != nil {
		t.Fatal(err)
	}
	if st.State != StateRunning || st.Target != "v1.2.0" || st.Leader != "node-1" || st.By != "gilad" {
		t.Fatalf("start: %+v", st)
	}
	st2 := h.wait("node-1")
	if st2.State != StateDone || st2.Installed != "v1.2.0" || st2.Previous != "v1.0.0" || st2.Error != "" {
		t.Fatalf("end: %s %+v", stepStates(st2), st2)
	}
	for _, s := range st2.Steps {
		if s.State != StepDone {
			t.Errorf("step %s = %s (%s)", s.Name, s.State, s.Detail)
		}
	}
	if d := st2.Step(StepPreflight).Detail; !strings.Contains(d, "config check skipped") {
		t.Errorf("preflight detail %q", d)
	}
	if len(st2.History) != 1 || st2.History[0] != (HistoryEntry{From: "v1.0.0", To: "v1.2.0", Result: StateDone, At: st2.History[0].At, By: "gilad"}) {
		t.Errorf("history %+v", st2.History)
	}
	if len(st2.Nodes) != 3 {
		t.Errorf("nodes %+v", st2.Nodes)
	}
	// The shared ConfigMap holds the same.
	if cm := h.c.status(t); cm.State != StateDone || cm.Installed != "v1.2.0" {
		t.Errorf("configmap %+v", cm)
	}
	for _, n := range h.names {
		cfg := h.cfgs[n]
		if len(h.c.imports[n]) != 1 {
			t.Errorf("%s imports %v", n, h.c.imports[n])
		}
		if _, err := os.Stat(filepath.Join(cfg.ImagesDir, "sanset_v1.2.0_images.tar")); err != nil {
			t.Errorf("%s: images not kept for k3s: %v", n, err)
		}
		// The swapped k3s binary gets its SELinux label back.
		if got := h.c.called(n + ": restorecon " + cfg.K3sBinary); got != 1 {
			t.Errorf("%s: restorecon on k3s %d times, want 1", n, got)
		}
		if b, _ := os.ReadFile(cfg.SelfPath); string(b) != "sanset v1.2.0" {
			t.Errorf("%s: agent not updated: %q", n, b)
		}
		if b, _ := os.ReadFile(cfg.K3sBinary); string(b) != "k3s v1.36.8+k3s1" {
			t.Errorf("%s: k3s binary %q", n, b)
		}
		if _, err := Verify(filepath.Join(cfg.StateDir, "releases", "v1.2.0"), mustKeys(t, cfg)); err != nil {
			t.Errorf("%s: staged release: %v", n, err)
		}
	}
	if len(h.c.snapshots) != 1 || h.c.snapshots[0] != "sanset-pre-v1.2.0" {
		t.Errorf("snapshots %v", h.c.snapshots)
	}
	if h.c.deployedApp() != "1.2.0" {
		t.Errorf("deployed %s", h.c.deployedApp())
	}
	if _, held := h.c.leases["sanset-upgrade"]; held {
		t.Error("upgrade lock not released")
	}
	// A peer reports the same status.
	if p, _ := h.client("node-3").Status(context.Background()); p.State != StateDone {
		t.Errorf("peer status %+v", p)
	}
}

func mustKeys(t *testing.T, cfg *AgentConfig) []ed25519.PublicKey {
	b, _ := os.ReadFile(cfg.TrustFile)
	k, err := ParsePublicKeys(b)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestUploadRefused(t *testing.T) {
	h := newHarness(t)
	_, other, _ := GenerateKey()
	cases := map[string]struct {
		file string
		want string
	}{
		"unsigned": {h.bundle("v1.2.0", bundleOpts{key: []byte(other)}), "not signed by a trusted key"},
		"tampered": {h.bundle("v1.2.0", bundleOpts{tamper: true}), "images.tar"},
		"too old":  {h.bundle("v1.2.0", bundleOpts{min: "v1.1.0"}), "install v1.1.0 first"},
		"older":    {h.bundle("v0.9.0", bundleOpts{}), "use rollback"},
	}
	for name, c := range cases {
		_, err := h.upload("node-1", c.file, UploadOptions{})
		var ae *AgentError
		if !errors.As(err, &ae) || ae.Code != http.StatusBadRequest || !strings.Contains(ae.Msg, c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := h.c.called("helm") + h.c.called("ctr") + h.c.called("etcd-snapshot"); n != 0 {
		t.Errorf("%d commands ran for refused files", n)
	}
	if st := h.c.status(t); st.State != StateIdle || len(st.Steps) != 0 {
		t.Errorf("status changed: %+v", st)
	}
	ents, _ := os.ReadDir(filepath.Join(h.cfgs["node-1"].StateDir, "releases"))
	if len(ents) != 0 {
		t.Errorf("left behind: %v", ents)
	}
	// Force goes past min_upgrade_from.
	if _, err := h.upload("node-1", h.bundle("v1.2.0", bundleOpts{min: "v1.1.0"}), UploadOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if st := h.wait("node-1"); st.State != StateDone {
		t.Fatalf("forced: %+v", st)
	}
}

func TestHelmFailsRollsBack(t *testing.T) {
	h := newHarness(t)
	h.c.failUpgrade = true
	if _, err := h.upload("node-2", h.bundle("v1.2.0", bundleOpts{}), UploadOptions{By: "dana"}); err != nil {
		t.Fatal(err)
	}
	st := h.wait("node-2")
	if st.State != StateRolledBack || st.Installed != "v1.0.0" || !strings.Contains(st.Error, "UPGRADE FAILED") {
		t.Fatalf("%s %+v", stepStates(st), st)
	}
	if s := st.Step(StepApply); s.State != StepFailed {
		t.Errorf("apply %+v", s)
	}
	if s := st.Step(StepRollback); s == nil || s.State != StepDone || !strings.Contains(s.Detail, "revision 1") {
		t.Errorf("rollback %+v", s)
	}
	if s := st.Step(StepHealth); s.State != StepPending {
		t.Errorf("health %+v", s)
	}
	if len(st.History) != 1 || st.History[0].Result != StateRolledBack || st.History[0].By != "dana" {
		t.Errorf("history %+v", st.History)
	}
	if h.c.deployedApp() != "1.0.0" || h.c.called("helm rollback sanset 1 ") != 1 {
		t.Errorf("deployed %s, calls %v", h.c.deployedApp(), h.c.calls)
	}
}

func TestHealthTimeoutRollsBack(t *testing.T) {
	h := newHarness(t)
	h.c.unhealthy = "1.2.0"
	if _, err := h.upload("node-1", h.bundle("v1.2.0", bundleOpts{}), UploadOptions{}); err != nil {
		t.Fatal(err)
	}
	st := h.wait("node-1")
	if st.State != StateRolledBack || st.Step(StepHealth).State != StepFailed || !strings.Contains(st.Error, "not healthy") {
		t.Fatalf("%s %+v", stepStates(st), st)
	}
	if st.Step(StepApply).State != StepDone || h.c.deployedApp() != "1.0.0" {
		t.Errorf("apply %+v deployed %s", st.Step(StepApply), h.c.deployedApp())
	}
}

func TestRollbackRestoresSettingsOnlyWhenOldRejects(t *testing.T) {
	h := newHarness(t)
	if _, err := h.upload("node-1", h.bundle("v1.1.0", bundleOpts{}), UploadOptions{}); err != nil {
		t.Fatal(err)
	}
	if st := h.wait("node-1"); st.State != StateDone {
		t.Fatalf("%+v", st)
	}
	// v1.2.0 runs, writes a setting v1.1.0 cannot read, then fails health.
	h.c.mu.Lock()
	h.c.checkMode = "rejectnew:v1.1.0"
	h.c.unhealthy = "1.2.0"
	h.c.blockUpgrade = make(chan struct{})
	h.c.mu.Unlock()
	if _, err := h.upload("node-1", h.bundle("v1.2.0", bundleOpts{}), UploadOptions{}); err != nil {
		t.Fatal(err)
	}
	<-h.c.upgradeBegan // v1.1.0's
	<-h.c.upgradeBegan
	h.c.mu.Lock()
	h.c.cms["sanset-settings"] = map[string]string{"settings.yaml": "new_thing: 1\n"}
	close(h.c.blockUpgrade)
	h.c.mu.Unlock()
	st := h.wait("node-1")
	if st.State != StateRolledBack || !strings.Contains(st.Step(StepRollback).Detail, "put back") {
		t.Fatalf("%s %+v", stepStates(st), st.Step(StepRollback))
	}
	if got := h.c.cms["sanset-settings"]["settings.yaml"]; got != "# settings\n" {
		t.Errorf("settings %q", got)
	}
}

// Helm's rollback puts back the overlay copy of the old revision; a change
// saved on the Settings screen during the run, that the old version reads,
// is kept.
func TestRollbackKeepsReadableSettingsSavedMeanwhile(t *testing.T) {
	h := newHarness(t)
	h.c.mu.Lock()
	h.c.unhealthy = "1.2.0"
	h.c.blockUpgrade = make(chan struct{})
	h.c.mu.Unlock()
	if _, err := h.upload("node-1", h.bundle("v1.2.0", bundleOpts{}), UploadOptions{}); err != nil {
		t.Fatal(err)
	}
	<-h.c.upgradeBegan
	h.c.mu.Lock()
	h.c.cms["sanset-settings"] = map[string]string{"settings.yaml": "# saved during the upgrade\n"}
	close(h.c.blockUpgrade)
	h.c.mu.Unlock()
	st := h.wait("node-1")
	if st.State != StateRolledBack || !strings.Contains(st.Step(StepRollback).Detail, "settings saved on the screen kept") {
		t.Fatalf("%s %+v", stepStates(st), st.Step(StepRollback))
	}
	if got := h.c.cms["sanset-settings"]["settings.yaml"]; got != "# saved during the upgrade\n" {
		t.Errorf("settings %q", got)
	}
}

func TestSecondUploadWhileRunning(t *testing.T) {
	h := newHarness(t)
	h.c.blockUpgrade = make(chan struct{})
	file := h.bundle("v1.2.0", bundleOpts{})
	if _, err := h.upload("node-1", file, UploadOptions{}); err != nil {
		t.Fatal(err)
	}
	<-h.c.upgradeBegan
	for _, n := range []string{"node-1", "node-2"} { // the leader is busy; another node sees the lock
		_, err := h.upload(n, file, UploadOptions{})
		var ae *AgentError
		if !errors.As(err, &ae) || ae.Code != http.StatusConflict {
			t.Errorf("%s: %v", n, err)
		}
	}
	var ae *AgentError
	if _, err := h.client("node-3").Rollback(context.Background(), ""); !errors.As(err, &ae) || ae.Code != http.StatusConflict {
		t.Errorf("rollback while running: %v", err)
	}
	if st, _ := h.client("node-2").Status(context.Background()); st.State != StateRunning || st.Leader != "node-1" {
		t.Errorf("peer sees %+v", st)
	}
	close(h.c.blockUpgrade)
	if st := h.wait("node-1"); st.State != StateDone {
		t.Fatalf("%+v", st)
	}
}

func TestManualRollback(t *testing.T) {
	h := newHarness(t)
	var ae *AgentError
	if _, err := h.client("node-1").Rollback(context.Background(), "x"); !errors.As(err, &ae) || ae.Code != http.StatusBadRequest {
		t.Fatalf("no previous: %v", err)
	}
	if _, err := h.upload("node-1", h.bundle("v1.2.0", bundleOpts{}), UploadOptions{}); err != nil {
		t.Fatal(err)
	}
	if st := h.wait("node-1"); st.State != StateDone {
		t.Fatalf("%+v", st)
	}
	st, err := h.client("node-2").Rollback(context.Background(), "gilad")
	if err != nil {
		t.Fatal(err)
	}
	if st.Target != "v1.0.0" || st.Leader != "node-2" {
		t.Errorf("start %+v", st)
	}
	st2 := h.wait("node-2")
	if st2.State != StateRolledBack || st2.Installed != "v1.0.0" || st2.Previous != "" {
		t.Fatalf("%s %+v", stepStates(st2), st2)
	}
	if h.c.deployedApp() != "1.0.0" || h.c.called("helm rollback sanset 1 ") != 1 {
		t.Errorf("deployed %s", h.c.deployedApp())
	}
	if n := len(st2.History); n != 2 || st2.History[1].Result != StateRolledBack || st2.History[1].To != "v1.0.0" {
		t.Errorf("history %+v", st2.History)
	}
}

func TestReleaseFilesNeedToken(t *testing.T) {
	h := newHarness(t)
	if _, err := h.upload("node-1", h.bundle("v1.2.0", bundleOpts{}), UploadOptions{}); err != nil {
		t.Fatal(err)
	}
	h.wait("node-1")
	base := "https://" + h.cfgs["node-1"].Peers["node-1"] + "/v1/releases/v1.2.0/"
	for _, c := range []struct {
		path, token string
		want        int
	}{
		{"release.json", "wrong", http.StatusUnauthorized},
		{"release.json", "", http.StatusUnauthorized},
		{"release.json", testToken, http.StatusOK},
		{"images.tar", testToken, http.StatusOK},
		{"status.json", testToken, http.StatusNotFound},
		{"../../status.json", testToken, http.StatusNotFound},
	} {
		if got := h.httpGet(t, base+c.path, c.token); got != c.want {
			t.Errorf("%s with %q: %d, want %d", c.path, c.token, got, c.want)
		}
	}
	// A peer that fetches with the wrong token gets nothing.
	a := h.agents["node-2"]
	a.tokMu.Lock()
	a.token, a.tokAt = "wrong", time.Now()
	a.tokMu.Unlock()
	err := a.stage(context.Background(), stageRequest{Version: "v1.3.0", From: "https://" + h.cfgs["node-1"].Peers["node-1"]})
	if err == nil || !strings.Contains(err.Error(), "token") {
		t.Errorf("fetch with wrong token: %v", err)
	}
}

func TestAgentRestartMidRun(t *testing.T) {
	h := newHarness(t)
	h.c.blockUpgrade = make(chan struct{})
	if _, err := h.upload("node-1", h.bundle("v1.2.0", bundleOpts{}), UploadOptions{By: "gilad"}); err != nil {
		t.Fatal(err)
	}
	<-h.c.upgradeBegan
	h.stop("node-1") // the agent dies during apply
	if st := h.c.status(t); st.State != StateRunning {
		t.Fatalf("before restart %+v", st)
	}
	ln, err := net.Listen("tcp", h.cfgs["node-1"].Peers["node-1"])
	if err != nil {
		t.Skip("port taken again:", err)
	}
	h.start("node-1", ln)
	st, err := h.client("node-1").Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.State != StateFailed || !strings.Contains(st.Error, "agent restarted during apply") || st.Step(StepApply).State != StepFailed {
		t.Fatalf("%s %+v", stepStates(*st), st)
	}
	if len(st.History) != 1 || st.History[0].Result != StateFailed {
		t.Errorf("history %+v", st.History)
	}
	time.Sleep(50 * time.Millisecond)
	if h.c.called("helm upgrade") != 1 {
		t.Error("retried after restart")
	}
	if _, held := h.c.leases["sanset-upgrade"]; held {
		t.Error("lock still held")
	}
}

func TestK3sNodeDoesNotComeBack(t *testing.T) {
	h := newHarness(t)
	h.c.k3sNext = "" // the restarted node stays down
	if _, err := h.upload("node-1", h.bundle("v1.2.0", bundleOpts{k3s: "v1.36.8+k3s1"}), UploadOptions{}); err != nil {
		t.Fatal(err)
	}
	st := h.wait("node-1")
	if st.State != StateFailed || st.Step(StepK3s).State != StepFailed || !strings.Contains(st.Error, "old k3s") {
		t.Fatalf("%s %+v", stepStates(st), st)
	}
	if h.c.called("helm upgrade") != 0 {
		t.Error("applied after k3s failed")
	}
	// The first node tried got its old binary back; no other node was touched.
	touched := 0
	for _, n := range h.names {
		if b, _ := os.ReadFile(h.cfgs[n].K3sBinary); string(b) != "old k3s" {
			t.Errorf("%s: k3s %q", n, b)
		}
		if h.c.called(n+": systemctl") > 0 {
			touched++
		}
	}
	if touched != 1 {
		t.Errorf("%d nodes restarted", touched)
	}
	// New binary and the restored old one are both relabelled.
	if got := h.c.called(": restorecon "); got != 2 {
		t.Errorf("restorecon %d times, want 2", got)
	}
}

// errRunner fails every command, like kubectl while k3s restarts.
type errRunner struct{}

func (errRunner) Run(context.Context, []byte, string, ...string) ([]byte, error) {
	return nil, &CmdError{Cmd: "k3s kubectl", Code: 1, Stderr: "connection refused"}
}

// A rotated token reaches a running agent; while the token cannot be read
// (k3s down) the last one stays in use.
func TestAgentTokenReread(t *testing.T) {
	f := filepath.Join(t.TempDir(), "token")
	write := func(s string) {
		if err := os.WriteFile(f, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("one")
	a := NewAgent(&AgentConfig{TokenFile: f, NodeName: "n1"}, errRunner{}, "v1.0.0")
	tok := func() string {
		t.Helper()
		s, err := a.Token(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if got := tok(); got != "one" {
		t.Fatalf("first read %q", got)
	}
	write("two")
	if got := tok(); got != "one" {
		t.Errorf("within the TTL %q, want the cached one", got)
	}
	a.tokAt = time.Now().Add(-2 * tokenTTL)
	if got := tok(); got != "two" {
		t.Errorf("after the TTL %q, want the rotated one", got)
	}
	os.Remove(f) // falls back to the Secret, which cannot be read now
	a.tokAt = time.Now().Add(-2 * tokenTTL)
	if got := tok(); got != "two" {
		t.Errorf("unreadable: %q, want the last one", got)
	}
}

// Helm 4 rolls back with server-side apply: the api's own ConfigMaps
// (incidents, memory, plans) conflict unless forced, and the old revision's
// copy would drop what was written since. Both found in the offline rig.
func TestRollbackKeepsAppData(t *testing.T) {
	h := newHarness(t)
	h.c.mu.Lock()
	h.c.unhealthy = "1.2.0"
	h.c.cms["sanset-incidents"] = map[string]string{"state": "{\"open\":[1]}"}
	h.c.mu.Unlock()
	if _, err := h.upload("node-1", h.bundle("v1.2.0", bundleOpts{}), UploadOptions{}); err != nil {
		t.Fatal(err)
	}
	st := h.wait("node-1")
	if st.State != StateRolledBack || !strings.Contains(st.Step(StepRollback).Detail, "incidents, memory and plans kept") {
		t.Fatalf("%s %+v", stepStates(st), st.Step(StepRollback))
	}
	if got := h.c.cms["sanset-incidents"]["state"]; got != "{\"open\":[1]}" {
		t.Errorf("incidents after rollback %q", got)
	}
}

// The chart also makes the views and migrations ConfigMaps (lookup, keep), so
// a helm rollback re-applies the old revision's copy of them too: saved team
// views and migration plans written since were lost on every rollback.
func TestRollbackKeepsViewsAndMigrations(t *testing.T) {
	h := newHarness(t)
	h.c.mu.Lock()
	h.c.unhealthy = "1.2.0"
	h.c.cms["sanset-views"] = map[string]string{"views.json": `{"views":[{"id":"v1"}]}`}
	h.c.cms["sanset-migrations"] = map[string]string{"migrations.json": `{"migrations":[{"id":"m1"}]}`}
	h.c.mu.Unlock()
	if _, err := h.upload("node-1", h.bundle("v1.2.0", bundleOpts{}), UploadOptions{}); err != nil {
		t.Fatal(err)
	}
	st := h.wait("node-1")
	if st.State != StateRolledBack {
		t.Fatalf("%s", stepStates(st))
	}
	if got := h.c.cms["sanset-views"]["views.json"]; got == "" {
		t.Errorf("views lost in the rollback")
	}
	if got := h.c.cms["sanset-migrations"]["migrations.json"]; got == "" {
		t.Errorf("migrations lost in the rollback")
	}
}

// After a failed rollback Helm has no deployed revision; the next upgrade
// must still go (it stopped at backup before, found in the offline rig).
func TestUpgradeOverFailedHelmRevision(t *testing.T) {
	h := newHarness(t)
	h.c.mu.Lock()
	for i := range h.c.revs {
		if h.c.revs[i].Status == "deployed" {
			h.c.revs[i].Status = "superseded"
		}
	}
	h.c.revs = append(h.c.revs, helmRevision{Revision: len(h.c.revs) + 1, Status: "failed", AppVersion: "1.1.0"})
	h.c.mu.Unlock()
	if _, err := h.upload("node-1", h.bundle("v1.2.0", bundleOpts{}), UploadOptions{}); err != nil {
		t.Fatal(err)
	}
	st := h.wait("node-1")
	if st.State != StateDone || !strings.Contains(st.Step(StepBackup).Detail, "upgrading over it") {
		t.Fatalf("%s %+v %+v", stepStates(st), st.Step(StepPreflight), st.Step(StepBackup))
	}
}

// The agent (or helm) killed in the middle of helm upgrade leaves a
// pending-upgrade revision; Helm then refuses every later upgrade and
// rollback "another operation is in progress". The agent clears it.
func TestUpgradeOverPendingHelmRevision(t *testing.T) {
	h := newHarness(t)
	h.c.mu.Lock()
	h.c.revs = append(h.c.revs, helmRevision{Revision: len(h.c.revs) + 1, Status: "pending-upgrade", AppVersion: "1.1.5"})
	h.c.mu.Unlock()
	if _, err := h.upload("node-1", h.bundle("v1.2.0", bundleOpts{}), UploadOptions{}); err != nil {
		t.Fatal(err)
	}
	st := h.wait("node-1")
	if st.State != StateDone {
		t.Fatalf("%s %+v", stepStates(st), st.Step(StepApply))
	}
}

// A pending revision made recently, before this run, may be a helm still
// running (another node, a manual helm): it is not deleted.
func TestFreshPendingHelmRevisionKept(t *testing.T) {
	h := newHarness(t)
	h.c.mu.Lock()
	h.c.revs = append(h.c.revs, helmRevision{Revision: len(h.c.revs) + 1, Status: "pending-upgrade", AppVersion: "1.1.5",
		Updated: time.Now().Add(-30 * time.Second).UTC().Format(time.RFC3339Nano)})
	n := len(h.c.revs)
	h.c.mu.Unlock()
	if _, err := h.upload("node-1", h.bundle("v1.2.0", bundleOpts{}), UploadOptions{}); err != nil {
		t.Fatal(err)
	}
	st := h.wait("node-1")
	if st.State == StateDone {
		t.Fatalf("upgraded over a helm that may still run")
	}
	h.c.mu.Lock()
	defer h.c.mu.Unlock()
	if len(h.c.revs) < n || h.c.revs[n-1].Status != "pending-upgrade" {
		t.Errorf("pending revision deleted: %+v", h.c.revs)
	}
}
