package upgrade

// Settings and state backups (docs/upgrades.md "Settings backups"). Every
// upgrade and rollback first saves SANset's own state ConfigMaps (the
// Settings overlay with triage and teams, sign-outs, plans, game days,
// advisories, interop, incidents with investigations, memory), config.yaml
// for reference and the names and keys of the release's Secrets (never their
// values) into the timestamped backup folder next to the etcd snapshot and
// Helm values. The last 5 are kept. A rollback puts the state back by
// itself; Settings > System lists the backups of every node and restores one.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// stateConfigMaps are SANset's own state, as <release>-<name>. Saved in
// every backup and put back by a restore. "settings" holds triage, teams
// and every Settings screen change; team-0..7 the triage store (docs/triage.md),
// migrations and views the migration tracker and team views.
var stateConfigMaps = []string{"settings", "signouts", "plans", "gamedays", "advisories", "interop", "incidents", "memory", "migrations", "views",
	"team-0", "team-1", "team-2", "team-3", "team-4", "team-5", "team-6", "team-7"}

// keepBackups is how many backup folders each node keeps.
const keepBackups = 5

// SecretRef is a Secret the release uses: its name and key names only.
type SecretRef struct {
	Name string   `json:"name"`
	Type string   `json:"type,omitempty"`
	Keys []string `json:"keys"`
}

// Backup describes one backup folder (backup.json in it).
type Backup struct {
	ID           string      `json:"id"` // folder name: UTC time, e.g. 20261211T101500Z
	Node         string      `json:"node"`
	Taken        string      `json:"taken"`
	Kind         string      `json:"kind"` // upgrade | rollback | restore
	From         string      `json:"from,omitempty"`
	Target       string      `json:"target,omitempty"`
	By           string      `json:"by,omitempty"`
	HelmRevision int         `json:"helm_revision,omitempty"`
	EtcdSnapshot string      `json:"etcd_snapshot,omitempty"`
	ConfigMaps   []string    `json:"configmaps"` // saved, by short name
	Secrets      []SecretRef `json:"secrets"`
}

// BackupList is GET /v1/backups.
type BackupList struct {
	Backups []Backup `json:"backups"` // newest first
	Errors  []string `json:"errors,omitempty"`
}

// RestoreResult is POST /v1/backups/{id}/restore.
type RestoreResult struct {
	Restored []string `json:"restored"`
	Saved    string   `json:"saved"` // the backup of the state just before
	Detail   string   `json:"detail"`
}

var backupID = regexp.MustCompile(`^\d{8}T\d{6}Z(-\d{1,3})?$`)

// newBackupDir makes a new, empty backup folder named by the time.
func (a *Agent) newBackupDir(now time.Time) (string, string, error) {
	base := now.UTC().Format("20060102T150405Z")
	for i := 1; i < 1000; i++ {
		id := base
		if i > 1 {
			id = fmt.Sprintf("%s-%d", base, i)
		}
		dir := filepath.Join(a.backupsDir(), id)
		if err := os.Mkdir(dir, 0o700); err == nil {
			return dir, id, nil
		} else if !errors.Is(err, os.ErrExist) {
			if err := os.MkdirAll(a.backupsDir(), 0o700); err != nil {
				return "", "", err
			}
			if err := os.Mkdir(dir, 0o700); err == nil {
				return dir, id, nil
			}
		}
	}
	return "", "", fmt.Errorf("no free backup folder for %s", base)
}

// saveState writes the state ConfigMaps (configmaps.json), the Secret names
// and keys (secrets.json) and backup.json into dir. It returns what it read.
func (a *Agent) saveState(ctx context.Context, dir string, meta Backup) (map[string]map[string]string, Backup, error) {
	cms := map[string]map[string]string{}
	for _, n := range append(slices.Clone(stateConfigMaps), "config") {
		m, err := a.kube.configMap(ctx, a.Cfg.Release+"-"+n)
		if err != nil {
			return nil, meta, fmt.Errorf("%s-%s: %w", a.Cfg.Release, n, err)
		}
		if m != nil {
			cms[n] = m
			meta.ConfigMaps = append(meta.ConfigMaps, n)
		}
	}
	refs, err := a.secretRefs(ctx)
	if err != nil {
		return nil, meta, fmt.Errorf("secret names: %w", err)
	}
	meta.Secrets = refs
	if meta.ConfigMaps == nil {
		meta.ConfigMaps = []string{}
	}
	for name, v := range map[string]any{"configmaps.json": cms, "secrets.json": refs, "backup.json": meta} {
		b, err := json.MarshalIndent(v, "", " ")
		if err != nil {
			return nil, meta, err
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			return nil, meta, err
		}
	}
	return cms, meta, nil
}

// secretRefs lists the Secrets in the namespace: names, types and key names.
// The values pass through memory only and are never written.
func (a *Agent) secretRefs(ctx context.Context) ([]SecretRef, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Type string            `json:"type"`
			Data map[string]string `json:"data"`
		} `json:"items"`
	}
	if _, err := a.kube.getJSON(ctx, &list, "get", "secrets", "-n", a.Cfg.Namespace); err != nil {
		return nil, err
	}
	out := []SecretRef{}
	for _, it := range list.Items {
		if it.Type == "helm.sh/release.v1" {
			continue // Helm's own release records
		}
		keys := slices.Sorted(maps.Keys(it.Data))
		if keys == nil {
			keys = []string{}
		}
		out = append(out, SecretRef{Name: it.Metadata.Name, Type: it.Type, Keys: keys})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// readBackupState is configmaps.json of a backup; for a backup from before
// state backups only settings.yaml is there.
func readBackupState(dir string) (map[string]map[string]string, error) {
	b, err := os.ReadFile(filepath.Join(dir, "configmaps.json"))
	if errors.Is(err, os.ErrNotExist) {
		s, err := os.ReadFile(filepath.Join(dir, "settings.yaml"))
		if err != nil {
			return nil, fmt.Errorf("backup %s holds no settings", filepath.Base(dir))
		}
		return map[string]map[string]string{"settings": {"settings.yaml": string(s)}}, nil
	}
	if err != nil {
		return nil, err
	}
	var m map[string]map[string]string
	return m, json.Unmarshal(b, &m)
}

// localBackups lists this node's backup folders, newest first.
func (a *Agent) localBackups() []Backup {
	ents, _ := os.ReadDir(a.backupsDir())
	out := []Backup{}
	for _, e := range ents {
		if !e.IsDir() || !backupID.MatchString(e.Name()) {
			continue
		}
		dir := filepath.Join(a.backupsDir(), e.Name())
		var b Backup
		if raw, err := os.ReadFile(filepath.Join(dir, "backup.json")); err == nil && json.Unmarshal(raw, &b) == nil {
			b.ID, b.Node = e.Name(), a.Cfg.NodeName
		} else { // from before state backups: settings.yaml only
			b = Backup{ID: e.Name(), Node: a.Cfg.NodeName, Kind: "upgrade", ConfigMaps: []string{}, Secrets: []SecretRef{}}
			if t, err := time.Parse("20060102T150405Z", strings.SplitN(e.Name(), "-", 2)[0]); err == nil {
				b.Taken = stamp(t)
			}
			if _, err := os.Stat(filepath.Join(dir, "settings.yaml")); err == nil {
				b.ConfigMaps = []string{"settings"}
			}
		}
		out = append(out, b)
	}
	sortBackups(out)
	return out
}

func sortBackups(b []Backup) {
	sort.SliceStable(b, func(i, j int) bool {
		if b[i].ID != b[j].ID {
			return b[i].ID > b[j].ID
		}
		return b[i].Node < b[j].Node
	})
}

// Backups lists the backups of every node (each node keeps those it took
// as the leader of a run). A node that does not answer is named in Errors.
func (a *Agent) Backups(ctx context.Context) BackupList {
	out := BackupList{Backups: a.localBackups()}
	nodes, err := a.kube.nodes(ctx)
	if err != nil {
		out.Errors = append(out.Errors, "nodes: "+err.Error())
		return out
	}
	for i := range nodes {
		n := &nodes[i]
		if n.Name() == a.Cfg.NodeName {
			continue
		}
		var l BackupList
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := a.call(cctx, a.addrFor(n), http.MethodGet, "/v1/backups?local=1", nil, &l)
		cancel()
		if err != nil {
			out.Errors = append(out.Errors, n.Name()+": "+err.Error())
			continue
		}
		out.Backups = append(out.Backups, l.Backups...)
	}
	sortBackups(out.Backups)
	return out
}

func (a *Agent) handleBackups(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("local") == "1" {
		writeJSON(w, http.StatusOK, BackupList{Backups: a.localBackups()})
		return
	}
	writeJSON(w, http.StatusOK, a.Backups(r.Context()))
}

func (a *Agent) handleRestore(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	q := r.URL.Query()
	node, by := q.Get("node"), q.Get("by")
	if !backupID.MatchString(id) {
		writeErr(w, http.StatusBadRequest, "no such backup")
		return
	}
	if node != "" && node != a.Cfg.NodeName {
		n, err := a.kube.node(r.Context(), node)
		if err != nil || n == nil {
			writeErr(w, http.StatusBadRequest, "no such node: "+node)
			return
		}
		var res RestoreResult
		if err := a.call(r.Context(), a.addrFor(n), http.MethodPost, "/v1/backups/"+id+"/restore?by="+url.QueryEscape(by), nil, &res); err != nil {
			writeErr(w, http.StatusBadGateway, node+": "+err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
		return
	}
	res, err := a.RestoreBackup(r.Context(), id, by)
	if err != nil {
		code := http.StatusBadRequest
		var he *httpError
		if errors.As(err, &he) {
			code = he.code
		}
		writeErr(w, code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// RestoreBackup puts the state ConfigMaps of backup id (on this node) back.
// It first saves the state as it is now (a backup of kind restore), so a
// restore can be undone, and checks that the installed version reads the
// Settings overlay. config.yaml is not put back: Helm values own it.
func (a *Agent) RestoreBackup(ctx context.Context, id, by string) (RestoreResult, error) {
	var res RestoreResult
	dir := filepath.Join(a.backupsDir(), id)
	if !backupID.MatchString(id) {
		return res, refuse(http.StatusBadRequest, "no such backup")
	}
	if _, err := os.Stat(dir); err != nil {
		return res, refuse(http.StatusNotFound, "backup %s is not on node %s", id, a.Cfg.NodeName)
	}
	saved, err := readBackupState(dir)
	if err != nil {
		return res, refuse(http.StatusBadRequest, "backup %s: %v", id, err)
	}
	if !a.tryBusy() {
		return res, refuse(http.StatusConflict, "an upgrade is running; restore when it ends")
	}
	defer a.setIdle()
	holder := holderID(a.Cfg.NodeName)
	if err := a.kube.lock(ctx, a.Cfg.LockName(), holder, a.Cfg.LeaseDuration); err != nil {
		if errors.Is(err, ErrLocked) {
			return res, refuse(http.StatusConflict, "%v", err)
		}
		return res, refuse(http.StatusServiceUnavailable, "cannot take the upgrade lock: %v", err)
	}
	defer a.kube.unlock(context.WithoutCancel(ctx), a.Cfg.LockName(), func(h string) bool { return h == holder })

	installed, _ := a.installed(ctx)
	if set, ok := saved["settings"]; ok && installed != "" {
		if rel, err := readManifest(a.releaseDir(installed)); err == nil && rel.Binary != "" {
			ov := set["settings.yaml"]
			bin := filepath.Join(a.releaseDir(installed), filepath.FromSlash(rel.Binary))
			if cr, msg, err := a.configCheckWith(ctx, bin, &ov); err == nil && cr == checkRejected {
				return RestoreResult{}, refuse(http.StatusBadRequest, "%s cannot read the settings in backup %s: %s", installed, id, msg)
			}
		}
	}

	ndir, nid, err := a.newBackupDir(time.Now())
	if err != nil {
		return res, err
	}
	if _, _, err := a.saveState(ctx, ndir, Backup{ID: nid, Node: a.Cfg.NodeName, Taken: stamp(time.Now()), Kind: "restore", From: installed, Target: id, By: by}); err != nil {
		os.RemoveAll(ndir)
		return res, fmt.Errorf("saving the state before the restore: %w", err)
	}
	res.Saved = nid
	var failed []string
	for _, n := range stateConfigMaps {
		m, ok := saved[n]
		if !ok {
			continue
		}
		name := a.Cfg.Release + "-" + n
		if cur, err := a.kube.configMap(ctx, name); err == nil && cur != nil && maps.Equal(cur, m) {
			continue
		}
		if err := a.kube.applyConfigMap(ctx, name, m); err != nil {
			failed = append(failed, n+": "+err.Error())
			continue
		}
		res.Restored = append(res.Restored, n)
	}
	pruneBackups(a.backupsDir(), keepBackups, id)
	if res.Restored == nil {
		res.Restored = []string{}
	}
	a.Log.Info("state restored from backup", "backup", id, "by", by, "restored", res.Restored, "saved_before", nid)
	if len(failed) > 0 {
		return res, fmt.Errorf("could not put back %s (the state before is in backup %s)", strings.Join(failed, ", "), nid)
	}
	switch len(res.Restored) {
	case 0:
		res.Detail = "nothing to put back: the state is the same as in backup " + id
	default:
		res.Detail = fmt.Sprintf("put back %s from backup %s; the state before is in backup %s. Pods read it within a minute.", strings.Join(res.Restored, ", "), id, nid)
	}
	return res, nil
}
