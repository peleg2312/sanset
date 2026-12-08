// Package bundle holds tests for the air-gap bundle scripts.
package bundle

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// k3s_config_add must put each line on its own line, also after a
// config.yaml written by hand without a final newline.
func TestK3sConfigAdd(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	tests := []struct {
		name, before, want string
		missing            bool
	}{
		{"no file", "", "selinux: true\n", true},
		{"empty file", "", "selinux: true\n", false},
		{"ends with newline", "etcd-snapshot-retention: 28\n", "etcd-snapshot-retention: 28\nselinux: true\n", false},
		{"no final newline", "etcd-snapshot-retention: 28", "etcd-snapshot-retention: 28\nselinux: true\n", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := filepath.Join(t.TempDir(), "rancher", "k3s", "config.yaml")
			if !tc.missing {
				if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(f, []byte(tc.before), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			// Load only the function from install.sh, then call it.
			script := `eval "$(sed -n '/^k3s_config_add() {/,/^}/p' install.sh)" && k3s_config_add "selinux: true" "$1"`
			out, err := exec.Command("bash", "-c", script, "bash", f).CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			got, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("config.yaml = %q, want %q", got, tc.want)
			}
		})
	}
}
