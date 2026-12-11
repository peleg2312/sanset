package upgrade

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The backup step saves the state ConfigMaps and the Secret names and keys,
// never a Secret value; every node lists it.
func TestStateBackupSavedOnUpgrade(t *testing.T) {
	h := newHarness(t)
	h.c.mu.Lock()
	h.c.cms["sanset-settings"] = map[string]string{"settings.yaml": "api:\n  triage:\n    marks: [{key: a, assigned: storage-team}]\n"}
	h.c.cms["sanset-incidents"] = map[string]string{"state": `{"open":[1]}`, "investigations": "[]"}
	h.c.cms["sanset-gamedays"] = map[string]string{"gamedays.json": "{}"}
	h.c.secrets["sanset-session"] = map[string]string{"key": base64.StdEncoding.EncodeToString([]byte("very-secret-session-key"))}
	h.c.mu.Unlock()
	if _, err := h.upload("node-1", h.bundle("v1.2.0", bundleOpts{}), UploadOptions{By: "gilad"}); err != nil {
		t.Fatal(err)
	}
	st := h.wait("node-1")
	if st.State != StateDone || !strings.Contains(st.Step(StepBackup).Detail, "Secret names (no values)") {
		t.Fatalf("%s %+v", stepStates(st), st.Step(StepBackup))
	}
	l, err := h.client("node-3").Backups(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Backups) != 1 || len(l.Errors) != 0 {
		t.Fatalf("backups %+v", l)
	}
	b := l.Backups[0]
	if b.Node != "node-1" || b.Kind != kindUpgrade || b.From != "v1.0.0" || b.Target != "v1.2.0" || b.By != "gilad" || b.EtcdSnapshot != "sanset-pre-v1.2.0" {
		t.Errorf("backup %+v", b)
	}
	for _, want := range []string{"settings", "incidents", "gamedays", "config"} {
		if !slices.Contains(b.ConfigMaps, want) {
			t.Errorf("configmaps %v lack %s", b.ConfigMaps, want)
		}
	}
	i := slices.IndexFunc(b.Secrets, func(s SecretRef) bool { return s.Name == "sanset-session" })
	if i < 0 || !slices.Equal(b.Secrets[i].Keys, []string{"key"}) {
		t.Errorf("secrets %+v", b.Secrets)
	}
	dir := filepath.Join(h.cfgs["node-1"].StateDir, "backups", b.ID)
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		raw, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		if strings.Contains(string(raw), "very-secret") || strings.Contains(string(raw), base64.StdEncoding.EncodeToString([]byte("very-secret-session-key"))) {
			t.Errorf("%s holds a secret value", e.Name())
		}
	}
	cms, err := readBackupState(dir)
	if err != nil || cms["incidents"]["state"] != `{"open":[1]}` || !strings.Contains(cms["settings"]["settings.yaml"], "storage-team") {
		t.Errorf("state %v %v", cms, err)
	}
}

func TestRestoreBackup(t *testing.T) {
	h := newHarness(t)
	h.c.mu.Lock()
	h.c.cms["sanset-plans"] = map[string]string{"plans.json": `["old"]`}
	h.c.mu.Unlock()
	if _, err := h.upload("node-1", h.bundle("v1.2.0", bundleOpts{}), UploadOptions{}); err != nil {
		t.Fatal(err)
	}
	if st := h.wait("node-1"); st.State != StateDone {
		t.Fatalf("%+v", st)
	}
	l, _ := h.client("node-1").Backups(context.Background())
	id := l.Backups[0].ID
	// Changed since the backup.
	h.c.mu.Lock()
	h.c.cms["sanset-settings"] = map[string]string{"settings.yaml": "# broken by hand\n"}
	h.c.cms["sanset-plans"] = map[string]string{"plans.json": `["new"]`}
	h.c.cms["sanset-config"] = map[string]string{"config.yaml": "changed: 1\n"}
	h.c.mu.Unlock()

	var ae *AgentError
	cases := []struct {
		name, id, node string
		code           int
	}{
		{"bad id", "../etc", "", http.StatusBadRequest},
		{"bad id name", "x1", "", http.StatusBadRequest},
		{"not on this node", id, "", http.StatusNotFound},
		{"unknown node", id, "node-9", http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := h.client("node-2").Restore(context.Background(), c.id, c.node, "gilad")
			if !errors.As(err, &ae) || ae.Code != c.code {
				t.Fatalf("err %v, want %d", err, c.code)
			}
		})
	}
	// While an upgrade holds the lock.
	h.c.mu.Lock()
	l2 := &kubeLease{}
	l2.Spec.HolderIdentity = "node-3#abcd"
	l2.Spec.LeaseDurationSeconds = 60
	l2.Spec.RenewTime = time.Now().UTC().Format(microTime)
	h.c.leases["sanset-upgrade"] = l2
	h.c.mu.Unlock()
	if _, err := h.client("node-1").Restore(context.Background(), id, "", "gilad"); !errors.As(err, &ae) || ae.Code != http.StatusConflict {
		t.Fatalf("locked: %v", err)
	}
	h.c.mu.Lock()
	delete(h.c.leases, "sanset-upgrade")
	h.c.mu.Unlock()

	// From node-2, for the backup on node-1.
	res, err := h.client("node-2").Restore(context.Background(), id, "node-1", "gilad")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(res.Restored, "settings") || !slices.Contains(res.Restored, "plans") || res.Saved == "" {
		t.Errorf("result %+v", res)
	}
	if got := h.c.cms["sanset-settings"]["settings.yaml"]; got != "# settings\n" {
		t.Errorf("settings %q", got)
	}
	if got := h.c.cms["sanset-plans"]["plans.json"]; got != `["old"]` {
		t.Errorf("plans %q", got)
	}
	if got := h.c.cms["sanset-config"]["config.yaml"]; got != "changed: 1\n" {
		t.Errorf("config.yaml was put back: %q", got)
	}
	if _, held := h.c.leases["sanset-upgrade"]; held {
		t.Error("lock not released")
	}
	// The state before the restore is a backup of its own: the restore can be undone.
	l, _ = h.client("node-1").Backups(context.Background())
	if len(l.Backups) != 2 || l.Backups[0].ID != res.Saved || l.Backups[0].Kind != "restore" || l.Backups[0].Target != id {
		t.Fatalf("after restore %+v", l.Backups)
	}
	cms, _ := readBackupState(filepath.Join(h.cfgs["node-1"].StateDir, "backups", res.Saved))
	if cms["settings"]["settings.yaml"] != "# broken by hand\n" {
		t.Errorf("state before restore %v", cms["settings"])
	}
	// Same again: nothing to put back.
	res2, err := h.client("node-1").Restore(context.Background(), id, "", "gilad")
	if err != nil || len(res2.Restored) != 0 || !strings.Contains(res2.Detail, "nothing to put back") {
		t.Errorf("again %+v %v", res2, err)
	}
}

func TestPruneBackups(t *testing.T) {
	cases := []struct {
		name string
		have []string
		also []string
		want []string
	}{
		{"under the cap", []string{"20261201T000000Z", "20261202T000000Z"}, nil, []string{"20261201T000000Z", "20261202T000000Z"}},
		{"oldest go", []string{"20261201T000000Z", "20261202T000000Z", "20261203T000000Z", "20261204T000000Z", "20261205T000000Z", "20261206T000000Z", "20261206T000000Z-2"}, nil,
			[]string{"20261203T000000Z", "20261204T000000Z", "20261205T000000Z", "20261206T000000Z", "20261206T000000Z-2"}},
		{"the restored one stays", []string{"20261201T000000Z", "20261202T000000Z", "20261203T000000Z", "20261204T000000Z", "20261205T000000Z", "20261206T000000Z"}, []string{"20261201T000000Z"},
			[]string{"20261201T000000Z", "20261202T000000Z", "20261203T000000Z", "20261204T000000Z", "20261205T000000Z", "20261206T000000Z"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, n := range c.have {
				os.Mkdir(filepath.Join(dir, n), 0o700)
			}
			pruneBackups(dir, keepBackups, c.also...)
			var got []string
			ents, _ := os.ReadDir(dir)
			for _, e := range ents {
				got = append(got, e.Name())
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("got %v want %v", got, c.want)
			}
		})
	}
}

// A backup from before state backups (settings.yaml only) is listed and restorable.
func TestOldBackupListed(t *testing.T) {
	a := NewAgent(&AgentConfig{NodeName: "n1", StateDir: t.TempDir()}, nil, "v1")
	dir := filepath.Join(a.backupsDir(), "20261101T080000Z")
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "settings.yaml"), []byte("# old\n"), 0o600)
	os.MkdirAll(filepath.Join(a.backupsDir(), "not-a-backup"), 0o700)
	l := a.localBackups()
	if len(l) != 1 || l[0].ID != "20261101T080000Z" || !slices.Equal(l[0].ConfigMaps, []string{"settings"}) || l[0].Taken == "" {
		t.Fatalf("%+v", l)
	}
	cms, err := readBackupState(dir)
	if err != nil || cms["settings"]["settings.yaml"] != "# old\n" {
		t.Errorf("%v %v", cms, err)
	}
}
