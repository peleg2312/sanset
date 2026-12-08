package upgrade

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// NodeInfo is GET /v1/node: what one agent reports about its node.
type NodeInfo struct {
	Node
	// Free is the free disk in bytes where releases and images go
	// (the smaller of the two), -1 when unknown.
	Free int64 `json:"free"`
}

// stageRequest is POST /v1/stage: fetch version from From (the leader's
// agent URL) unless it is here, verify, import its images.
type stageRequest struct {
	Version string `json:"version"`
	From    string `json:"from"`
}

type versionRequest struct {
	Version string `json:"version"`
}

type pruneRequest struct {
	Keep []string `json:"keep"`
}

func (a *Agent) nodeInfo(ctx context.Context) NodeInfo {
	n := NodeInfo{Node: Node{Name: a.Cfg.NodeName, Agent: a.Version, Staged: a.staged(), Seen: stamp(time.Now())}, Free: -1}
	if out, err := a.Exec.Run(ctx, nil, a.Cfg.K3s, "--version"); err == nil {
		n.K3s = parseK3sVersion(string(out))
	}
	f1, e1 := diskFree(a.Cfg.StateDir)
	f2, e2 := diskFree(a.Cfg.ImagesDir)
	switch {
	case e1 == nil && e2 == nil:
		n.Free = min(f1, f2)
	case e1 == nil:
		n.Free = f1
	}
	return n
}

// staged lists the versions whose verified files are on this node, oldest first.
func (a *Agent) staged() []string {
	ents, _ := os.ReadDir(a.releasesDir())
	var vs []Version
	for _, e := range ents {
		if v, err := ParseVersion(e.Name()); err == nil && e.IsDir() && e.Name() == v.String() {
			vs = append(vs, v)
		}
	}
	sort.Slice(vs, func(i, j int) bool { return vs[i].Compare(vs[j]) < 0 })
	out := []string{}
	for _, v := range vs {
		out = append(out, v.String())
	}
	return out
}

func (a *Agent) handleNode(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.nodeInfo(r.Context()))
}

// handleReleaseFile serves one file of a verified release to the other
// agents: only release.json, release.sig and files listed in release.json.
func (a *Agent) handleReleaseFile(w http.ResponseWriter, r *http.Request) {
	ver, p := r.PathValue("version"), r.PathValue("path")
	v, err := ParseVersion(ver)
	if err != nil || v.String() != ver {
		writeErr(w, http.StatusNotFound, "no such release")
		return
	}
	dir := a.releaseDir(ver)
	rel, err := readManifest(dir)
	if err != nil {
		writeErr(w, http.StatusNotFound, "no such release")
		return
	}
	if _, listed := rel.Files[p]; !listed && p != ManifestName && p != SigName {
		writeErr(w, http.StatusNotFound, "no such file in the release")
		return
	}
	f, err := os.Open(filepath.Join(dir, filepath.FromSlash(p)))
	if err != nil {
		writeErr(w, http.StatusNotFound, "no such file in the release")
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		writeErr(w, http.StatusNotFound, "no such file in the release")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, path.Base(p), st.ModTime(), f)
}

// readManifest reads release.json of a release folder this agent already
// verified (it only places verified folders under releases/).
func readManifest(dir string) (*Release, error) {
	b, err := os.ReadFile(filepath.Join(dir, ManifestName))
	if err != nil {
		return nil, err
	}
	var rel Release
	if err := json.Unmarshal(b, &rel); err != nil {
		return nil, err
	}
	return &rel, nil
}

func (a *Agent) handleStage(w http.ResponseWriter, r *http.Request) {
	var req stageRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request")
		return
	}
	if err := a.stage(r.Context(), req); err != nil {
		a.Log.Error("stage failed", "version", req.Version, "err", err)
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, a.nodeInfo(r.Context()))
}

// stage makes sure a verified copy of the release is here (fetching it
// from the leader when needed), then imports its images and keeps the
// archive in k3s' images folder so a restarted node still has them.
func (a *Agent) stage(ctx context.Context, req stageRequest) error {
	a.nodeMu.Lock()
	defer a.nodeMu.Unlock()
	if v, err := ParseVersion(req.Version); err != nil || v.String() != req.Version {
		return fmt.Errorf("bad version %q", req.Version)
	}
	keys, err := a.keys()
	if err != nil {
		return err
	}
	dir := a.releaseDir(req.Version)
	rel, err := Verify(dir, keys)
	if err != nil {
		if req.From == "" {
			return err
		}
		if rel, err = a.fetch(ctx, req.From, req.Version, keys); err != nil {
			return err
		}
	}
	if msg, err := a.selfUpdate(rel, dir); err != nil {
		a.Log.Warn("agent self-update", "err", err)
	} else if msg != "" {
		a.Log.Info(msg)
	}
	return a.importImages(ctx, rel, dir)
}

func (a *Agent) importImages(ctx context.Context, rel *Release, dir string) error {
	if rel.Images == "" {
		return nil
	}
	src := filepath.Join(dir, filepath.FromSlash(rel.Images))
	if _, err := a.Exec.Run(ctx, nil, a.Cfg.K3s, "ctr", "-n", "k8s.io", "images", "import", src); err != nil {
		return fmt.Errorf("image import: %w", err)
	}
	dst := filepath.Join(a.Cfg.ImagesDir, imageTarName(rel.Version, rel.Images))
	if fileSHA256(dst) == rel.Files[rel.Images] {
		return nil
	}
	if err := copyFileAtomic(src, dst, 0o644); err != nil {
		return fmt.Errorf("keep images for k3s: %w", err)
	}
	return nil
}

// imageTarName is the archive's name in k3s' images folder. The version is
// in the name so prune knows what to drop; versions never hold "_".
func imageTarName(version, images string) string {
	return "sanset_" + version + "_" + path.Base(images)
}

// fetch downloads a release from the leader into a temporary folder,
// checks the signature before fetching any listed file, checks every
// file, then moves it into place.
func (a *Agent) fetch(ctx context.Context, from, version string, keys []ed25519.PublicKey) (*Release, error) {
	tmp := filepath.Join(a.releasesDir(), ".fetch-"+version+"-"+randHex(4))
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	for _, f := range []string{ManifestName, SigName} {
		if err := a.download(ctx, from, version, f, tmp); err != nil {
			return nil, err
		}
	}
	rel, _, err := VerifyManifest(tmp, keys)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(rel.Files))
	for p := range rel.Files {
		names = append(names, p)
	}
	sort.Strings(names)
	for _, p := range names {
		if err := a.download(ctx, from, version, p, tmp); err != nil {
			return nil, err
		}
	}
	if rel, err = Verify(tmp, keys); err != nil {
		return nil, err
	}
	dst := a.releaseDir(version)
	os.RemoveAll(dst)
	if err := os.Rename(tmp, dst); err != nil {
		return nil, err
	}
	return rel, nil
}

func (a *Agent) download(ctx context.Context, from, version, p, dir string) error {
	tok, err := a.Token(ctx)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(from, "/")+"/v1/releases/"+version+"/"+p, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := a.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("fetch %s: %w", p, plainHint(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fetch %s: %s", p, readErr(resp))
	}
	target := filepath.Join(dir, filepath.FromSlash(p))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if strings.HasPrefix(p, "bin/") || p == "k3s/k3s" {
		mode = 0o755
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, io.LimitReader(resp.Body, MaxFileBytes))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

// readErr turns an agent error answer into text.
func readErr(resp *http.Response) string {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(b, &e) == nil && e.Error != "" {
		return e.Error
	}
	if s := strings.TrimSpace(string(b)); s != "" {
		return fmt.Sprintf("%s: %s", resp.Status, s)
	}
	return resp.Status
}

// selfUpdate puts a newer bin/sanset at SelfPath. The running agent keeps
// going; its next restart runs the new one. Same or older: left alone.
func (a *Agent) selfUpdate(rel *Release, dir string) (string, error) {
	if rel.Binary == "" {
		return "", nil
	}
	nv, err := ParseVersion(rel.Version)
	if err != nil {
		return "", nil
	}
	if own, err := ParseVersion(a.Version); err != nil || nv.Compare(own) <= 0 {
		return "", nil
	}
	if fileSHA256(a.Cfg.SelfPath) == rel.Files[rel.Binary] {
		return "", nil
	}
	if err := copyFileAtomic(filepath.Join(dir, filepath.FromSlash(rel.Binary)), a.Cfg.SelfPath, 0o755); err != nil {
		return "", err
	}
	return fmt.Sprintf("agent %s installed, used after its next restart", rel.Version), nil
}

func (a *Agent) handlePrune(w http.ResponseWriter, r *http.Request) {
	var req pruneRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"removed": a.prune(req.Keep)})
}

// prune removes release folders and image archives of versions not in keep.
// Images already in containerd stay until kubelet's image GC drops them.
func (a *Agent) prune(keep []string) []string {
	a.nodeMu.Lock()
	defer a.nodeMu.Unlock()
	if len(keep) == 0 {
		return nil
	}
	kept := map[string]bool{}
	for _, k := range keep {
		kept[k] = true
	}
	var removed []string
	for _, v := range a.staged() {
		if !kept[v] {
			if os.RemoveAll(a.releaseDir(v)) == nil {
				removed = append(removed, v)
			}
		}
	}
	ents, _ := os.ReadDir(a.Cfg.ImagesDir)
	for _, e := range ents {
		rest, ok := strings.CutPrefix(e.Name(), "sanset_")
		if !ok {
			continue
		}
		v, _, ok := strings.Cut(rest, "_")
		if ok && !kept[v] {
			os.Remove(filepath.Join(a.Cfg.ImagesDir, e.Name()))
		}
	}
	return removed
}

func (a *Agent) handleK3s(w http.ResponseWriter, r *http.Request) {
	var req versionRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request")
		return
	}
	msg, err := a.upgradeK3s(r.Context(), req.Version)
	if err != nil {
		a.Log.Error("k3s upgrade failed", "err", err)
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"detail": msg})
}

// upgradeK3s replaces this node's k3s with the release's, restarts it and
// waits for the node to be Ready on the new version with its pods back.
// When that does not happen in time the old binary goes back.
func (a *Agent) upgradeK3s(ctx context.Context, version string) (string, error) {
	a.nodeMu.Lock()
	defer a.nodeMu.Unlock()
	keys, err := a.keys()
	if err != nil {
		return "", err
	}
	dir := a.releaseDir(version)
	rel, err := Verify(dir, keys)
	if err != nil {
		return "", fmt.Errorf("release %s is not staged here: %w", version, err)
	}
	if rel.K3s == "" || rel.Files["k3s/k3s"] == "" {
		return "", errors.New("the release carries no k3s")
	}
	out, err := a.Exec.Run(ctx, nil, a.Cfg.K3s, "--version")
	if err != nil {
		return "", err
	}
	cur := parseK3sVersion(string(out))
	if c, err := compareK3s(cur, rel.K3s); err == nil && c >= 0 {
		return "already on " + cur, nil
	}
	// k3s imports this at start; put it there before the restart.
	if air := "k3s/k3s-airgap-images-amd64.tar.zst"; rel.Files[air] != "" {
		if err := copyFileAtomic(filepath.Join(dir, air), filepath.Join(a.Cfg.ImagesDir, path.Base(air)), 0o644); err != nil {
			return "", err
		}
	}
	backup := filepath.Join(a.Cfg.StateDir, "k3s-backup", "k3s-"+strings.ReplaceAll(cur, "/", "_"))
	if err := copyFileAtomic(a.Cfg.K3sBinary, backup, 0o755); err != nil {
		return "", fmt.Errorf("save the old k3s: %w", err)
	}
	if err := copyFileAtomic(filepath.Join(dir, "k3s", "k3s"), a.Cfg.K3sBinary, 0o755); err != nil {
		return "", fmt.Errorf("put the new k3s in place: %w", err)
	}
	a.relabel(ctx, a.Cfg.K3sBinary)
	a.Log.Info("restarting k3s", "from", cur, "to", rel.K3s)
	werr := a.restartK3sAndWait(ctx, rel.K3s)
	if werr == nil {
		return fmt.Sprintf("%s now on %s", a.Cfg.NodeName, rel.K3s), nil
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	a.Log.Error("k3s did not come back; restoring the old binary", "err", werr)
	if err := copyFileAtomic(backup, a.Cfg.K3sBinary, 0o755); err != nil {
		return "", fmt.Errorf("%v; and the old k3s could not be put back: %v", werr, err)
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	a.relabel(rctx, a.Cfg.K3sBinary)
	a.Exec.Run(rctx, nil, a.Cfg.Systemctl, "restart", a.Cfg.K3sService)
	return "", fmt.Errorf("%s did not come back on %s in %s (%v); old k3s %s put back", a.Cfg.NodeName, rel.K3s, a.Cfg.K3sTimeout, werr, cur)
}

func (a *Agent) restartK3sAndWait(ctx context.Context, want string) error {
	ctx, cancel := context.WithTimeout(ctx, a.Cfg.K3sTimeout)
	defer cancel()
	if _, err := a.Exec.Run(ctx, nil, a.Cfg.Systemctl, "restart", a.Cfg.K3sService); err != nil {
		return err
	}
	last := errors.New("not checked yet")
	for {
		if last = a.nodeBack(ctx, want); last == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return last
		case <-time.After(a.Cfg.PollEvery):
		}
	}
}

// nodeBack checks this node is Ready on version want and its SANset pods are ready.
func (a *Agent) nodeBack(ctx context.Context, want string) error {
	n, err := a.kube.node(ctx, a.Cfg.NodeName)
	if err != nil {
		return err
	}
	if !n.Ready() {
		return errors.New("node not Ready")
	}
	if c, err := compareK3s(n.Status.NodeInfo.KubeletVersion, want); err != nil || c != 0 {
		return fmt.Errorf("node reports %s", n.Status.NodeInfo.KubeletVersion)
	}
	pods, err := a.kube.pods(ctx, a.Cfg.Release)
	if err != nil {
		return err
	}
	for _, p := range pods {
		if p.Spec.NodeName == a.Cfg.NodeName && !p.done() && !p.Ready() {
			return fmt.Errorf("pod %s not ready", p.Metadata.Name)
		}
	}
	return nil
}

// --- calls to other agents ---------------------------------------------------

// addrFor is where a node's agent answers.
func (a *Agent) addrFor(n *kubeNode) string {
	if p := a.Cfg.Peers[n.Name()]; p != "" {
		return p
	}
	ip := n.InternalIP()
	if ip == "" {
		ip = n.Name()
	}
	return fmt.Sprintf("%s:%d", ip, a.Cfg.Port)
}

func agentURL(addr string) string {
	if strings.HasPrefix(addr, "http://") || strings.HasPrefix(addr, "https://") {
		return addr
	}
	return "https://" + addr
}

// call sends one request to another agent and decodes its JSON answer.
func (a *Agent) call(ctx context.Context, addr, method, p string, in, out any) error {
	tok, err := a.Token(ctx)
	if err != nil {
		return err
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, agentURL(addr)+p, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.HTTP.Do(req)
	if err != nil {
		return plainHint(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return errors.New(readErr(resp))
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// relabel gives a file put in place by copy and rename its SELinux label
// from the policy. k3s-selinux labels /usr/local/bin/k3s
// container_runtime_exec_t; a new file there gets the folder's bin_t, and k3s
// would then run outside its domain (k3s' own install.sh runs restorecon for
// the same reason). Without SELinux there is no restorecon: nothing to do.
func (a *Agent) relabel(ctx context.Context, path string) {
	if a.Cfg.Restorecon == "" {
		return
	}
	if _, err := a.Exec.Run(ctx, nil, a.Cfg.Restorecon, path); err != nil && ExitCode(err) != -1 {
		a.Log.Warn("restorecon failed", "path", path, "err", err)
	}
}
