package config

import (
	"os"
	"path/filepath"
	"testing"
)

// TestOverlayFromOlderReleaseStillLoads guards upgrades (docs/upgrades.md,
// "Keeping data and settings"). The Settings overlay lives in a ConfigMap that
// Helm never overwrites, so a new release must read what any older release
// wrote, and it is parsed with unknown keys refused (KnownFields). The rule is
// expand, then contract:
//
//   - never remove or rename a config.yaml or overlay key in one step: first
//     release reads the old key (and maybe writes the new one), the old key is
//     dropped only once no supported release (min_upgrade_from) writes it;
//   - never tighten validation so that a value an older release accepted
//     is refused, without accepting and translating the old value first;
//   - add a new fixture under testdata/overlays/ whenever the overlay format
//     changes, written by that release's MarshalOverlay; never edit or delete
//     an old one while its release can still be upgraded from.
//
// If this test fails, the change would make `sanset config check` stop an
// upgrade on a site that saved settings with an older release (or make pods
// fall back to config.yaml alone after one).
func TestOverlayFromOlderReleaseStillLoads(t *testing.T) {
	const example = "../../deploy/config.example.yaml"
	if _, _, err := LoadStrict(example, filepath.Join(t.TempDir(), "none.yaml")); err == nil {
		t.Error("an explicit overlay path that does not exist must fail")
	}
	// The example with no overlay (its default overlay path does not exist here).
	if _, c, err := LoadStrict(example, ""); err != nil || len(c.Sources) == 0 {
		t.Fatalf("%s: %v", example, err)
	}
	fixtures, _ := filepath.Glob("testdata/overlays/*.yaml")
	if len(fixtures) == 0 {
		t.Fatal("no overlay fixtures in testdata/overlays")
	}
	for _, f := range fixtures {
		t.Run(filepath.Base(f), func(t *testing.T) {
			st, c, err := LoadStrict(example, f)
			if err != nil {
				t.Fatalf("older overlay no longer loads: %v", err)
			}
			// Every section of the fixture must still take effect, not just parse.
			want := []string{"sources", "owners", "checks", "apps", "thresholds", "ai", "auth", "metrics"}
			if got := st.Overlay.Sections(); len(got) != len(want) {
				t.Errorf("sections %v, want %v", got, want)
			}
			if len(c.Sources) != 6 || c.API.Thresholds.SlowMs != 7 || c.API.Auth.AdminGroup == "" || c.Metrics.URL == "" ||
				len(c.API.Apps.Rules) == 0 || len(c.API.CheckIgnores) == 0 || len(st.Overlay.History) == 0 {
				t.Errorf("overlay sections lost on load: %+v", st.Overlay.Sections())
			}
			// And the overlay round-trips through today's writer.
			b, err := MarshalOverlay(st.Overlay)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ParseOverlay(b); err != nil {
				t.Errorf("rewritten overlay does not parse: %v", err)
			}
		})
	}
}

// TestLoadStrict: where Load falls back to config.yaml alone, LoadStrict fails.
func TestLoadStrict(t *testing.T) {
	dir := t.TempDir()
	ov := filepath.Join(dir, "settings.yaml")
	cfg := filepath.Join(dir, "config.yaml")
	os.WriteFile(cfg, []byte("api: {settings: {file: "+ov+"}}\nsources:\n  - {name: a, type: aria, url: https://a, username: ro, password_env: X}\n"), 0o644)
	for _, c := range []struct {
		name, overlay string
		ok            bool
	}{
		{"no overlay file", "", true},
		{"good", "thresholds: {slow_ms: 7}\n", true},
		{"unknown key", "bogus: 1\n", false},
		{"does not validate", "sources: [{name: b, type: nope, url: https://b, username: ro, password_env: X}]\n", false},
		{"bad yaml", "sources: [\n", false},
	} {
		os.Remove(ov)
		if c.overlay != "" {
			os.WriteFile(ov, []byte(c.overlay), 0o644)
		}
		_, _, err := LoadStrict(cfg, "")
		if (err == nil) != c.ok {
			t.Errorf("%s: err %v", c.name, err)
		}
		if _, err := Load(cfg); err != nil {
			t.Errorf("%s: Load must still fall back: %v", c.name, err)
		}
	}
	os.WriteFile(cfg, []byte("sources:\n  - {name: a, type: aria, url: http://a, username: ro, password_env: X}\n"), 0o644)
	if _, _, err := LoadStrict(cfg, ov); err == nil {
		t.Error("an invalid config.yaml must fail")
	}
}
