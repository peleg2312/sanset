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
		{name: "kuparashit defaults", yaml: "collector: {inventory_dir: /inv}\nsources:\n  - {name: kup, type: kuparashit, url: https://kup, token_file: /t}\n",
			check: func(t *testing.T, c *Config) {
				s := c.Sources[0]
				if s.Interval.Duration != time.Hour || s.Kup.ESXPath != "/esx" || s.Kup.VMsPath != "/vm" || s.Kup.DSPath != "/ds" ||
					s.Kup.TokenHeader != "Authorization" || s.Kup.Prefix() != "Bearer " || c.Collector.KuparashitDir != "/inv/kuparashit" {
					t.Errorf("kuparashit defaults: %+v dir %q", s, c.Collector.KuparashitDir)
				}
			}},
		{name: "kuparashit own header, no prefix, paths", yaml: "collector: {kuparashit_dir: /k}\nsources:\n  - {name: kup, type: kuparashit, url: https://kup, token_env: T, interval: 30m, kuparashit: {token_header: X-Auth-Token, esx_path: \"api/esx?all=1\"}}\n",
			check: func(t *testing.T, c *Config) {
				s := c.Sources[0]
				if s.Interval.Duration != 30*time.Minute || s.Kup.Prefix() != "" || s.Kup.ESXPath != "/api/esx?all=1" || c.Collector.KuparashitDir != "/k" {
					t.Errorf("%+v", s)
				}
			}},
		{name: "kuparashit explicit empty prefix", yaml: "sources:\n  - {name: kup, type: kuparashit, url: https://kup, token_env: T, kuparashit: {token_prefix: \"\"}}\n",
			check: func(t *testing.T, c *Config) {
				if p := c.Sources[0].Kup.Prefix(); p != "" {
					t.Errorf("prefix %q", p)
				}
			}},
		{name: "kuparashit needs a token", yaml: "sources:\n  - {name: kup, type: kuparashit, url: https://kup}\n", wantErr: "token_file or token_env"},
		{name: "kuparashit two tokens", yaml: "sources:\n  - {name: kup, type: kuparashit, url: https://kup, token_env: T, token_file: /f}\n", wantErr: "token_file or token_env"},
		{name: "kuparashit bad header", yaml: "sources:\n  - {name: kup, type: kuparashit, url: https://kup, token_env: T, kuparashit: {token_header: \"X Y\"}}\n", wantErr: "not a header name"},
		{name: "unknown key", yaml: "sources:\n  - name: x\n    typo: 1\n", wantErr: "field typo not found"},
		{name: "http allowed", yaml: "sources:\n  - {name: x, type: mds, url: HTTP://x:80/ins, username: u, password_env: P}\n",
			check: func(t *testing.T, c *Config) {
				if u := c.Sources[0].URL; u != "http://x:80" {
					t.Errorf("url %q", u)
				}
			}},
		{name: "ftp refused", yaml: "sources:\n  - {name: x, type: aria, url: ftp://x, username: u, password_env: P}\n", wantErr: "https:// or http://"},
		{name: "duplicate", yaml: "sources:\n  - {name: x, type: aria, url: https://x, username: u, password_env: P}\n  - {name: x, type: aria, url: https://y, username: u, password_env: P}\n", wantErr: "duplicate"},
		{name: "two passwords", yaml: "sources:\n  - {name: x, type: aria, url: https://x, username: u, password_env: P, password_file: /f}\n", wantErr: "exactly one"},
		{name: "unknown type", yaml: "sources:\n  - {name: x, type: ontap, url: https://x, username: u, password_env: P}\n", wantErr: "unknown type"},
		{name: "vcenter: address and credentials only", yaml: "sources:\n  - {name: vc1, type: vcenter, url: https://vc1, username: u, password_env: P}\n",
			check: func(t *testing.T, c *Config) {
				s := c.Sources[0]
				if s.Budget.MaxSessions != 3 || s.Budget.MaxCallsPerSecond != 5 || s.Interval.Duration != 5*time.Minute {
					t.Errorf("defaults: %+v interval %v", s.Budget, s.Interval)
				}
			}},
		{name: "vcenter hidden option below 0", yaml: "sources:\n  - {name: vc1, type: vcenter, url: https://vc1, username: u, password_env: P, vcenter: {concurrency: -1}}\n", wantErr: "below 0"},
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

func TestAuthAndTLSValidation(t *testing.T) {
	base := "api:\n  auth:\n    ldap_urls: [ldaps://dc1:636]\n    domain: corp.local\n    group: G\n    session_key_file: /k\n"
	for _, tc := range []struct {
		name, extra, want string
		urls              string
	}{
		{"plain ldap refused", "", "in clear", "ldap://dc1:389"},
		{"plain ldap allowed, no CA", "    allow_plain_ldap: true\n", "", "ldap://dc1:389"},
		{"starttls needs ca_file", "    start_tls: true\n", "need ca_file", "ldap://dc1:389"},
		{"ldaps needs ca_file", "", "need ca_file", ""},
		{"ldaps without CA, skip check", "    insecure_skip_verify: true\n", "", ""},
		{"ok", "    ca_file: /etc/sanset/ca/ad.pem\n", "", ""},
		{"negative limit", "    ca_file: /c\n    max_failures: -1\n", "max_failures", ""},
		{"tls half", "    ca_file: /c\n  tls: {cert_file: /t.crt}\n", "api.tls", ""},
		{"tls both", "    ca_file: /c\n  tls: {cert_file: /t.crt, key_file: /t.key}\n", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.urls == "" {
				tc.urls = "ldaps://dc1:636"
			}
			if tc.urls == "" {
				tc.urls = "ldaps://dc1:636"
			}
			c, err := Parse([]byte(strings.Replace(base, "ldaps://dc1:636", tc.urls, 1) + tc.extra))
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				if c.API.Auth.MaxFailures != 1 || c.API.Auth.MaxFailuresPerIP != 20 {
					t.Errorf("defaults %+v", c.API.Auth)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err %v, want %q", err, tc.want)
			}
		})
	}
}

// A Secret key that is empty or starts with a byte order mark (a file made on
// Windows) must not be sent as a password: AD counts the refusal.
func TestPasswordFileForms(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name, content, want string
		err                 bool
	}{
		{"plain", "s3cret\n", "s3cret", false},
		{"crlf", "s3cret\r\n", "s3cret", false},
		{"bom", "\xef\xbb\xbfs3cret\r\n", "s3cret", false},
		{"inner space kept", " pa ss \n", " pa ss ", false},
		{"empty", "", "", true},
		{"only newline", "\r\n", "", true},
	} {
		p := filepath.Join(dir, tc.name)
		os.WriteFile(p, []byte(tc.content), 0o600)
		s := Source{Name: "x", PasswordFile: p}
		got, err := s.Password()
		if tc.err != (err != nil) || got != tc.want {
			t.Errorf("%s: %q, %v", tc.name, got, err)
		}
		tk, err := Source{Name: "x", TokenFile: p}.Token()
		if tc.err != (err != nil) || (!tc.err && tk != strings.TrimSpace(tc.want)) {
			t.Errorf("%s token: %q, %v", tc.name, tk, err)
		}
	}
	t.Setenv("SANSET_T_EMPTY", "")
	if _, err := (Source{Name: "x", PasswordEnv: "SANSET_T_EMPTY"}).Password(); err == nil {
		t.Error("empty env password accepted")
	}
}
