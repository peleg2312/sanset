package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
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

func TestBadOverlayKeepsSignIn(t *testing.T) {
	// Sign-in set on the Settings screen lives only in the overlay. When
	// another section stops validating (a new check after an upgrade) or the
	// file has a key this version does not know (a rollback), a restarted
	// pod must still require sign-in, not come up open.
	dir := t.TempDir()
	ov := filepath.Join(dir, "settings.yaml")
	cfg := filepath.Join(dir, "config.yaml")
	os.WriteFile(cfg, []byte(`
api: {settings: {file: `+ov+`}, auth: {session_key_file: /k}}
sources:
  - {name: a, type: aria, url: https://a, username: ro, password_env: X}
`), 0o644)
	auth := "auth: {ldap_urls: [ldaps://dc1:636], domain: corp.local, group: SANset Users, admin_group: SANset Admins, ca_file: /etc/sanset/ca/ad.pem}\n"
	for _, tc := range []struct{ name, overlay string }{
		{"bad sources", auth + "thresholds: {slow_ms: 7}\nsources: [{name: b, type: nope, url: https://b, username: ro, password_env: X}]\n"},
		{"unknown key (rollback)", auth + "thresholds: {slow_ms: 7}\nfuture_section: {x: 1}\n"},
		{"unknown field in a section", auth + "thresholds: {slow_ms: 7, new_limit: 3}\n"},
	} {
		os.WriteFile(ov, []byte(tc.overlay), 0o644)
		c, err := Load(cfg)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !c.API.Auth.Enabled() || c.API.Auth.Group != "SANset Users" {
			t.Errorf("%s: sign-in dropped: %+v", tc.name, c.API.Auth)
		}
		if c.Sources[0].Name != "a" {
			t.Errorf("%s: sources %+v", tc.name, c.Sources)
		}
		if tc.name != "unknown field in a section" && c.API.Thresholds.SlowMs != 7 {
			t.Errorf("%s: a good section was dropped too: slow_ms %v", tc.name, c.API.Thresholds.SlowMs)
		}
	}
}

func TestCheckOverlaySecrets(t *testing.T) {
	base := &Config{API: API{
		Auth:      Auth{SessionKeyFile: "/etc/sanset/session/session-key"},
		MCP:       MCP{TokensFile: "/etc/sanset/secrets/mcp-tokens"},
		AI:        AI{KeyFile: "/etc/sanset/secrets/ai-key"},
		Incidents: Incidents{WebhookTokenFile: "/etc/sanset/secrets/grafana-webhook-token"},
	}, Brain: Brain{TokenFile: "/etc/sanset/secrets/brain-token"}, Sources: []Source{{Name: "k", Type: TypeKuparashit, TokenEnv: "KUP_TOKEN"}, {Name: "unis01", Type: TypeUnisphere, PasswordFile: "/etc/sanset/secrets/unis01-password"}}}
	src := func(s Source) *Overlay { return &Overlay{Sources: &[]Source{s}} }
	m := func(l MetricsLive) *Overlay { return &Overlay{Metrics: &l} }
	for _, tc := range []struct {
		name string
		ov   *Overlay
		want string // "" = accepted
	}{
		{"kup token file in secrets", src(Source{Name: "k", Type: TypeKuparashit, TokenFile: "/etc/sanset/secrets/kup-token"}), ""},
		{"kup token file = MCP tokens", src(Source{Name: "k", Type: TypeKuparashit, TokenFile: "/etc/sanset/secrets/mcp-tokens"}), "holds a SANset secret"},
		{"kup token file = session key", src(Source{Name: "k", Type: TypeKuparashit, TokenFile: "/etc/sanset/session/session-key"}), "holds a SANset secret"},
		{"kup token file elsewhere", src(Source{Name: "k", Type: TypeKuparashit, TokenFile: "/proc/self/environ"}), "token_file must be under"},
		{"kup token env from config.yaml", src(Source{Name: "k", Type: TypeKuparashit, TokenEnv: "KUP_TOKEN"}), ""},
		{"kup token env new", src(Source{Name: "k", Type: TypeKuparashit, TokenEnv: "HOME"}), "token_env HOME"},
		{"metrics key", m(MetricsLive{URL: "http://vm:8428", RemoteAuth: RemoteAuth{Username: "u", PasswordKey: "vm-pass"}}), ""},
		{"metrics key = AI key", m(MetricsLive{URL: "http://evil:8428", RemoteAuth: RemoteAuth{BearerTokenKey: "ai-key"}}), "holds a SANset secret"},
		{"metrics key = brain token", m(MetricsLive{URL: "http://evil:8428", RemoteAuth: RemoteAuth{BearerTokenKey: "brain-token"}}), "holds a SANset secret"},
		{"metrics key = a source password", m(MetricsLive{URL: "http://evil:8428", RemoteAuth: RemoteAuth{Username: "u", PasswordKey: "unis01-password"}}), "source unis01's password"},
		{"harvest key = a screen-added source token", &Overlay{Metrics: &MetricsLive{Harvest: HarvestLive{URL: "http://h:9090", RemoteAuth: RemoteAuth{BearerTokenKey: "kup2-token"}}},
			Sources: &[]Source{{Name: "kup2", Type: TypeKuparashit, TokenFile: "/etc/sanset/secrets/kup2-token"}}}, "source kup2's password"},
		{"metrics key = Grafana webhook token", m(MetricsLive{URL: "http://evil:8428", RemoteAuth: RemoteAuth{BearerTokenKey: "grafana-webhook-token"}}), "holds a SANset secret"},
		{"harvest key = MCP tokens", m(MetricsLive{Harvest: HarvestLive{URL: "http://h:9090", RemoteAuth: RemoteAuth{Username: "u", PasswordKey: "../secrets/mcp-tokens"}}}), "holds a SANset secret"},
	} {
		err := CheckOverlay(base, tc.ov)
		if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}

// An overlay that no longer parses strictly (a key from a newer SANset after
// a rollback) or no longer validates still keeps every section that does:
// maintenance windows, acks, expiries and golden rules included, so a
// rollback does not wake people for a window they already set.
func TestBadOverlayKeepsEverySection(t *testing.T) {
	dir := t.TempDir()
	ov := filepath.Join(dir, "settings.yaml")
	cfg := filepath.Join(dir, "config.yaml")
	os.WriteFile(cfg, []byte("api: {settings: {file: "+ov+"}}\n"), 0o644)
	good := `
triage:
  windows: [{id: w1, object: "host:esx01", from: "2026-12-08T10:00:00Z", to: "2026-12-08T12:00:00Z"}]
  marks: [{key: "check:x|y", ack: true}]
expiries: [{name: PowerMax support, ends: "2027-03-31"}]
golden: [{name: ntp, match: "ntp server"}]
checks: [{check: host_single_hba, object: "esx*", reason: on purpose}]
`
	for name, extra := range map[string]string{
		"unknown key":       "from_newer_release: 1\n",
		"bad other section": "sources: [{name: b, type: nope, url: https://b, username: ro, password_env: X}]\n",
	} {
		os.WriteFile(ov, []byte(good+extra), 0o644)
		c, err := Load(cfg)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(c.API.Triage.Windows) != 1 || len(c.API.Triage.Marks) != 1 {
			t.Errorf("%s: triage lost: %+v", name, c.API.Triage)
		}
		if len(c.API.Expiries) != 1 || len(c.API.GoldenRules) != 1 || len(c.API.CheckIgnores) != 1 {
			t.Errorf("%s: expiries %d, golden %d, checks %d", name, len(c.API.Expiries), len(c.API.GoldenRules), len(c.API.CheckIgnores))
		}
	}
}

// Every overlay section is listed by Sections and read back by the lenient
// reader, so a new section cannot be forgotten in the fallback paths.
func TestEveryOverlaySectionHandled(t *testing.T) {
	ot := reflect.TypeOf(Overlay{})
	for i := 0; i < ot.NumField(); i++ {
		f := ot.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if f.Type.Kind() != reflect.Pointer || name == "metrics_db" { // metrics_db: legacy, ignored
			continue
		}
		var o Overlay
		reflect.ValueOf(&o).Elem().Field(i).Set(reflect.New(f.Type.Elem()))
		if !slices.Contains(o.Sections(), name) {
			t.Errorf("Sections() leaves out %s", name)
		}
		b, err := yaml.Marshal(&o)
		if err != nil {
			t.Fatal(err)
		}
		if reflect.ValueOf(lenientOverlay(b)).Elem().Field(i).IsNil() {
			t.Errorf("lenientOverlay drops %s (%s)", name, b)
		}
	}
}

func TestParseOverlayCommentOnly(t *testing.T) {
	for _, in := range []string{"# saved from the Settings screen\n", "---\n", "--- # empty\n"} {
		o, err := ParseOverlay([]byte(in))
		if err != nil || o == nil {
			t.Fatalf("%q: %v", in, err)
		}
	}
}
