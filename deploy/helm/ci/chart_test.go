package ci

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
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
