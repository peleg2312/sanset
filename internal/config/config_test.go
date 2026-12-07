package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		wantErr string // substring; empty = success
		check   func(t *testing.T, c *Config)
	}{
		{
			name: "defaults applied",
			yaml: `
sources:
  - name: aria-1
    type: aria
    url: https://aria1.example/
    username: ro
    password_file: /secrets/aria-1
  - name: u4p-1
    type: unisphere
    url: https://u4p1.example:8443
    username: monitor
    password_env: U4P1_PW
    interval: 10m
`,
			check: func(t *testing.T, c *Config) {
				a, u := c.Sources[0], c.Sources[1]
				if a.URL != "https://aria1.example" || a.Aria.BatchSize != 1000 || len(a.Aria.StatKeys) != 10 {
					t.Errorf("aria defaults: %+v", a)
				}
				if a.Deadline() != 3*time.Minute {
					t.Errorf("aria deadline %v, want 3m (60%% of 5m)", a.Deadline())
				}
				if u.Budget.MaxSessions != 1 || len(u.Unisphere.Categories) != 4 || u.Interval.Duration != 10*time.Minute {
					t.Errorf("unisphere defaults: %+v", u)
				}
			},
		},
		{name: "unknown key", yaml: "sources:\n  - name: x\n    typo: 1\n", wantErr: "field typo not found"},
		{name: "http refused", yaml: "sources:\n  - {name: x, type: aria, url: http://x, username: u, password_env: P}\n", wantErr: "https://"},
		{name: "duplicate", yaml: "sources:\n  - {name: x, type: aria, url: https://x, username: u, password_env: P}\n  - {name: x, type: aria, url: https://y, username: u, password_env: P}\n", wantErr: "duplicate"},
		{name: "two passwords", yaml: "sources:\n  - {name: x, type: aria, url: https://x, username: u, password_env: P, password_file: /f}\n", wantErr: "exactly one"},
		{name: "unknown type", yaml: "sources:\n  - {name: x, type: ontap, url: https://x, username: u, password_env: P}\n", wantErr: "unknown type"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, err := Parse([]byte(tc.yaml))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err %v, want containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			tc.check(t, c)
		})
	}
}

func TestPassword(t *testing.T) {
	f := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(f, []byte("s3cret\n"), 0o600)
	if pw, err := (Source{PasswordFile: f}).Password(); err != nil || pw != "s3cret" {
		t.Errorf("file: %q %v", pw, err)
	}
	t.Setenv("SANSET_PW_TEST", "e")
	if pw, err := (Source{PasswordEnv: "SANSET_PW_TEST"}).Password(); err != nil || pw != "e" {
		t.Errorf("env: %q %v", pw, err)
	}
	if _, err := (Source{Name: "x", PasswordEnv: "SANSET_PW_MISSING"}).Password(); err == nil {
		t.Error("missing env should fail")
	}
}

func TestExampleConfigParses(t *testing.T) {
	if _, err := Load("../../deploy/config.example.yaml"); err != nil {
		t.Fatal(err)
	}
}

func TestMDSValidation(t *testing.T) {
	base := `
sources:
  - name: mds-a1
    type: mds
    url: https://mds-a1:8443
    username: ro
    password_env: X
`
	c, err := Parse([]byte(base))
	if err != nil {
		t.Fatal(err)
	}
	s := c.Sources[0]
	if s.Budget.MaxSessions != 1 || len(s.MDS.CounterCommands) != 2 || !s.MDS.ReadZones() {
		t.Errorf("defaults %+v", s)
	}
	for _, bad := range []string{
		"    mds: {fabric: C}\n",
		"    mds: {counter_commands: [\"show interface ; reload\"]}\n",
		"    mds: {counter_commands: [\"configure terminal\"]}\n",
	} {
		if _, err := Parse([]byte(base + bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestOwnerRulesValidated(t *testing.T) {
	c := &Config{API: API{Owners: []OwnerRule{{Match: "^SG_(["}, {Match: "x", On: "vcenter"}}}}
	err := c.Validate()
	if err == nil || !strings.Contains(err.Error(), "api.owners[0]") || !strings.Contains(err.Error(), "api.owners[1]") {
		t.Fatalf("want both rules refused, got %v", err)
	}
}
