package ci

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// helmBin is helm from $HELM or PATH; the test skips without one (CI's Go job
// has none; the helm job renders the chart).
func helmBin(t *testing.T) string {
	t.Helper()
	if h := os.Getenv("HELM"); h != "" {
		return h
	}
	h, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("no helm (set HELM)")
	}
	return h
}

func render(t *testing.T, chart string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(helmBin(t), append([]string{"template", "t", chart, "-n", "sanset", "--kube-version", "1.30.0"}, args...)...)
	out, err := cmd.Output()
	if ee, ok := err.(*exec.ExitError); ok {
		return string(out), &renderErr{string(ee.Stderr)}
	}
	return string(out), err
}

type renderErr struct{ s string }

func (e *renderErr) Error() string { return e.s }

// copyChart copies the chart (symlinks followed) and swaps values.yaml for
// values: what helm upgrade --reuse-values does (the new chart's templates and
// files with the old chart's defaults).
func copyChart(t *testing.T, values string) string {
	t.Helper()
	src := "../sanset"
	dst := filepath.Join(t.TempDir(), "sanset")
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		b, err := os.ReadFile(p) // follows the files/defaults.yaml symlink
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(values)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "values.yaml"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	return dst
}

// helm upgrade --reuse-values from a release of an older chart: its defaults
// lack api.incidents, upgrade, brain... The chart fills them in instead of
// stopping on "nil pointer evaluating interface {}.enabled".
func TestReuseValuesFromOlderChart(t *testing.T) {
	chart := copyChart(t, "testdata/old-chart-values.yaml")
	for _, extra := range [][]string{nil, {"-f", "../../bundle/site-values.example.yaml", "--set", "credentials.caConfigMap=sanset-ca"}, {"-f", "full-values.yaml"}} {
		out, err := render(t, chart, extra...)
		if err != nil {
			t.Fatalf("%v: %v", extra, err)
		}
		for _, want := range []string{"name: t-signouts", "name: t-incidents", "status_configmap: t-upgrade-status", "mountPath: /etc/sanset/session"} {
			if !strings.Contains(out, want) {
				t.Errorf("%v: no %q", extra, want)
			}
		}
	}
}

// The chart's own defaults are complete: nothing is filled in a normal install.
func TestDefaultsFileIsValues(t *testing.T) {
	a, err := os.ReadFile("../sanset/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("../sanset/files/defaults.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Fatal("files/defaults.yaml must be a symlink to ../values.yaml")
	}
}

// A kuparashit volume from the values (NFS here) replaces the default
// emptyDir: Helm merges the two, and a volume with two sources is refused.
func TestKuparashitVolumeOneSource(t *testing.T) {
	out, err := render(t, "../sanset", "-f", "full-values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	i := strings.Index(out, "        - name: kuparashit\n")
	if i < 0 {
		t.Fatal("no kuparashit volume")
	}
	vol := out[i : i+strings.Index(out[i:], "        - name: tmp")]
	if strings.Contains(vol, "emptyDir") || !strings.Contains(vol, "nfs:") {
		t.Errorf("kuparashit volume:\n%s", vol)
	}
	out, err = render(t, "../sanset")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "        - name: kuparashit\n          emptyDir: {}\n") {
		t.Error("default kuparashit volume is not the emptyDir")
	}
}

// A ca_file in /etc/sanset/ca with no CA ConfigMap or Secret mounted there
// stops the install with the fix, not the api pods on a missing file.
func TestCAFileNeedsCAMount(t *testing.T) {
	_, err := render(t, "../sanset", "-f", "../../bundle/site-values.example.yaml", "--set", "credentials.caConfigMap=")
	if err == nil || !strings.Contains(err.Error(), "credentials.caConfigMap") {
		t.Errorf("site example without a CA ConfigMap: %v", err)
	}
	if _, err := render(t, "../sanset", "-f", "../../bundle/site-values.example.yaml", "--set", "credentials.caConfigMap=", "--set", "credentials.caSecret=ca"); err != nil {
		t.Error(err)
	}
	if _, err := render(t, "../sanset"); err != nil {
		t.Error(err)
	}
}

// docs splits a render into its objects.
func docs(t *testing.T, out string) []map[string]any {
	t.Helper()
	var all []map[string]any
	dec := yaml.NewDecoder(strings.NewReader(out))
	for {
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			if err == io.EOF {
				return all
			}
			t.Fatal(err)
		}
		if m != nil {
			all = append(all, m)
		}
	}
}

func object(objs []map[string]any, kind, name string) map[string]any {
	for _, o := range objs {
		md, _ := o["metadata"].(map[string]any)
		if o["kind"] == kind && md["name"] == name {
			return o
		}
	}
	return nil
}

// vmauth (NodePort 30427) is reachable from any host that reaches a node:
// every read needs a sign-in (Grafana basic auth, SANset a bearer token),
// only Grafana's read paths are routed (no export, import, admin), and the
// api and collector send the token.
func TestVmauthSignIn(t *testing.T) {
	type authUser struct {
		Name        string `yaml:"name"`
		Username    string `yaml:"username"`
		Password    string `yaml:"password"`
		BearerToken string `yaml:"bearer_token"`
		URLMap      []struct {
			SrcPaths []string `yaml:"src_paths"`
		} `yaml:"url_map"`
	}
	type authCfg struct {
		Users        []authUser `yaml:"users"`
		Unauthorized *authUser  `yaml:"unauthorized_user"`
	}
	want := []string{"/api/v1/query", "/api/v1/query_range", "/api/v1/series", "/api/v1/labels", "/api/v1/label/[^/]+/values", "/api/v1/metadata", "/api/v1/status/buildinfo"}
	checkPaths := func(who string, u authUser) {
		t.Helper()
		// The shared route, then one /replica/<i>/ route per VictoriaMetrics
		// replica (2 by default) for SANset's reads when replica 0 is behind.
		if len(u.URLMap) != 3 {
			t.Fatalf("%s: url_map %+v", who, u.URLMap)
		}
		got := strings.Join(u.URLMap[0].SrcPaths, " ")
		for _, p := range want {
			if !strings.Contains(" "+got+" ", " "+p+" ") {
				t.Errorf("%s: %s not routed (Grafana needs it)", who, p)
			}
		}
		for i, r := range u.URLMap[1:] {
			if w := fmt.Sprintf("/replica/%d/api/v1/query /replica/%d/api/v1/query_range", i, i); strings.Join(r.SrcPaths, " ") != w {
				t.Errorf("%s: replica route %d is %v, want %s", who, i, r.SrcPaths, w)
			}
		}
		for _, r := range u.URLMap {
			for _, p := range r.SrcPaths {
				if strings.Contains(p, "export") || strings.Contains(p, "import") || strings.Contains(p, "write") || strings.Contains(p, "admin") || strings.Contains(p, ".+") || strings.Contains(p, "tsdb") {
					t.Errorf("%s: %s routed", who, p)
				}
			}
		}
	}
	readAuth := func(objs []map[string]any) authCfg {
		t.Helper()
		cm := object(objs, "ConfigMap", "t-vmauth")
		if cm == nil {
			t.Fatal("no vmauth ConfigMap")
		}
		var a authCfg
		if err := yaml.Unmarshal([]byte(cm["data"].(map[string]any)["auth.yml"].(string)), &a); err != nil {
			t.Fatal(err)
		}
		return a
	}
	metricsRead := func(objs []map[string]any, mode string) map[string]any {
		t.Helper()
		cm := object(objs, "ConfigMap", "t-config")
		if cm == nil {
			t.Fatal("no t-config")
		}
		var c map[string]any
		if err := yaml.Unmarshal([]byte(cm["data"].(map[string]any)["config.yaml"].(string)), &c); err != nil {
			t.Fatal(err)
		}
		sec, _ := c[mode].(map[string]any)
		m, _ := sec["metrics"].(map[string]any)
		return m
	}

	out, err := render(t, "../sanset")
	if err != nil {
		t.Fatal(err)
	}
	objs := docs(t, out)
	a := readAuth(objs)
	if a.Unauthorized != nil {
		t.Error("default vmauth has an unauthorized_user: reads need no sign-in")
	}
	if len(a.Users) != 2 || a.Users[0].Username != "grafana" || a.Users[0].Password != "%{VMAUTH_GRAFANA_PASSWORD}" || a.Users[1].BearerToken != "%{VMAUTH_SANSET_TOKEN}" {
		t.Fatalf("users: %+v", a.Users)
	}
	for _, u := range a.Users {
		checkPaths(u.Name, u)
	}
	sec := object(objs, "Secret", "t-vmauth-auth")
	if sec == nil {
		t.Fatal("no generated vmauth Secret")
	}
	if d, _ := sec["data"].(map[string]any); d["grafana-password"] == nil || d["sanset-token"] == nil || d["grafana-password"] == d["sanset-token"] {
		t.Errorf("Secret data: %v", d)
	}
	for _, mode := range []string{"api", "collector"} {
		if m := metricsRead(objs, mode); m["bearer_token_file"] != "/etc/sanset/vmauth/sanset-token" {
			t.Errorf("%s reads vmauth without the token: %v", mode, m)
		}
	}
	for _, name := range []string{"t-api", "t-collector"} {
		kind := "Deployment"
		if name == "t-collector" {
			kind = "StatefulSet"
		}
		o := object(objs, kind, name)
		if o == nil {
			t.Fatalf("no %s %s", kind, name)
		}
		b, _ := yaml.Marshal(o)
		if !strings.Contains(string(b), "mountPath: /etc/sanset/vmauth") || !strings.Contains(string(b), "secretName: t-vmauth-auth") {
			t.Errorf("%s: token not mounted", name)
		}
	}
	vd, _ := yaml.Marshal(object(objs, "Deployment", "t-vmauth"))
	if !strings.Contains(string(vd), "VMAUTH_GRAFANA_PASSWORD") || !strings.Contains(string(vd), "VMAUTH_SANSET_TOKEN") {
		t.Error("vmauth pod lacks the password environment")
	}

	// The site's own Secret: no generated one, vmauth and SANset use it.
	out, err = render(t, "../sanset", "--set", "vmauth.auth.existingSecret=site-vm")
	if err != nil {
		t.Fatal(err)
	}
	objs = docs(t, out)
	if object(objs, "Secret", "t-vmauth-auth") != nil {
		t.Error("Secret generated next to existingSecret")
	}
	if vd, _ := yaml.Marshal(object(objs, "Deployment", "t-vmauth")); !strings.Contains(string(vd), "name: site-vm") {
		t.Error("vmauth does not read existingSecret")
	}

	// Off (lab): open, but still read paths only; SANset sends no token.
	out, err = render(t, "../sanset", "--set", "vmauth.auth.enabled=false")
	if err != nil {
		t.Fatal(err)
	}
	objs = docs(t, out)
	a = readAuth(objs)
	if a.Unauthorized == nil || len(a.Users) != 0 {
		t.Fatalf("auth off: %+v", a)
	}
	checkPaths("unauthorized", *a.Unauthorized)
	if m := metricsRead(objs, "api"); m["bearer_token_file"] != nil {
		t.Errorf("auth off, api still sends a token: %v", m)
	}
	if object(objs, "Secret", "t-vmauth-auth") != nil {
		t.Error("auth off: Secret still generated")
	}

	// External VictoriaMetrics: no vmauth, its own credentials only.
	out, err = render(t, "../sanset", "-f", "external-values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	objs = docs(t, out)
	if object(objs, "ConfigMap", "t-vmauth") != nil || object(objs, "Secret", "t-vmauth-auth") != nil {
		t.Error("external: vmauth still deployed")
	}
	if m := metricsRead(objs, "api"); m["bearer_token_file"] == "/etc/sanset/vmauth/sanset-token" {
		t.Errorf("external: api sends the vmauth token: %v", m)
	}
}

// A component scaled to one replica must not get minAvailable 1: that allows
// zero disruptions and `kubectl drain` waits forever. Three nodes keep the
// documented floors.
func TestPDBAllowsDrainWithOneReplica(t *testing.T) {
	min := func(args ...string) map[string]any {
		t.Helper()
		out, err := render(t, "../sanset", args...)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]any{}
		for _, o := range docs(t, out) {
			if o["kind"] == "PodDisruptionBudget" {
				got[o["metadata"].(map[string]any)["name"].(string)] = o["spec"].(map[string]any)["minAvailable"]
			}
		}
		return got
	}
	for n, v := range min() {
		want := map[string]int{"t-api": 2, "t-collector": 1, "t-victoriametrics": 1, "t-vmagent": 1, "t-vmauth": 1, "t-vmfine": 1}[n]
		if v != want {
			t.Errorf("3-node default: %s minAvailable %v, want %d", n, v, want)
		}
	}
	got := min("--set", "api.replicas=1,collector.replicas=1,vmagent.replicas=1,victoriametrics.replicas=1,vmauth.replicas=1,vmfine.replicas=1")
	if len(got) != 6 {
		t.Fatalf("PDBs %v", got)
	}
	for n, v := range got {
		if v != 0 {
			t.Errorf("1 replica: %s minAvailable %v blocks every drain", n, v)
		}
	}
}

// The Harvest scrape job sends no stale markers: Harvest without sort_labels
// changes its label order each scrape, and vmagent's markers cut gaps into
// the live series (netapp.github.io/harvest prometheus-exporter, sort_labels).
func TestHarvestScrapeNoStaleMarkers(t *testing.T) {
	b, err := os.ReadFile("../sanset/templates/vmagent.yaml")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	i := strings.Index(s, "job_name: harvest")
	if i < 0 {
		t.Fatal("no harvest job in vmagent.yaml")
	}
	job := s[i:]
	if j := strings.Index(job, "static_configs:"); j > 0 {
		job = job[:j]
	}
	if !strings.Contains(job, "no_stale_markers: true") {
		t.Errorf("harvest job without no_stale_markers: true:\n%s", job)
	}
}

// Per-disk busy (harvest.diskPerDisk, default on): RestPerf polls SANset's
// trimmed sanset_disk.yaml (export_data on, mounted in the poller), ZapiPerf
// keeps the stock disk.yaml; off, RestPerf goes back to the stock template.
// An older chart's values (no diskPerDisk key) keep what they name.
func TestHarvestDiskPerDisk(t *testing.T) {
	poller := []string{"--set", "harvest.enabled=true", "--set", "harvest.pollers[0].name=ontap01", "--set", "harvest.pollers[0].addr=ontap01.example.local"}
	objects := func(out, collector string) string {
		i := strings.Index(out, "  "+collector+"-sanset.yaml: |")
		if i < 0 {
			t.Fatalf("no %s-sanset.yaml", collector)
		}
		loc := regexp.MustCompile(`\n  [a-z]`).FindStringIndex(out[i+10:]) // next key of the ConfigMap
		if loc == nil {
			return out[i:]
		}
		return out[i : i+10+loc[0]]
	}
	out, err := render(t, "../sanset", poller...)
	if err != nil {
		t.Fatal(err)
	}
	if rp := objects(out, "restperf"); !strings.Contains(rp, "Disk: sanset_disk.yaml") {
		t.Errorf("restperf objects without sanset_disk.yaml:\n%s", rp)
	}
	if zp := objects(out, "zapiperf"); !strings.Contains(zp, "Disk: disk.yaml") {
		t.Errorf("zapiperf must keep the stock disk.yaml:\n%s", zp)
	}
	for _, want := range []string{"  restperf-disk.yaml: |", "      - disk_busy_percent   => busy", "      - user_read_latency", "      - user_write_latency", "    export_data: true",
		"mountPath: /opt/harvest/conf/restperf/9.12.0/sanset_disk.yaml, subPath: restperf-disk.yaml"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	// Only the counters SANset reads: no capacity, chains, cp_* or shelf objects.
	i := strings.Index(out, "  restperf-disk.yaml: |")
	tmpl := out[i : i+strings.Index(out[i:], "  restperf-sanset.yaml: |")]
	for _, extra := range []string{"cp_read", "capacity", "user_read_chain", "io_queued", "fans", "- Disk:"} {
		if strings.Contains(tmpl, extra) {
			t.Errorf("sanset_disk.yaml asks %q", extra)
		}
	}
	out, err = render(t, "../sanset", append(poller, "--set", "harvest.diskPerDisk=false")...)
	if err != nil {
		t.Fatal(err)
	}
	if rp := objects(out, "restperf"); !strings.Contains(rp, "Disk: disk.yaml") || strings.Contains(rp, "sanset_disk.yaml") {
		t.Errorf("diskPerDisk false: restperf objects\n%s", rp)
	}
}
