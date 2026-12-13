package upgrade

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// UploadOptions are the query parameters of POST /v1/upload.
type UploadOptions struct {
	By             string // who asked (shown in status and history)
	AllowDowngrade bool   // support only: install an older version
	Force          bool   // skip the min_upgrade_from rule
}

// skipped is returned by a step that had nothing to do.
type skipped string

func (s skipped) Error() string { return string(s) }

// httpError carries the HTTP code for a refused start.
type httpError struct {
	code int
	msg  string
	keep bool // the file was fine; only this moment or this path refused it
}

func (e *httpError) Error() string { return e.msg }

func refuseKeep(code int, format string, a ...any) error {
	e := refuse(code, format, a...).(*httpError)
	e.keep = true
	return e
}

func refuse(code int, format string, a ...any) error {
	return &httpError{code: code, msg: fmt.Sprintf(format, a...)}
}

func (a *Agent) tryBusy() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.busy {
		return false
	}
	a.busy = true
	return true
}

func (a *Agent) setIdle() {
	a.mu.Lock()
	a.busy = false
	a.mu.Unlock()
}

func (a *Agent) isBusy() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.busy
}

// loadShared refreshes the in-memory status from the ConfigMap (history,
// installed version) before a run starts. The caller has made the agent busy.
func (a *Agent) loadShared(ctx context.Context) {
	st, err := a.readShared(ctx)
	if err != nil || st == nil {
		st = a.readLocal()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if st != nil {
		a.st = *st
	}
	if a.st.Installed == "" {
		b, _ := os.ReadFile(filepath.Join(a.Cfg.StateDir, "installed"))
		a.st.Installed = strings.TrimSpace(string(b))
	}
}

func (a *Agent) handleUpload(w http.ResponseWriter, r *http.Request) {
	if a.isBusy() {
		writeErr(w, http.StatusConflict, "an upgrade is already running")
		return
	}
	// Refuse before a big file is sent when another node leads.
	if l, err := a.kube.lease(r.Context(), a.Cfg.LockName()); err == nil && l != nil && !l.expired(time.Now()) {
		writeErr(w, http.StatusConflict, fmt.Sprintf("%v on %s", ErrLocked, holderNode(l.Spec.HolderIdentity)))
		return
	}
	q := r.URL.Query()
	opt := UploadOptions{By: q.Get("by"), AllowDowngrade: boolParam(q.Get("allow_downgrade")), Force: boolParam(q.Get("force"))}
	f, err := os.CreateTemp(a.incomingDir(), "upload-*.part")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer os.Remove(f.Name())
	guard, err := newDiskGuard(f, a.incomingDir())
	if err == nil {
		_, err = io.Copy(guard, http.MaxBytesReader(w, r.Body, a.Cfg.MaxUpload))
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the file is larger than %d bytes", a.Cfg.MaxUpload))
			return
		}
		var full *DiskFullError
		if errors.As(err, &full) {
			writeErr(w, http.StatusInsufficientStorage, full.Error())
			return
		}
		writeErr(w, http.StatusBadRequest, "upload: "+err.Error())
		return
	}
	a.startFrom(w, r, f.Name(), opt)
}

func (a *Agent) startFrom(w http.ResponseWriter, r *http.Request, file string, opt UploadOptions) (kept bool) {
	st, err := a.StartUpgrade(r.Context(), file, opt)
	if err != nil {
		code := http.StatusBadRequest
		var he *httpError
		if errors.As(err, &he) {
			code = he.code
		}
		writeErr(w, code, err.Error())
		return he != nil && he.keep
	}
	writeJSON(w, http.StatusAccepted, st)
	return false
}

// --- upload in parts -------------------------------------------------------
//
// A 400 MB file in one request is lost to any drop on the way (a slow or
// flaky link, a reset, a refusal the browser cannot read while it sends).
// The UI sends it in parts instead: each part is a short request that is
// tried again on its own, and a new try goes on from what the agent has.
//   GET  /v1/upload/parts/{id}           {"size": bytes held}
//   PUT  /v1/upload/parts/{id}?offset=N  appends the body when N is the size held (else 409 with the size)
//   POST /v1/upload/parts/{id}/finish?size=N&by=  checks the size and starts the upgrade
// Parts live in incoming/ (cleared at agent start) and are removed on finish.

// MaxPartBytes is the largest part of an upload in parts (the UI sends 8 MiB).
const MaxPartBytes = 64 << 20

var partID = regexp.MustCompile(`^[a-f0-9]{16,64}$`)

func (a *Agent) partFile(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !partID.MatchString(id) {
		writeErr(w, http.StatusBadRequest, "bad upload id")
		return "", false
	}
	return filepath.Join(a.incomingDir(), "parts-"+id), true
}

func (a *Agent) handlePartSize(w http.ResponseWriter, r *http.Request) {
	p, ok := a.partFile(w, r)
	if !ok {
		return
	}
	a.partsMu.Lock()
	defer a.partsMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]int64{"size": fileSize(p)})
}

func (a *Agent) handlePart(w http.ResponseWriter, r *http.Request) {
	p, ok := a.partFile(w, r)
	if !ok {
		return
	}
	if a.isBusy() {
		writeErr(w, http.StatusConflict, "an upgrade is already running")
		return
	}
	off, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	if err != nil || off < 0 {
		writeErr(w, http.StatusBadRequest, "offset is missing")
		return
	}
	a.partsMu.Lock()
	defer a.partsMu.Unlock()
	have := fileSize(p)
	if off != have {
		writeJSON(w, http.StatusConflict, map[string]any{"error": fmt.Sprintf("this node holds %d bytes of the file, not %d", have, off), "size": have})
		return
	}
	if r.ContentLength > MaxPartBytes || off+max(r.ContentLength, 0) > a.Cfg.MaxUpload {
		writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the part or the file is too large (parts up to %d bytes, files up to %d)", int64(MaxPartBytes), a.Cfg.MaxUpload))
		return
	}
	if err := diskRoom(a.incomingDir(), max(r.ContentLength, 0)); err != nil {
		writeErr(w, http.StatusInsufficientStorage, err.Error())
		return
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	// A part cut short is not kept: the next try sends it whole again.
	n, err := io.Copy(f, http.MaxBytesReader(w, r.Body, MaxPartBytes))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && r.ContentLength >= 0 && n != r.ContentLength {
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		os.Truncate(p, have)
		writeErr(w, http.StatusBadRequest, "part: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"size": have + n})
}

func (a *Agent) handlePartsFinish(w http.ResponseWriter, r *http.Request) {
	p, ok := a.partFile(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	size, _ := strconv.ParseInt(q.Get("size"), 10, 64)
	a.partsMu.Lock()
	have := fileSize(p)
	if have == 0 || have != size {
		a.partsMu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{"error": fmt.Sprintf("this node holds %d bytes of the file, not %d", have, size), "size": have})
		return
	}
	// Taken out of the parts, so a late part try cannot change it.
	done := p + ".done"
	err := os.Rename(p, done)
	a.partsMu.Unlock()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	kept := a.startFrom(w, r, done, UploadOptions{By: q.Get("by"), AllowDowngrade: boolParam(q.Get("allow_downgrade")), Force: boolParam(q.Get("force"))})
	if kept {
		// Refused for a reason that can pass (busy, lock, downgrade not yet
		// allowed): put the assembled file back so finish can be asked again
		// without sending 400 MB again.
		a.partsMu.Lock()
		if fileSize(p) == 0 {
			os.Rename(done, p)
		}
		a.partsMu.Unlock()
	}
	os.Remove(done)
}

// handleUploadCheck answers, before a file is sent, whether an upload of
// size bytes would be taken: GET /v1/upload/check?size=N. An upload that is
// refused only answers once the browser has sent part of the file, and the
// browser then sees a dropped connection instead of the reason; the UI asks
// here first. Each reason is the one handleUpload would give.
func (a *Agent) handleUploadCheck(w http.ResponseWriter, r *http.Request) {
	size, _ := strconv.ParseInt(r.URL.Query().Get("size"), 10, 64)
	if code, msg := a.uploadCheck(r.Context(), size); code != 0 {
		writeErr(w, code, msg)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *Agent) uploadCheck(ctx context.Context, size int64) (int, string) {
	if a.isBusy() {
		return http.StatusConflict, "an upgrade is already running"
	}
	if l, err := a.kube.lease(ctx, a.Cfg.LockName()); err == nil && l != nil && !l.expired(time.Now()) {
		return http.StatusConflict, fmt.Sprintf("%v on %s", ErrLocked, holderNode(l.Spec.HolderIdentity))
	}
	if size > a.Cfg.MaxUpload {
		return http.StatusRequestEntityTooLarge, fmt.Sprintf("the file is larger than %d bytes", a.Cfg.MaxUpload)
	}
	if _, err := a.keys(); err != nil {
		return http.StatusInternalServerError, err.Error()
	}
	// The file and its unpacked copy are both on this disk for a while.
	if err := diskRoom(a.incomingDir(), 2*size); err != nil {
		return http.StatusInsufficientStorage, err.Error()
	}
	return 0, ""
}

func boolParam(s string) bool {
	b, _ := strconv.ParseBool(s)
	return b
}

// StartUpgrade verifies an upgrade file and, when it may be installed,
// starts the upgrade in the background with this agent leading. Nothing
// is changed when it returns an error.
func (a *Agent) StartUpgrade(ctx context.Context, file string, opt UploadOptions) (Status, error) {
	keys, err := a.keys()
	if err != nil {
		return Status{}, refuse(http.StatusInternalServerError, "%v", err)
	}
	tmp := filepath.Join(a.releasesDir(), ".new-"+randHex(4))
	rel, err := open(file, tmp, keys, true) // on the node: keep disk for k3s and etcd
	if err != nil {
		return Status{}, refuse(http.StatusBadRequest, "refused: %v", err)
	}
	placed := false
	defer func() {
		if !placed {
			os.RemoveAll(tmp)
		}
	}()
	_, signer, _ := VerifyManifest(tmp, keys)

	if !a.tryBusy() {
		return Status{}, refuseKeep(http.StatusConflict, "an upgrade is already running")
	}
	started := false
	defer func() {
		if !started {
			a.setIdle()
		}
	}()
	a.loadShared(ctx)
	a.mu.Lock()
	installed, previous := a.st.Installed, a.st.Previous
	a.mu.Unlock()
	if err := CheckPath(installed, rel, opt.AllowDowngrade, opt.Force); err != nil {
		return Status{}, refuseKeep(http.StatusBadRequest, "refused: %v", err)
	}
	holder := holderID(a.Cfg.NodeName)
	if err := a.kube.lock(ctx, a.Cfg.LockName(), holder, a.Cfg.LeaseDuration); err != nil {
		if errors.Is(err, ErrLocked) {
			return Status{}, refuseKeep(http.StatusConflict, "%v", err)
		}
		return Status{}, refuseKeep(http.StatusServiceUnavailable, "cannot take the upgrade lock: %v", err)
	}

	dir := a.releaseDir(rel.Version)
	os.RemoveAll(dir)
	if err := os.Rename(tmp, dir); err != nil {
		a.kube.unlock(ctx, a.Cfg.LockName(), func(h string) bool { return h == holder })
		return Status{}, refuse(http.StatusInternalServerError, "%v", err)
	}
	placed = true

	detail := fmt.Sprintf("signed by key %s; %s to %s", signer, orNone(installed), rel.Version)
	if msg, err := a.selfUpdate(rel, dir); err != nil {
		detail += "; agent not updated: " + err.Error()
	} else if msg != "" {
		detail += "; " + msg
	}
	now := stamp(time.Now())
	a.update(func(s *Status) {
		s.Installed, s.Previous = installed, previous
		s.State, s.Target, s.By, s.Leader = StateRunning, rel.Version, opt.By, a.Cfg.NodeName
		s.Started, s.Finished, s.Error = now, "", ""
		s.Nodes = nil
		s.Steps = newSteps(UpgradeSteps)
		v := s.Step(StepVerify)
		v.State, v.Detail, v.Started, v.Finished = StepDone, detail, now, now
	})
	run := &run{a: a, kind: kindUpgrade, rel: rel, dir: dir, from: installed, target: rel.Version, by: opt.By, holder: holder, begun: time.Now()}
	started = true
	go run.upgrade(a.ctx)
	a.Log.Info("upgrade started", "from", installed, "to", rel.Version, "by", opt.By)
	return a.Status(ctx), nil
}

func orNone(v string) string {
	if v == "" {
		return "(none)"
	}
	return v
}

func newSteps(names []string) []Step {
	out := make([]Step, len(names))
	for i, n := range names {
		out[i] = Step{Name: n, State: StepPending}
	}
	return out
}

func (a *Agent) handleRollback(w http.ResponseWriter, r *http.Request) {
	st, err := a.StartRollback(r.Context(), r.URL.Query().Get("by"))
	if err != nil {
		code := http.StatusBadRequest
		var he *httpError
		if errors.As(err, &he) {
			code = he.code
		}
		writeErr(w, code, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, st)
}

// StartRollback goes back to the previous version (Helm rollback to its
// revision; its images are still on the nodes).
func (a *Agent) StartRollback(ctx context.Context, by string) (Status, error) {
	if !a.tryBusy() {
		return Status{}, refuse(http.StatusConflict, "an upgrade is already running")
	}
	started := false
	defer func() {
		if !started {
			a.setIdle()
		}
	}()
	a.loadShared(ctx)
	a.mu.Lock()
	installed, previous := a.st.Installed, a.st.Previous
	a.mu.Unlock()
	holder := holderID(a.Cfg.NodeName)
	if err := a.kube.lock(ctx, a.Cfg.LockName(), holder, a.Cfg.LeaseDuration); err != nil {
		if errors.Is(err, ErrLocked) {
			return Status{}, refuse(http.StatusConflict, "%v", err)
		}
		return Status{}, refuse(http.StatusServiceUnavailable, "cannot take the upgrade lock: %v", err)
	}
	if previous == "" {
		a.kube.unlock(ctx, a.Cfg.LockName(), func(h string) bool { return h == holder })
		return Status{}, refuse(http.StatusBadRequest, "there is no previous version to go back to")
	}
	now := stamp(time.Now())
	a.update(func(s *Status) {
		s.State, s.Target, s.By, s.Leader = StateRunning, previous, by, a.Cfg.NodeName
		s.Started, s.Finished, s.Error = now, "", ""
		s.Nodes = nil
		s.Steps = newSteps(RollbackSteps)
	})
	run := &run{a: a, kind: kindRollback, from: installed, target: previous, by: by, holder: holder, begun: time.Now()}
	// Helm from either version's files when they are here.
	for _, v := range []string{previous, installed} {
		if rel, err := readManifest(a.releaseDir(v)); err == nil && rel.Helm != "" {
			run.rel, run.dir = rel, a.releaseDir(v)
			break
		}
	}
	started = true
	go run.rollbackManual(a.ctx)
	a.Log.Info("rollback started", "from", installed, "to", previous, "by", by)
	return a.Status(ctx), nil
}

// --- the run ------------------------------------------------------------------

const (
	kindUpgrade  = "upgrade"
	kindRollback = "rollback"
)

type run struct {
	a      *Agent
	kind   string
	rel    *Release // the new release (upgrade); any release with bin/helm (rollback)
	dir    string
	from   string // installed when the run started
	target string
	by     string

	holder string    // upgrade lock holder id
	begun  time.Time // when this run started: a pending revision made after it is from a helm of this run

	nodes       []kubeNode
	infos       map[string]NodeInfo
	savedRev    int
	settings    string
	hadSettings bool
	backupCMs   map[string]map[string]string // state ConfigMaps saved by backup, by short name
	err         error
}

type stepFunc func(context.Context) (string, error)

func (r *run) helm() *helm {
	bin := r.a.Cfg.Helm
	if r.rel != nil && r.rel.Helm != "" {
		bin = filepath.Join(r.dir, filepath.FromSlash(r.rel.Helm))
	}
	return &helm{run: r.a.Exec, bin: bin, release: r.a.Cfg.Release, ns: r.a.Cfg.Namespace}
}

func (r *run) upgrade(ctx context.Context) {
	defer r.idleIfStopped(ctx)
	stop := r.a.keepLock(ctx, r.holder)
	defer stop()
	steps := []struct {
		name string
		fn   stepFunc
	}{
		{StepPreflight, r.preflight},
		{StepStage, r.stage},
		{StepBackup, r.backup},
		{StepK3s, r.k3s},
		{StepApply, r.apply},
		{StepHealth, func(ctx context.Context) (string, error) { return r.health(ctx, imageTag(r.rel, r.target)) }},
	}
	for _, s := range steps {
		if r.step(ctx, s.name, s.fn) {
			continue
		}
		if ctx.Err() != nil {
			return // agent stopping: the restart marks the run failed
		}
		if s.name == StepApply || s.name == StepHealth {
			r.rollbackAuto(ctx)
			return
		}
		r.finish(StateFailed)
		return
	}
	r.finish(StateDone)
}

func (r *run) rollbackManual(ctx context.Context) {
	defer r.idleIfStopped(ctx)
	stop := r.a.keepLock(ctx, r.holder)
	defer stop()
	tag := r.target
	if rel, err := readManifest(r.a.releaseDir(r.target)); err == nil {
		tag = imageTag(rel, r.target)
	}
	steps := []struct {
		name string
		fn   stepFunc
	}{
		{StepBackup, r.backup},
		{StepRollback, r.helmRollbackTo},
		{StepHealth, func(ctx context.Context) (string, error) { return r.health(ctx, tag) }},
	}
	for _, s := range steps {
		if !r.step(ctx, s.name, s.fn) {
			if ctx.Err() == nil {
				r.finish(StateFailed)
			}
			return
		}
	}
	r.finish(StateRolledBack)
}

// step runs one step and records it. It returns false when the step failed.
func (r *run) step(ctx context.Context, name string, fn stepFunc) bool {
	r.a.update(func(s *Status) {
		if p := s.Step(name); p != nil {
			p.State, p.Started, p.Detail = StepRunning, stamp(time.Now()), ""
		} else {
			s.Steps = append(s.Steps, Step{Name: name, State: StepRunning, Started: stamp(time.Now())})
		}
	})
	r.a.Log.Info("step", "name", name)
	detail, err := fn(ctx)
	if ctx.Err() != nil {
		return false
	}
	state := StepDone
	var sk skipped
	switch {
	case errors.As(err, &sk):
		state, detail = StepSkipped, string(sk)
	case err != nil:
		state, detail = StepFailed, err.Error()
		r.err = fmt.Errorf("%s: %w", name, err)
		r.a.Log.Error("step failed", "name", name, "err", err)
	}
	r.a.update(func(s *Status) {
		if p := s.Step(name); p != nil {
			p.State, p.Detail, p.Finished = state, detail, stamp(time.Now())
		}
	})
	return state != StepFailed
}

// detail shows progress inside a running step.
func (r *run) detail(name, text string) {
	r.a.update(func(s *Status) {
		if p := s.Step(name); p != nil {
			p.Detail = text
		}
	})
}

// finish records the end of the run. Order matters: old files go first,
// then the final status together with "not busy", then the lock.
func (r *run) finish(state string) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if state == StateDone && r.kind == kindUpgrade {
		prev := r.from
		if prev == r.target { // a repair keeps the version before it
			r.a.mu.Lock()
			prev = r.a.st.Previous
			r.a.mu.Unlock()
		}
		keep := []string{r.target}
		if prev != "" && r.a.Cfg.KeepCount > 1 {
			keep = append(keep, prev)
		}
		r.pruneAll(ctx, keep)
	}
	now := stamp(time.Now())
	r.a.updateIdle(func(s *Status) {
		s.State, s.Finished = state, now
		if r.err != nil {
			s.Error = r.err.Error()
		}
		switch {
		case r.kind == kindUpgrade && state == StateDone:
			if s.Installed != r.target {
				s.Previous = s.Installed
			}
			s.Installed = r.target
		case r.kind == kindRollback && state == StateRolledBack:
			s.Installed, s.Previous = r.target, ""
		}
		s.addHistory(HistoryEntry{From: r.from, To: r.target, Result: state, At: now, By: r.by})
	}, true)
	if err := r.a.kube.unlock(ctx, r.a.Cfg.LockName(), func(h string) bool { return h == r.holder }); err != nil {
		r.a.Log.Warn("unlock", "err", err)
	}
	r.a.Log.Info("run finished", "kind", r.kind, "state", state, "target", r.target)
}

// idleIfStopped frees the agent when the run ended because the agent is
// stopping; the status stays "running" so the restart marks it failed.
func (r *run) idleIfStopped(ctx context.Context) {
	if ctx.Err() != nil {
		r.a.setIdle()
	}
}

// pruneAll drops older versions' files on every node (best effort).
func (r *run) pruneAll(ctx context.Context, keep []string) {
	for _, n := range r.nodes {
		if err := r.a.call(ctx, r.a.addrFor(&n), http.MethodPost, "/v1/prune", pruneRequest{Keep: keep}, nil); err != nil {
			r.a.Log.Warn("prune", "node", n.Name(), "err", err)
		}
	}
}

// keepLock renews the upgrade Lease while a run goes on.
func (a *Agent) keepLock(ctx context.Context, holder string) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(max(a.Cfg.LeaseDuration/3, 10*time.Millisecond))
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := a.kube.lock(ctx, a.Cfg.LockName(), holder, a.Cfg.LeaseDuration); err != nil && ctx.Err() == nil {
					a.Log.Warn("renew upgrade lock", "err", err)
				}
			}
		}
	}()
	return func() { cancel(); <-done }
}

// --- steps ----------------------------------------------------------------------

func (r *run) preflight(ctx context.Context) (string, error) {
	nodes, err := r.a.kube.nodes(ctx)
	if err != nil {
		return "", fmt.Errorf("cannot list nodes: %w", err)
	}
	r.nodes = nodes
	var bad []string
	for _, n := range nodes {
		if !n.Ready() {
			bad = append(bad, n.Name())
		}
	}
	if len(bad) > 0 {
		return "", fmt.Errorf("nodes not Ready: %s", strings.Join(bad, ", "))
	}
	if r.self() == nil {
		return "", fmt.Errorf("this node (%s) is not in the cluster; set node_name", r.a.Cfg.NodeName)
	}

	r.detail(StepPreflight, "asking the agents")
	infos, errs := r.forNodes(ctx, 15*time.Second, func(ctx context.Context, n *kubeNode) (NodeInfo, error) {
		var info NodeInfo
		err := r.a.call(ctx, r.a.addrFor(n), http.MethodGet, "/v1/node", nil, &info)
		return info, err
	})
	r.setNodes(infos)
	if len(errs) > 0 {
		return "", fmt.Errorf("agents not answering: %s", strings.Join(errs, "; "))
	}

	pods, err := r.a.kube.pods(ctx, r.a.Cfg.Release)
	if err != nil {
		return "", fmt.Errorf("cannot list pods: %w", err)
	}
	ready := 0
	for _, p := range pods {
		switch {
		case p.done():
		case p.Ready():
			ready++
		default:
			bad = append(bad, p.Metadata.Name)
		}
	}
	if len(bad) > 0 {
		return "", fmt.Errorf("pods not ready: %s", strings.Join(bad, ", "))
	}

	need := (dirSize(r.dir) + fileSize(filepath.Join(r.dir, filepath.FromSlash(r.rel.Images)))) * 12 / 10
	for _, n := range nodes {
		if f := infos[n.Name()].Free; f >= 0 && f < need {
			bad = append(bad, fmt.Sprintf("%s has %s free, needs %s", n.Name(), gb(f), gb(need)))
		}
	}
	if len(bad) > 0 {
		return "", fmt.Errorf("not enough disk: %s", strings.Join(bad, "; "))
	}
	if err := r.a.kube.etcdReady(ctx); err != nil {
		return "", fmt.Errorf("etcd not healthy: %w", err)
	}

	r.detail(StepPreflight, "checking config and settings with the new version")
	cfgMsg := "config check skipped: the release has no binary"
	if r.rel.Binary != "" {
		res, msg, err := r.a.configCheck(ctx, filepath.Join(r.dir, filepath.FromSlash(r.rel.Binary)))
		switch {
		case err != nil:
			return "", fmt.Errorf("config check: %w", err)
		case res == checkRejected:
			return "", fmt.Errorf("%s cannot read the current settings: %s", r.target, msg)
		case res == checkSkipped:
			cfgMsg = "config check skipped: " + r.target + " has no config check"
		default:
			cfgMsg = "config and settings read by " + r.target
		}
	}
	return fmt.Sprintf("%d nodes Ready, agents answer, %d pods ready, disk and etcd ok; %s", len(nodes), ready, cfgMsg), nil
}

func (r *run) self() *kubeNode {
	for i := range r.nodes {
		if r.nodes[i].Name() == r.a.Cfg.NodeName {
			return &r.nodes[i]
		}
	}
	return nil
}

// forNodes calls fn for every node at once and gathers answers and errors.
func (r *run) forNodes(ctx context.Context, timeout time.Duration, fn func(context.Context, *kubeNode) (NodeInfo, error)) (map[string]NodeInfo, []string) {
	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		out  = map[string]NodeInfo{}
		errs []string
	)
	for i := range r.nodes {
		n := &r.nodes[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			info, err := fn(cctx, n)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, n.Name()+": "+err.Error())
				return
			}
			out[n.Name()] = info
		}()
	}
	wg.Wait()
	sort.Strings(errs)
	return out, errs
}

func (r *run) setNodes(infos map[string]NodeInfo) {
	if r.infos == nil {
		r.infos = map[string]NodeInfo{}
	}
	for k, v := range infos {
		r.infos[k] = v
	}
	var nodes []Node
	for _, n := range r.nodes {
		if info, ok := r.infos[n.Name()]; ok {
			nodes = append(nodes, info.Node)
		} else {
			nodes = append(nodes, Node{Name: n.Name(), K3s: n.Status.NodeInfo.KubeletVersion})
		}
	}
	r.a.update(func(s *Status) { s.Nodes = nodes })
}

func (r *run) stage(ctx context.Context) (string, error) {
	from := agentURL(r.a.addrFor(r.self()))
	r.detail(StepStage, fmt.Sprintf("loading images on %d nodes", len(r.nodes)))
	infos, errs := r.forNodes(ctx, r.a.Cfg.HelmTimeout, func(ctx context.Context, n *kubeNode) (NodeInfo, error) {
		var info NodeInfo
		err := r.a.call(ctx, r.a.addrFor(n), http.MethodPost, "/v1/stage", stageRequest{Version: r.target, From: from}, &info)
		return info, err
	})
	r.setNodes(infos)
	if len(errs) > 0 {
		return "", errors.New(strings.Join(errs, "; "))
	}
	return fmt.Sprintf("%s checked and images loaded on %d nodes", r.target, len(infos)), nil
}

func (r *run) backup(ctx context.Context) (string, error) {
	dir, id, err := r.a.newBackupDir(time.Now())
	if err != nil {
		return "", err
	}
	snap := "sanset-pre-" + r.target
	if _, err := r.a.Exec.Run(ctx, nil, r.a.Cfg.K3s, "etcd-snapshot", "save", "--name", snap); err != nil {
		return "", fmt.Errorf("etcd snapshot: %w", err)
	}
	h := r.helm()
	rev, deployed, err := h.current(ctx)
	if err != nil {
		return "", err
	}
	r.savedRev = rev.Revision
	note := ""
	if !deployed {
		note = fmt.Sprintf(" (Helm's last action, revision %d, %s: upgrading over it)", rev.Revision, rev.Status)
	}
	vals, err := h.values(ctx)
	if err != nil {
		return "", fmt.Errorf("helm values: %w", err)
	}
	settings, err := r.a.kube.configMap(ctx, r.a.Cfg.Release+"-settings")
	if err != nil {
		return "", fmt.Errorf("settings: %w", err)
	}
	files := map[string][]byte{
		"revision.txt": []byte(strconv.Itoa(rev.Revision) + "\n"),
		"values.yaml":  vals,
	}
	if settings != nil {
		r.settings, r.hadSettings = settings["settings.yaml"], true
		files["settings.yaml"] = []byte(r.settings)
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			return "", err
		}
	}
	// SANset's own state (statebackup.go): put back by the rollback when the
	// live copy cannot be read, and listed on Settings > System for a restore.
	cms, meta, err := r.a.saveState(ctx, dir, Backup{ID: id, Node: r.a.Cfg.NodeName, Taken: stamp(time.Now()), Kind: r.kind,
		From: r.from, Target: r.target, By: r.by, HelmRevision: rev.Revision, EtcdSnapshot: snap})
	if err != nil {
		return "", fmt.Errorf("state backup: %w", err)
	}
	r.backupCMs = cms
	pruneBackups(r.a.backupsDir(), keepBackups)
	return fmt.Sprintf("etcd snapshot %s, Helm revision %d%s, values, settings, %d state ConfigMaps and %d Secret names (no values) saved in %s",
		snap, rev.Revision, note, len(meta.ConfigMaps), len(meta.Secrets), dir), nil
}

// pruneBackups keeps the newest keep backup folders (and any named in
// also, such as the one a restore just read).
func pruneBackups(dir string, keep int, also ...string) {
	ents, _ := os.ReadDir(dir)
	var names []string
	for _, e := range ents {
		if e.IsDir() && !slices.Contains(also, e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for len(names) > keep {
		os.RemoveAll(filepath.Join(dir, names[0]))
		names = names[1:]
	}
}

func (r *run) k3s(ctx context.Context) (string, error) {
	want := r.rel.K3s
	if want == "" {
		return "", skipped("this release carries no k3s")
	}
	var todo []*kubeNode
	for i := range r.nodes {
		n := &r.nodes[i]
		have := r.infos[n.Name()].K3s
		if have == "" {
			have = n.Status.NodeInfo.KubeletVersion
		}
		c, err := compareK3s(have, want)
		if err != nil {
			return "", fmt.Errorf("%s: k3s version %q: %w", n.Name(), have, err)
		}
		if c < 0 {
			todo = append(todo, n)
		}
	}
	if len(todo) == 0 {
		return "", skipped("all nodes already on k3s " + want + " or newer")
	}
	// The leader last: its own kubectl stays up while the others restart.
	sort.SliceStable(todo, func(i, j int) bool { return todo[j].Name() == r.a.Cfg.NodeName })
	for i, n := range todo {
		r.detail(StepK3s, fmt.Sprintf("%s to k3s %s (%d of %d)", n.Name(), want, i+1, len(todo)))
		cctx, cancel := context.WithTimeout(ctx, r.a.Cfg.K3sTimeout+2*time.Minute)
		err := r.a.call(cctx, r.a.addrFor(n), http.MethodPost, "/v1/k3s", versionRequest{Version: r.target}, nil)
		cancel()
		if err != nil {
			return "", fmt.Errorf("%s: %w", n.Name(), err)
		}
	}
	return fmt.Sprintf("%d nodes now on k3s %s", len(todo), want), nil
}

func (r *run) apply(ctx context.Context) (string, error) {
	h := r.helm()
	if err := r.clearPending(ctx, h); err != nil {
		return "", err
	}
	r.detail(StepApply, "helm upgrade: pods roll one at a time")
	// The image tag is set, so a tag pinned in the site's values cannot hold
	// the pods on the old version (--reset-then-reuse-values keeps it).
	// helm --wait says nothing until its timeout; show on the step why a pod
	// does not start (image not pulled, Secret missing) while it waits.
	wctx, stopWatch := context.WithCancel(ctx)
	defer stopWatch()
	go r.watchStuckPods(wctx)
	if err := h.upgrade(ctx, filepath.Join(r.dir, filepath.FromSlash(r.rel.Chart)), imageTag(r.rel, r.target), r.a.Cfg.HelmTimeout); err != nil {
		return "", err
	}
	rev, err := h.deployed(ctx)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Helm revision %d deployed", rev.Revision), nil
}

// watchStuckPods puts the reason of a pod that cannot start on the apply
// step while helm waits.
func (r *run) watchStuckPods(ctx context.Context) {
	last := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(r.a.Cfg.PollEvery):
		}
		pods, err := r.a.kube.pods(ctx, r.a.Cfg.Release)
		if err != nil {
			continue
		}
		var why []string
		for i := range pods {
			if s := pods[i].stuck(); s != "" && !pods[i].Ready() {
				why = append(why, pods[i].Metadata.Name+" "+s)
			}
		}
		if text := strings.Join(why, "; "); text != "" && text != last {
			last = text
			r.detail(StepApply, "helm upgrade waiting: "+text)
		}
	}
}

// health waits until every SANset pod runs tag and is ready, the api pods
// are ready and a collector holds its lease.
func (r *run) health(ctx context.Context, tag string) (string, error) {
	deadline := time.Now().Add(r.a.Cfg.HealthTimeout)
	for {
		ok, why, err := r.checkHealth(ctx, tag)
		if err != nil {
			why = err.Error()
		}
		if ok {
			return why, nil
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("not healthy after %s: %s", r.a.Cfg.HealthTimeout, why)
		}
		r.detail(StepHealth, "waiting: "+why)
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(r.a.Cfg.PollEvery):
		}
	}
}

func (r *run) checkHealth(ctx context.Context, tag string) (bool, string, error) {
	pods, err := r.a.kube.pods(ctx, r.a.Cfg.Release)
	if err != nil {
		return false, "", err
	}
	var notReady, oldImage []string
	api, apiReady := 0, 0
	for _, p := range pods {
		if p.done() {
			continue
		}
		if !p.Ready() {
			name := p.Metadata.Name
			if why := p.stuck(); why != "" {
				name += " [" + why + "]" // the cause, so nobody has to run kubectl describe
			}
			notReady = append(notReady, name)
		}
		for _, c := range p.Spec.Containers {
			if repo, t := splitImage(c.Image); isSansetRepo(repo) && !sameVersion(t, tag) {
				oldImage = append(oldImage, p.Metadata.Name)
				break
			}
		}
		if p.Metadata.Labels["app.kubernetes.io/component"] == "api" {
			api++
			if p.Ready() {
				apiReady++
			}
		}
	}
	switch {
	case len(oldImage) > 0:
		return false, fmt.Sprintf("%d pods not on %s yet", len(oldImage), tag), nil
	case len(notReady) > 0:
		return false, fmt.Sprintf("pods not ready: %s", strings.Join(notReady, ", ")), nil
	case api == 0:
		return false, "no api pod", nil
	}
	l, err := r.a.kube.lease(ctx, r.a.Cfg.CollectorLease)
	if err != nil {
		return false, "", err
	}
	if l == nil || l.expired(time.Now()) {
		return false, "no collector holds its lease", nil
	}
	return true, fmt.Sprintf("%d pods ready on %s, %d api pods, collector %s leads", len(pods), tag, apiReady, l.Spec.HolderIdentity), nil
}

// rollbackAuto goes back after a failed apply or health check.
func (r *run) rollbackAuto(ctx context.Context) {
	if r.savedRev == 0 {
		r.finish(StateFailed)
		return
	}
	ok := r.step(ctx, StepRollback, func(ctx context.Context) (string, error) {
		h := r.helm()
		live := r.liveSettings(ctx)
		restore := r.keepAppData(ctx)
		if err := r.clearPending(ctx, h); err != nil {
			return "", err
		}
		if err := h.rollback(ctx, r.savedRev, r.a.Cfg.HelmTimeout); err != nil {
			return "", fmt.Errorf("helm rollback to revision %d: %w", r.savedRev, err)
		}
		return fmt.Sprintf("back on Helm revision %d (%s)%s%s", r.savedRev, orNone(r.from), r.restoreSettings(ctx, r.from, live), restore(ctx)), nil
	})
	if ctx.Err() != nil {
		return
	}
	if !ok {
		r.finish(StateFailed)
		return
	}
	r.finish(StateRolledBack)
}

// appDataConfigMaps are the ConfigMaps the api writes as it runs (the chart
// makes them once and copies their data into each revision with lookup).
var appDataConfigMaps = []string{"incidents", "memory", "plans", "advisories", "signouts", "gamedays", "interop", "views", "migrations"}

// keepAppData reads those ConfigMaps just before a helm rollback and returns
// what puts them back after it: the rollback re-applies the old revision's
// copy, which would drop every incident, memory note and plan made since.
func (r *run) keepAppData(ctx context.Context) func(context.Context) string {
	saved := map[string]map[string]string{}
	for _, n := range appDataConfigMaps {
		name := r.a.Cfg.Release + "-" + n
		if m, err := r.a.kube.configMap(ctx, name); err == nil && m != nil {
			saved[name] = m
		} else if b, ok := r.backupCMs[n]; ok {
			saved[name] = b // the live copy could not be read: the backup taken before the upgrade
		}
	}
	return func(ctx context.Context) string {
		var failed []string
		for _, n := range appDataConfigMaps {
			name := r.a.Cfg.Release + "-" + n
			m, ok := saved[name]
			if !ok {
				continue
			}
			if cur, err := r.a.kube.configMap(ctx, name); err == nil && maps.Equal(cur, m) {
				continue
			}
			if err := r.a.kube.applyConfigMap(ctx, name, m); err != nil {
				failed = append(failed, n+": "+err.Error())
			}
		}
		if len(failed) > 0 {
			return "; could not put back " + strings.Join(failed, ", ")
		}
		if len(saved) == 0 {
			return ""
		}
		return "; incidents, memory and plans kept"
	}
}

// liveSettings is the Settings overlay as it is now. Read just before a
// helm rollback: the chart copies the overlay into each revision (lookup), so
// a rollback puts back the copy of the old revision and would drop what was
// saved on the Settings screen since.
func (r *run) liveSettings(ctx context.Context) *string {
	m, err := r.a.kube.configMap(ctx, r.a.Cfg.Release+"-settings")
	if err != nil || m == nil {
		return nil
	}
	v := m["settings.yaml"]
	return &v
}

// restoreSettings runs after a helm rollback to version: it puts back the
// newest overlay that version can read, first the one live just before the
// rollback (live), then the backup taken before the upgrade. If version
// cannot be checked, the live one goes back (Helm's copy is older).
func (r *run) restoreSettings(ctx context.Context, version string, live *string) string {
	var cands []*string
	if live != nil {
		cands = append(cands, live)
	}
	if r.hadSettings {
		b := r.settings
		cands = append(cands, &b)
	}
	if len(cands) == 0 {
		return ""
	}
	cur := r.liveSettings(ctx)
	put := func(v *string, why string) string {
		if cur != nil && *cur == *v {
			return "; " + why // Helm's copy is already that one
		}
		if err := r.a.kube.applyConfigMap(ctx, r.a.Cfg.Release+"-settings", map[string]string{"settings.yaml": *v}); err != nil {
			return "; settings could not be put back: " + err.Error()
		}
		r.a.Log.Info("settings put back after rollback", "why", why)
		return "; " + why
	}
	old, err := readManifest(r.a.releaseDir(version))
	if err != nil || old.Binary == "" {
		return put(cands[0], "settings saved on the screen kept (old version's files not here to check them)")
	}
	bin := filepath.Join(r.a.releaseDir(version), filepath.FromSlash(old.Binary))
	for i, c := range cands {
		res, msg, err := r.a.configCheckWith(ctx, bin, c)
		if err != nil {
			return put(cands[0], "settings saved on the screen kept (check failed: "+err.Error()+")")
		}
		if res != checkRejected {
			if i == 0 && live != nil {
				return put(c, "settings saved on the screen kept")
			}
			return put(c, "settings put back from the backup taken before the upgrade")
		}
		r.a.Log.Warn("old version cannot read these settings", "version", version, "reason", msg)
	}
	return "; settings left as Helm restored them (" + version + " could not read the newer ones)"
}

func (r *run) helmRollbackTo(ctx context.Context) (string, error) {
	h := r.helm()
	rev, err := h.revisionOf(ctx, r.target)
	if err != nil {
		return "", err
	}
	live := r.liveSettings(ctx)
	restore := r.keepAppData(ctx)
	if err := r.clearPending(ctx, h); err != nil {
		return "", err
	}
	if err := h.rollback(ctx, rev, r.a.Cfg.HelmTimeout); err != nil {
		return "", fmt.Errorf("helm rollback to revision %d: %w", rev, err)
	}
	return fmt.Sprintf("Helm back on revision %d (%s)%s%s", rev, r.target, r.restoreSettings(ctx, r.target, live), restore(ctx)), nil
}

// --- config check --------------------------------------------------------------

const (
	checkOK = iota
	checkRejected
	checkSkipped
)

// configCheck runs `<binary> config check` against the live config.yaml
// and Settings overlay. A binary that does not know the mode (exit 2 with
// its usage text) counts as skipped.
func (a *Agent) configCheck(ctx context.Context, binary string) (int, string, error) {
	return a.configCheckWith(ctx, binary, nil)
}

// configCheckWith checks the live config.yaml with the given Settings
// overlay instead of the live one (nil: the live one).
func (a *Agent) configCheckWith(ctx context.Context, binary string, overlay *string) (int, string, error) {
	cfg, err := a.kube.configMap(ctx, a.Cfg.Release+"-config")
	if err != nil {
		return 0, "", err
	}
	if cfg == nil || cfg["config.yaml"] == "" {
		return 0, "", fmt.Errorf("ConfigMap %s-config has no config.yaml", a.Cfg.Release)
	}
	var set map[string]string
	if overlay != nil {
		set = map[string]string{"settings.yaml": *overlay}
	} else if set, err = a.kube.configMap(ctx, a.Cfg.Release+"-settings"); err != nil {
		return 0, "", err
	}
	dir, err := os.MkdirTemp(a.Cfg.StateDir, ".check-")
	if err != nil {
		return 0, "", err
	}
	defer os.RemoveAll(dir)
	cfgFile := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgFile, []byte(cfg["config.yaml"]), 0o600); err != nil {
		return 0, "", err
	}
	args := []string{"config", "check", "-config", cfgFile}
	if set != nil {
		sf := filepath.Join(dir, "settings.yaml")
		if err := os.WriteFile(sf, []byte(set["settings.yaml"]), 0o600); err != nil {
			return 0, "", err
		}
		args = append(args, "-settings", sf)
	}
	out, err := a.Exec.Run(ctx, nil, binary, args...)
	if err == nil {
		return checkOK, strings.TrimSpace(string(out)), nil
	}
	var ce *CmdError
	if !errors.As(err, &ce) || ce.Code < 0 {
		return 0, "", err
	}
	text := string(out) + ce.Stderr
	if ce.Code == 2 && strings.Contains(strings.ToLower(text), "usage") {
		return checkSkipped, "", nil
	}
	return checkRejected, firstLines(text, 3), nil
}

func firstLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, "; ")
}

// --- small helpers -----------------------------------------------------------------

// imageTag is the tag the release's sanset image carries: from its image
// list, else the version itself.
func imageTag(rel *Release, version string) string {
	if rel != nil {
		for _, img := range rel.ImageList {
			if repo, tag := splitImage(img); isSansetRepo(repo) && tag != "" {
				return tag
			}
		}
	}
	return version
}

func splitImage(img string) (repo, tag string) {
	if i := strings.IndexByte(img, '@'); i >= 0 {
		img = img[:i]
	}
	slash := strings.LastIndexByte(img, '/')
	if c := strings.LastIndexByte(img, ':'); c > slash {
		return img[:c], img[c+1:]
	}
	return img, ""
}

func isSansetRepo(repo string) bool {
	return repo == "sanset/sanset" || strings.HasSuffix(repo, "/sanset/sanset")
}

func dirSize(dir string) int64 {
	var n int64
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}

func fileSize(p string) int64 {
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() {
		return 0
	}
	return st.Size()
}

func gb(n int64) string { return fmt.Sprintf("%.1f GB", float64(n)/1e9) }

// clearPending removes a Helm revision left "pending-upgrade" or
// "pending-rollback" by a helm killed in the middle (agent restart, node
// reboot). Helm refuses every later upgrade and rollback over it ("another
// operation is in progress"). The agent holds the upgrade lock, so no helm of
// ours is running; the revision before it stays as it was.
func (r *run) clearPending(ctx context.Context, h *helm) error {
	revs, err := h.history(ctx)
	if err != nil {
		return nil // the real helm call reports it
	}
	for _, v := range revs {
		if v.Status != "pending-upgrade" && v.Status != "pending-rollback" {
			continue
		}
		// A pending revision made before this run may belong to a helm that is
		// still running (another node's agent whose lock lapsed, a manual
		// helm). Helm stops itself at --timeout, so only one older than that
		// is dead. One made after this run began is ours, and its helm has exited.
		if up, err := time.Parse(time.RFC3339Nano, v.Updated); err == nil && up.Before(r.begun) {
			if wait := r.a.Cfg.HelmTimeout + 2*time.Minute - time.Since(up); wait > 0 {
				return fmt.Errorf("helm revision %d is %s, started %s ago: a helm may still be running; retry in %s",
					v.Revision, v.Status, time.Since(up).Round(time.Second), wait.Round(time.Minute))
			}
		}
		name := fmt.Sprintf("sh.helm.release.v1.%s.v%d", h.release, v.Revision)
		if _, err := r.a.kube.kubectl(ctx, nil, "delete", "secret", name, "-n", h.ns, "--ignore-not-found"); err != nil {
			return fmt.Errorf("helm revision %d was left %s by an interrupted helm; removing it: %w", v.Revision, v.Status, err)
		}
		r.a.Log.Warn("removed a Helm revision left pending", "revision", v.Revision, "status", v.Status)
	}
	return nil
}
