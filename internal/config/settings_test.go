package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLoadWithOverlay(t *testing.T) {
	dir := t.TempDir()
	ov := filepath.Join(dir, "settings.yaml")
	cfg := filepath.Join(dir, "config.yaml")
	os.WriteFile(cfg, []byte(`
api: {settings: {file: `+ov+`}}
sources:
  - {name: a, type: aria, url: https://a, username: ro, password_env: X}
`), 0o644)
	c, err := Load(cfg)
	if err != nil || len(c.Sources) != 1 || c.API.Thresholds.SlowMs != 5 {
		t.Fatalf("no overlay: %v %+v", err, c)
	}
	os.WriteFile(ov, []byte("thresholds: {slow_ms: 7}\nsources:\n  - {name: b, type: aria, url: https://b, username: ro, password_env: X, disabled: true}\n"), 0o644)
	c, err = Load(cfg)
	if err != nil || c.Sources[0].Name != "b" || c.API.Thresholds.SlowMs != 7 || c.API.Thresholds.SlowRatio != 2 || len(Enabled(c.Sources)) != 0 {
		t.Fatalf("overlay: %v %+v", err, c)
	}
	// A broken overlay never stops a pod: it starts from config.yaml alone.
	os.WriteFile(ov, []byte("sources: [{name: b, type: nope, url: https://b, username: ro, password_env: X}]\n"), 0o644)
	if c, err = Load(cfg); err != nil || c.Sources[0].Name != "a" {
		t.Fatalf("bad overlay: %v %+v", err, c)
	}
	os.WriteFile(ov, []byte("bogus: 1\n"), 0o644)
	if c, err = Load(cfg); err != nil || c.Sources[0].Name != "a" {
		t.Fatalf("unknown key overlay: %v", err)
	}
}

func TestThresholdsValidate(t *testing.T) {
	th := DefaultThresholds
	th.PortWarn = 95
	if len(th.validate()) == 0 {
		t.Fatal("warn above bad accepted")
	}
}

func TestAuthOverlay(t *testing.T) {
	base := &Config{API: API{Auth: Auth{LDAPURLs: []string{"ldaps://old:636"}, Domain: "old.local", Group: "Old", SessionKeyFile: "/k", CAFile: "/etc/sanset/ca/old.pem"}}}
	for _, tc := range []struct {
		name    string
		ov      *AuthOverlay
		urls    string
		group   string
		admin   string
		keyFile string
		on      bool
		bad     bool // CheckOverlay refuses
	}{
		{name: "none", ov: nil, urls: "ldaps://old:636", group: "Old", keyFile: "/k", on: true},
		{name: "replaces", ov: &AuthOverlay{LDAPURLs: []string{"ldaps://dc1:636", "ldaps://dc2:636"}, Domain: "corp.local", Group: "Users", AdminGroup: "Admins"},
			urls: "ldaps://dc1:636,ldaps://dc2:636", group: "Users", admin: "Admins", keyFile: "/k", on: true},
		{name: "fresh install", ov: &AuthOverlay{}, keyFile: "/k"},
		{name: "ca under /etc/sanset/ca", ov: &AuthOverlay{LDAPURLs: []string{"ldaps://dc1:636"}, CAFile: "/etc/sanset/ca/ad.pem"}, urls: "ldaps://dc1:636", keyFile: "/k", on: true},
		{name: "ca elsewhere", ov: &AuthOverlay{LDAPURLs: []string{"ldaps://dc1:636"}, CAFile: "/etc/passwd"}, urls: "ldaps://dc1:636", keyFile: "/k", on: true, bad: true},
		{name: "ca as config.yaml", ov: &AuthOverlay{LDAPURLs: []string{"ldaps://dc1:636"}, CAFile: "/etc/sanset/ca/old.pem"}, urls: "ldaps://dc1:636", keyFile: "/k", on: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := &Overlay{Auth: tc.ov}
			c := o.Apply(base)
			a := c.API.Auth
			if got := strings.Join(a.LDAPURLs, ","); got != tc.urls || a.Group != tc.group || a.AdminGroup != tc.admin || a.SessionKeyFile != tc.keyFile || a.Enabled() != tc.on {
				t.Fatalf("applied: %+v", a)
			}
			if err := CheckOverlay(base, o); (err != nil) != tc.bad {
				t.Fatalf("check: %v", err)
			}
			if base.API.Auth.Group != "Old" || base.API.Auth.LDAPURLs[0] != "ldaps://old:636" {
				t.Fatal("base changed")
			}
			// Round trip through YAML; the section is listed.
			b, err := MarshalOverlay(o)
			if err != nil {
				t.Fatal(err)
			}
			back, err := ParseOverlay(b)
			if err != nil || (tc.ov != nil) != (back.Auth != nil) || (tc.ov != nil) != slices.Contains(back.Sections(), "auth") {
				t.Fatalf("round trip: %v %s", err, b)
			}
		})
	}
}
