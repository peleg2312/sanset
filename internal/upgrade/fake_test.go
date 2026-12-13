package upgrade

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeCluster is a 3-node k3s cluster with Helm, as seen through the
// commands the agents run. All agents share one.
type fakeCluster struct {
	mu      sync.Mutex
	nodes   []*fakeNode
	cms     map[string]map[string]string
	secrets map[string]map[string]string
	leases  map[string]*kubeLease
	rv      int
	revs    []helmRevision
	// revSettings is the Settings overlay copied into each revision: the
	// chart copies it with lookup, so a rollback puts the old copy back.
	revSettings map[int]string

	failUpgrade  bool
	blockUpgrade chan struct{} // helm upgrade waits for it when set
	upgradeBegan chan struct{} // gets one value per helm upgrade
	pullFails    bool          // with unhealthy: the pods say ImagePullBackOff
	unhealthy    string        // pods of this app version never get ready
	checkMode    string        // config check: "usage" (no such mode), "ok", "reject:<path part>"
	k3sNext      string        // what a k3s restart brings up; "" = node stays down

	imports   map[string][]string
	snapshots []string
	calls     []string
}

type fakeNode struct {
	name  string
	ready bool
	k3s   string
}

func newFakeCluster(names ...string) *fakeCluster {
	c := &fakeCluster{
		cms:          map[string]map[string]string{},
		secrets:      map[string]map[string]string{},
		leases:       map[string]*kubeLease{},
		imports:      map[string][]string{},
		checkMode:    "usage",
		upgradeBegan: make(chan struct{}, 10),
		revs:         []helmRevision{{Revision: 1, Status: "deployed", Chart: "sanset-1.0.0", AppVersion: "1.0.0"}},
	}
	for _, n := range names {
		c.nodes = append(c.nodes, &fakeNode{name: n, ready: true, k3s: "v1.36.7+k3s1"})
	}
	c.secrets["sanset-upgrade"] = map[string]string{"token": base64.StdEncoding.EncodeToString([]byte("s3cret\n"))}
	c.cms["sanset-config"] = map[string]string{"config.yaml": "sources: []\n"}
	c.cms["sanset-settings"] = map[string]string{"settings.yaml": "# settings\n"}
	st, _ := json.Marshal(Status{Installed: "v1.0.0", State: StateIdle})
	c.cms["sanset-upgrade-status"] = map[string]string{"status.json": string(st)}
	col := &kubeLease{}
	col.Spec.HolderIdentity = "sanset-collector-0"
	col.Spec.LeaseDurationSeconds = 3600
	col.Spec.RenewTime = time.Now().UTC().Format(microTime)
	c.leases["sanset-collector"] = col
	return c
}

func (c *fakeCluster) status(t *testing.T) Status {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	st, err := DecodeStatus([]byte(c.cms["sanset-upgrade-status"]["status.json"]))
	if err != nil {
		t.Fatal(err)
	}
	return *st
}

func (c *fakeCluster) called(sub string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, s := range c.calls {
		if strings.Contains(s, sub) {
			n++
		}
	}
	return n
}

func (c *fakeCluster) deployedApp() string {
	for i := len(c.revs) - 1; i >= 0; i-- {
		if c.revs[i].Status == "deployed" {
			return c.revs[i].AppVersion
		}
	}
	if len(c.revs) > 0 { // a failed last action: the pods run what it left
		return c.revs[len(c.revs)-1].AppVersion
	}
	return ""
}

func (c *fakeCluster) node(name string) *fakeNode {
	for _, n := range c.nodes {
		if n.name == name {
			return n
		}
	}
	return nil
}

// fakeRunner runs commands on one node of the fake cluster.
type fakeRunner struct {
	c    *fakeCluster
	node string
}

func fail(cmd string, code int, msg string) error {
	return &CmdError{Cmd: cmd, Code: code, Stderr: msg}
}

func (f *fakeRunner) Run(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	c := f.c
	base := filepath.Base(name)
	c.mu.Lock()
	c.calls = append(c.calls, f.node+": "+base+" "+strings.Join(args, " "))
	c.mu.Unlock()
	switch base {
	case "k3s":
		switch {
		case len(args) > 0 && args[0] == "kubectl":
			return c.kubectl(f.node, stdin, args[1:])
		case len(args) > 0 && args[0] == "ctr":
			p := args[len(args)-1]
			if _, err := os.Stat(p); err != nil {
				return nil, fail("k3s ctr", 1, err.Error())
			}
			c.mu.Lock()
			c.imports[f.node] = append(c.imports[f.node], p)
			c.mu.Unlock()
			return nil, nil
		case len(args) > 0 && args[0] == "etcd-snapshot":
			c.mu.Lock()
			c.snapshots = append(c.snapshots, args[len(args)-1])
			c.mu.Unlock()
			return nil, nil
		case len(args) > 0 && args[0] == "--version":
			c.mu.Lock()
			defer c.mu.Unlock()
			return []byte("k3s version " + c.node(f.node).k3s + " (abc123)\ngo version go1.26\n"), nil
		}
	case "helm":
		return c.helm(ctx, args)
	case "restorecon":
		return nil, nil
	case "systemctl":
		c.mu.Lock()
		defer c.mu.Unlock()
		n := c.node(f.node)
		if c.k3sNext == "" {
			n.ready = false
		} else {
			n.ready, n.k3s = true, c.k3sNext
		}
		return nil, nil
	case "sanset":
		c.mu.Lock()
		mode := c.checkMode
		c.mu.Unlock()
		switch {
		case mode == "usage":
			return nil, fail("sanset config", 2, "sanset dev: ...\n\nUsage:\n  sanset probe ...")
		case strings.HasPrefix(mode, "reject:") && strings.Contains(name, strings.TrimPrefix(mode, "reject:")):
			return nil, fail("sanset config", 1, "settings.yaml: unknown key new_thing")
		case strings.HasPrefix(mode, "rejectnew:") && strings.Contains(name, strings.TrimPrefix(mode, "rejectnew:")):
			// That old binary does not know new_thing (only the overlay can hold it).
			for i, a := range args {
				if a == "-settings" && i+1 < len(args) {
					if b, _ := os.ReadFile(args[i+1]); strings.Contains(string(b), "new_thing") {
						return nil, fail("sanset config", 1, "settings.yaml: unknown key new_thing")
					}
				}
			}
		}
		return []byte("ok\n"), nil
	}
	return nil, fail(base, 127, "fake: unknown command "+base+" "+strings.Join(args, " "))
}

func (c *fakeCluster) kubectl(node string, stdin []byte, args []string) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	j := strings.Join(args, " ")
	notFoundOK := strings.Contains(j, "--ignore-not-found")
	switch {
	case strings.HasPrefix(j, "get nodes"):
		var items []map[string]any
		for _, n := range c.nodes {
			items = append(items, c.nodeJSON(n))
		}
		return json.Marshal(map[string]any{"items": items})
	case strings.HasPrefix(j, "get node "):
		if c.node(args[2]) == nil {
			return nil, fail("kubectl get", 1, "NotFound")
		}
		return json.Marshal(c.nodeJSON(c.node(args[2])))
	case strings.HasPrefix(j, "get pods"):
		return json.Marshal(map[string]any{"items": c.podsJSON()})
	case strings.HasPrefix(j, "get --raw /readyz/etcd"):
		return []byte("ok"), nil
	case strings.HasPrefix(j, "get configmap "):
		d, ok := c.cms[args[2]]
		if !ok {
			if notFoundOK {
				return nil, nil
			}
			return nil, fail("kubectl get", 1, "NotFound")
		}
		return json.Marshal(map[string]any{"metadata": map[string]string{"name": args[2]}, "data": d})
	case strings.HasPrefix(j, "get secrets "):
		var items []map[string]any
		for name, d := range c.secrets {
			items = append(items, map[string]any{"metadata": map[string]string{"name": name}, "type": "Opaque", "data": d})
		}
		return json.Marshal(map[string]any{"items": items})
	case strings.HasPrefix(j, "get secret "):
		d, ok := c.secrets[args[2]]
		if !ok {
			return nil, nil
		}
		return json.Marshal(map[string]any{"data": d})
	case strings.HasPrefix(j, "get lease "):
		l, ok := c.leases[args[2]]
		if !ok {
			return nil, nil
		}
		return json.Marshal(l)
	case strings.HasPrefix(j, "apply "):
		var cm kubeConfigMap
		if err := json.Unmarshal(stdin, &cm); err != nil {
			return nil, fail("kubectl apply", 1, err.Error())
		}
		c.cms[cm.Metadata.Name] = cm.Data
		return nil, nil
	case strings.HasPrefix(j, "create -f -"), strings.HasPrefix(j, "replace -f -"):
		var l kubeLease
		if err := json.Unmarshal(stdin, &l); err != nil {
			return nil, fail("kubectl", 1, err.Error())
		}
		cur, exists := c.leases[l.Metadata.Name]
		if args[0] == "create" && exists {
			return nil, fail("kubectl create", 1, "AlreadyExists")
		}
		if args[0] == "replace" && (!exists || cur.Metadata.ResourceVersion != l.Metadata.ResourceVersion) {
			return nil, fail("kubectl replace", 1, "Conflict")
		}
		c.rv++
		l.Metadata.ResourceVersion = strconv.Itoa(c.rv)
		c.leases[l.Metadata.Name] = &l
		return nil, nil
	case strings.HasPrefix(j, "delete secret sh.helm.release.v1."):
		// helm keeps each revision in a Secret named sh.helm.release.v1.<release>.v<N>
		name := strings.TrimPrefix(args[2], "sh.helm.release.v1.sanset.v")
		n, _ := strconv.Atoi(name)
		for i, r := range c.revs {
			if r.Revision == n {
				c.revs = append(c.revs[:i], c.revs[i+1:]...)
				break
			}
		}
		return nil, nil
	case strings.HasPrefix(j, "delete lease "):
		delete(c.leases, args[2])
		return nil, nil
	}
	return nil, fail("kubectl", 1, "fake: unknown kubectl "+j)
}

func (c *fakeCluster) nodeJSON(n *fakeNode) map[string]any {
	ready := "False"
	if n.ready {
		ready = "True"
	}
	return map[string]any{
		"metadata": map[string]any{"name": n.name},
		"status": map[string]any{
			"conditions": []map[string]string{{"type": "Ready", "status": ready}},
			"addresses":  []map[string]string{{"type": "InternalIP", "address": "127.0.0.1"}},
			"nodeInfo":   map[string]string{"kubeletVersion": n.k3s},
		},
	}
}

// podsJSON: one api pod per node and two collectors, on the image of the
// deployed Helm revision.
func (c *fakeCluster) podsJSON() []map[string]any {
	app := c.deployedApp()
	var out []map[string]any
	pod := func(name, comp string, n *fakeNode) map[string]any {
		ready := "True"
		if !n.ready || app == c.unhealthy {
			ready = "False"
		}
		return map[string]any{
			"metadata": map[string]any{"name": name, "labels": map[string]string{"app.kubernetes.io/component": comp}},
			"spec": map[string]any{"nodeName": n.name, "containers": []map[string]string{
				{"name": comp, "image": "registry.local/sanset/sanset:" + app}}},
			"status": map[string]any{"phase": "Running", "conditions": []map[string]string{{"type": "Ready", "status": ready}},
				"containerStatuses": c.containerStatuses(comp, ready)},
		}
	}
	for i, n := range c.nodes {
		out = append(out, pod("sanset-api-"+n.name, "api", n))
		if i < 2 {
			out = append(out, pod(fmt.Sprintf("sanset-collector-%d", i), "collector", n))
		}
	}
	return out
}

// containerStatuses: an unready pod of the unhealthy version cannot pull its image.
func (c *fakeCluster) containerStatuses(comp, ready string) []map[string]any {
	if ready == "True" || c.unhealthy == "" || !c.pullFails {
		return nil
	}
	return []map[string]any{{"name": comp, "state": map[string]any{"waiting": map[string]string{
		"reason": "ImagePullBackOff", "message": "Back-off pulling image \"registry.local/sanset/sanset:" + c.unhealthy + "\""}}}}
}

func (c *fakeCluster) helm(ctx context.Context, args []string) ([]byte, error) {
	switch args[0] {
	case "history":
		c.mu.Lock()
		defer c.mu.Unlock()
		return json.Marshal(c.revs)
	case "get":
		return []byte("images:\n  sanset: {tag: \"\"}\n"), nil
	case "upgrade", "rollback":
		c.mu.Lock()
		for _, r := range c.revs {
			if strings.HasPrefix(r.Status, "pending-") {
				c.mu.Unlock()
				return nil, fail("helm "+args[0], 1, "Error: another operation (install/upgrade/rollback) is in progress")
			}
		}
		c.mu.Unlock()
		if args[0] == "rollback" {
			return c.helmRollback(args)
		}
		version := filepath.Base(filepath.Dir(args[2]))
		c.upgradeBegan <- struct{}{}
		c.mu.Lock()
		block := c.blockUpgrade
		c.mu.Unlock()
		if block != nil {
			select {
			case <-block:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.failUpgrade {
			c.revs = append(c.revs, helmRevision{Revision: len(c.revs) + 1, Status: "failed", AppVersion: strings.TrimPrefix(version, "v")})
			return nil, fail("helm upgrade", 1, "Error: UPGRADE FAILED: context deadline exceeded")
		}
		c.deploy(strings.TrimPrefix(version, "v"))
		return nil, nil
	}
	return nil, fail("helm", 1, "fake: unknown helm "+args[0])
}

func (c *fakeCluster) helmRollback(args []string) ([]byte, error) {
	{
		c.mu.Lock()
		defer c.mu.Unlock()
		rev, _ := strconv.Atoi(args[2])
		if _, ok := c.cms["sanset-incidents"]; ok && !slices.Contains(args, "--force-conflicts") {
			// Helm 4 (server-side apply) against a ConfigMap the api wrote.
			return nil, fail("helm rollback", 1, `Error: conflict occurred while applying object sanset/sanset-incidents /v1, Kind=ConfigMap: Apply failed with 1 conflict: conflict with "Go-http-client" using v1: .data.state`)
		}
		for _, r := range c.revs {
			if r.Revision == rev {
				if _, ok := c.cms["sanset-incidents"]; ok {
					c.cms["sanset-incidents"] = map[string]string{"state": ""} // the old revision's copy
				}
				for _, n := range []string{"sanset-views", "sanset-migrations"} {
					if _, ok := c.cms[n]; ok {
						c.cms[n] = map[string]string{} // the old revision's copy
					}
				}
				c.deploy(r.AppVersion)
				if v, ok := c.revSettings[rev]; ok {
					c.cms["sanset-settings"] = map[string]string{"settings.yaml": v}
					c.revSettings[len(c.revs)] = v
				}
				return nil, nil
			}
		}
		return nil, fail("helm rollback", 1, "release: not found")
	}
}

func (c *fakeCluster) deploy(app string) {
	for i := range c.revs {
		if c.revs[i].Status == "deployed" {
			c.revs[i].Status = "superseded"
		}
	}
	c.revs = append(c.revs, helmRevision{Revision: len(c.revs) + 1, Status: "deployed", Chart: "sanset-" + app, AppVersion: app})
	if c.revSettings == nil {
		c.revSettings = map[int]string{1: "# settings\n"}
	}
	if m := c.cms["sanset-settings"]; m != nil {
		c.revSettings[len(c.revs)] = m["settings.yaml"]
	}
}

func quietLog() *slog.Logger { return slog.New(slog.DiscardHandler) }

// --- harness: 3 agents on 127.0.0.1 ---------------------------------------------

type harness struct {
	t       *testing.T
	c       *fakeCluster
	names   []string
	cfgs    map[string]*AgentConfig
	agents  map[string]*Agent
	cancels map[string]context.CancelFunc
	done    map[string]chan struct{}
	priv    []byte
	hc      *http.Client // trusts the test CA
}

const testToken = "s3cret"

func newHarness(t *testing.T) *harness {
	t.Helper()
	pub, priv, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	caCrt, caKey := testCA(t)
	pool, err := CAPool(caCrt)
	if err != nil {
		t.Fatal(err)
	}
	trust := filepath.Join(t.TempDir(), "release.pub")
	os.WriteFile(trust, []byte(pub), 0o644)
	h := &harness{t: t, names: []string{"node-1", "node-2", "node-3"}, priv: []byte(priv),
		cfgs: map[string]*AgentConfig{}, agents: map[string]*Agent{}, cancels: map[string]context.CancelFunc{}, done: map[string]chan struct{}{}}
	h.hc = &http.Client{Transport: AgentTransport(pool)}
	h.c = newFakeCluster(h.names...)
	lns := map[string]net.Listener{}
	peers := map[string]string{}
	for _, n := range h.names {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		lns[n], peers[n] = ln, ln.Addr().String()
	}
	for _, n := range h.names {
		root := t.TempDir()
		k3sBin := filepath.Join(root, "k3s-bin")
		os.WriteFile(k3sBin, []byte("old k3s"), 0o755)
		h.cfgs[n] = &AgentConfig{
			NodeName: n, StateDir: filepath.Join(root, "state"), TrustFile: trust,
			ImagesDir: filepath.Join(root, "images"), K3sBinary: k3sBin, SelfPath: filepath.Join(root, "sanset-upgrade"),
			TLSCA: caCrt, TLSCAKey: caKey, K3sConfig: filepath.Join(root, "no-k3s-config.yaml"),
			Peers: peers, HealthTimeout: 300 * time.Millisecond, K3sTimeout: 300 * time.Millisecond,
			HelmTimeout: 10 * time.Second, PollEvery: 10 * time.Millisecond, LeaseDuration: 2 * time.Second,
		}
		os.MkdirAll(h.cfgs[n].ImagesDir, 0o755)
		h.start(n, lns[n])
	}
	t.Cleanup(func() {
		for _, n := range h.names {
			h.stop(n)
		}
	})
	return h
}

func (h *harness) start(n string, ln net.Listener) {
	ctx, cancel := context.WithCancel(context.Background())
	a := NewAgent(h.cfgs[n], &fakeRunner{c: h.c, node: n}, "v1.0.0")
	a.Log = quietLog()
	done := make(chan struct{})
	h.agents[n], h.cancels[n], h.done[n] = a, cancel, done
	go func() {
		defer close(done)
		if err := a.Serve(ctx, ln); err != nil {
			h.t.Errorf("serve %s: %v", n, err)
		}
	}()
}

func (h *harness) stop(n string) {
	h.cancels[n]()
	<-h.done[n]
}

func (h *harness) client(n string) *Client {
	return &Client{BaseURL: "https://" + h.cfgs[n].Peers[n], Token: testToken, HTTP: h.hc}
}

type bundleOpts struct {
	min, k3s string
	key      []byte // sign with another key
	tamper   bool
}

// bundle builds a signed upgrade file for version v.
func (h *harness) bundle(v string, o bundleOpts) string {
	t := h.t
	t.Helper()
	src := t.TempDir()
	os.MkdirAll(filepath.Join(src, "bin"), 0o755)
	os.WriteFile(filepath.Join(src, "chart.tgz"), []byte("chart "+v), 0o644)
	os.WriteFile(filepath.Join(src, "images.tar"), []byte("images "+v), 0o644)
	os.WriteFile(filepath.Join(src, "bin", "sanset"), []byte("sanset "+v), 0o755)
	os.WriteFile(filepath.Join(src, "bin", "helm"), []byte("helm"), 0o755)
	if o.k3s != "" {
		os.MkdirAll(filepath.Join(src, "k3s"), 0o755)
		os.WriteFile(filepath.Join(src, "k3s", "k3s"), []byte("k3s "+o.k3s), 0o755)
	}
	key := h.priv
	if o.key != nil {
		key = o.key
	}
	priv, err := ParsePrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	rel := Release{Version: v, MinUpgradeFrom: o.min, Chart: "chart.tgz", Images: "images.tar", Binary: "bin/sanset", Helm: "bin/helm",
		K3s: o.k3s, ImageList: []string{"sanset/sanset:" + strings.TrimPrefix(v, "v"), "victoriametrics/vmagent:v1.157.0"}}
	if err := Sign(src, rel, priv); err != nil {
		t.Fatal(err)
	}
	if o.tamper {
		os.WriteFile(filepath.Join(src, "images.tar"), []byte("evil images"), 0o644)
	}
	file := filepath.Join(t.TempDir(), "sanset-bundle-"+v+".tar.gz")
	tarGz(t, src, file, "sanset-bundle-"+v, nil)
	return file
}

func (h *harness) upload(n, file string, opt UploadOptions) (*Status, error) {
	f, err := os.Open(file)
	if err != nil {
		h.t.Fatal(err)
	}
	defer f.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return h.client(n).Upload(ctx, f, 0, opt)
}

// wait polls node n's agent until the run ends.
func (h *harness) wait(n string) Status {
	h.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		st, err := h.client(n).Status(context.Background())
		if err == nil && st.State != StateRunning {
			return *st
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.t.Fatal("run did not finish")
	return Status{}
}

func stepStates(st Status) string {
	var parts []string
	for _, s := range st.Steps {
		parts = append(parts, s.Name+"="+s.State)
	}
	return strings.Join(parts, " ")
}

func (h *harness) httpGet(t *testing.T, url, token string) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := h.hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// testCA writes a CA like k3s' server CA (EC P-256) and returns its files.
func testCA(t testing.TB) (crtFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "k3s-server-ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(10 * 365 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalECPrivateKey(key)
	dir := t.TempDir()
	crtFile, keyFile = filepath.Join(dir, "server-ca.crt"), filepath.Join(dir, "server-ca.key")
	os.WriteFile(crtFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
	os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600)
	return crtFile, keyFile
}
