package api

// Settings and state backups on Settings > System (docs/upgrades.md,
// "Settings backups"). The node agents take one before every upgrade and
// rollback (Settings overlay with triage and teams, state ConfigMaps, the
// names and keys of the Secrets, never their values) and keep the last 5;
// a rollback puts the state back by itself. Here the api lists them (through
// the agent on its node, which asks the others) and asks for a restore.
// Restore is for admins (api.settings.editors), like upgrades.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// stateBackup mirrors upgrade.Backup.
type stateBackup struct {
	ID           string      `json:"id"`
	Node         string      `json:"node"`
	Taken        string      `json:"taken"`
	Kind         string      `json:"kind"` // upgrade | rollback | restore
	From         string      `json:"from,omitempty"`
	Target       string      `json:"target,omitempty"`
	By           string      `json:"by,omitempty"`
	HelmRevision int         `json:"helm_revision,omitempty"`
	EtcdSnapshot string      `json:"etcd_snapshot,omitempty"`
	ConfigMaps   []string    `json:"configmaps"`
	Secrets      []secretRef `json:"secrets"`
}

type secretRef struct {
	Name string   `json:"name"`
	Type string   `json:"type,omitempty"`
	Keys []string `json:"keys"`
}

type backupsResp struct {
	Backups    []stateBackup `json:"backups"`
	Errors     []string      `json:"errors,omitempty"`
	Enabled    bool          `json:"enabled"`
	Demo       bool          `json:"demo,omitempty"`
	CanRestore bool          `json:"can_restore"`
	Why        string        `json:"why,omitempty"`
	ReadError  string        `json:"read_error,omitempty"`
}

type restoreResp struct {
	Restored []string `json:"restored"`
	Saved    string   `json:"saved"`
	Detail   string   `json:"detail"`
}

var stateBackupID = regexp.MustCompile(`^\d{8}T\d{6}Z(-\d{1,3})?$`)

func (s *Server) getBackups(w http.ResponseWriter, r *http.Request) {
	u := s.upgradeConf()
	can, why, _ := s.canUpgrade(r, u)
	out := backupsResp{Backups: []stateBackup{}, Enabled: u.Enabled, Demo: u.Demo, CanRestore: can, Why: why}
	if !u.Enabled {
		writeJSON(w, out)
		return
	}
	if u.Demo {
		out.Backups = u.fakeBackups().snapshot()
		writeJSON(w, out)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	req, err := u.agentRequest(ctx, http.MethodGet, "/v1/backups", nil)
	if err == nil {
		var resp *http.Response
		if resp, err = u.do(req); err == nil {
			defer resp.Body.Close()
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			switch {
			case resp.StatusCode == http.StatusNotFound:
				err = errors.New("the upgrade agent on this node is older and keeps no settings backups yet")
			case resp.StatusCode/100 != 2:
				err = errors.New(agentMessage(b, resp.Status))
			default:
				var l struct {
					Backups []stateBackup `json:"backups"`
					Errors  []string      `json:"errors"`
				}
				if err = json.Unmarshal(b, &l); err == nil {
					out.Backups, out.Errors = l.Backups, l.Errors
				}
			}
		} else {
			err = fmt.Errorf("the upgrade agent on this node does not answer: %w", err)
		}
	}
	if err != nil {
		out.ReadError = err.Error()
	}
	if out.Backups == nil {
		out.Backups = []stateBackup{}
	}
	writeJSON(w, out)
}

func (s *Server) postRestore(w http.ResponseWriter, r *http.Request) {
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
	var body struct {
		Node string `json:"node"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("send JSON: {\"node\": \"...\"}"))
		return
	}
	id := r.PathValue("id")
	if !stateBackupID.MatchString(id) {
		writeErr(w, http.StatusBadRequest, errors.New("no such backup"))
		return
	}
	if u.Demo {
		res, err := u.fakeBackups().restore(id, body.Node, user)
		if err != nil {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		slog.Info("settings restore asked (demo)", "user", user, "backup", id)
		writeJSON(w, res)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	q := url.Values{"by": {user}}
	if body.Node != "" {
		q.Set("node", body.Node)
	}
	req, err := u.agentRequest(ctx, http.MethodPost, "/v1/backups/"+id+"/restore?"+q.Encode(), nil)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	resp, err := u.do(req)
	if err != nil {
		slog.Error("settings restore failed", "user", user, "backup", id, "err", err)
		writeErr(w, http.StatusBadGateway, fmt.Errorf("the upgrade agent on this node does not answer: %w", err))
		return
	}
	defer resp.Body.Close()
	slog.Info("settings restore asked", "user", user, "backup", id, "node", body.Node, "agent_status", resp.StatusCode)
	relayAgent(w, resp)
}

// fakeBackups: the demo's backups, one per upgrade in the demo history.
type fakeBackups struct {
	mu   sync.Mutex
	list []stateBackup
	now  func() time.Time
}

var demoBackups sync.Map // *UpgradeConf -> *fakeBackups

func (u *UpgradeConf) fakeBackups() *fakeBackups {
	if f, ok := demoBackups.Load(u); ok {
		return f.(*fakeBackups)
	}
	now := u.now
	if now == nil {
		now = time.Now
	}
	t := now().UTC()
	secrets := []secretRef{
		{Name: "sanset-session", Type: "Opaque", Keys: []string{"key"}},
		{Name: "sanset-upgrade", Type: "Opaque", Keys: []string{"token"}},
		{Name: "sanset-credentials", Type: "Opaque", Keys: []string{"aria-password", "mds-password", "unisphere-password"}},
		{Name: "sanset-vmauth-auth", Type: "Opaque", Keys: []string{"grafana", "sanset"}},
	}
	cms := []string{"settings", "signouts", "plans", "gamedays", "advisories", "interop", "incidents", "memory", "config"}
	mk := func(d time.Duration, kind, from, to, by string, rev int) stateBackup {
		at := t.Add(-d)
		return stateBackup{ID: at.Format("20060102T150405Z"), Node: "node-1", Taken: at.Format(time.RFC3339), Kind: kind, From: from, Target: to, By: by,
			HelmRevision: rev, EtcdSnapshot: "sanset-pre-" + to, ConfigMaps: cms, Secrets: secrets}
	}
	day := 24 * time.Hour
	f := &fakeBackups{now: now, list: []stateBackup{
		mk(18*day+20*time.Minute, "upgrade", "v0.9.0", "v1.0.0", "admin", 7),
		mk(53*day, "upgrade", "v0.8.1", "v0.9.0", "storage-ops", 5),
		mk(55*day+2*time.Hour, "upgrade", "v0.8.1", "v0.9.0", "storage-ops", 4),
		mk(97*day, "upgrade", "v0.8.0", "v0.8.1", "admin", 3),
	}}
	got, _ := demoBackups.LoadOrStore(u, f)
	return got.(*fakeBackups)
}

func (f *fakeBackups) snapshot() []stateBackup {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]stateBackup{}, f.list...)
}

func (f *fakeBackups) restore(id, node, user string) (restoreResp, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	found := false
	for _, b := range f.list {
		if b.ID == id && (node == "" || node == b.Node) {
			found = true
		}
	}
	if !found {
		return restoreResp{}, fmt.Errorf("backup %s is not on %s", id, firstNonEmpty(node, "this node"))
	}
	at := f.now().UTC()
	saved := stateBackup{ID: at.Format("20060102T150405Z"), Node: firstNonEmpty(node, "node-1"), Taken: at.Format(time.RFC3339), Kind: "restore",
		From: "v1.0.0", Target: id, By: user, ConfigMaps: f.list[0].ConfigMaps, Secrets: f.list[0].Secrets}
	f.list = append([]stateBackup{saved}, f.list...)
	if len(f.list) > 5 {
		f.list = f.list[:5]
	}
	return restoreResp{Restored: []string{"settings", "plans"}, Saved: saved.ID,
		Detail: fmt.Sprintf("put back settings, plans from backup %s; the state before is in backup %s. Pods read it within a minute (demo: nothing changed).", id, saved.ID)}, nil
}
