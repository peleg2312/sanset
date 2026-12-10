package config

import "testing"

// Site 2026-12-10: OpenShift sources saved on the screen in v1.0.9 (token
// style) kept winning over config.yaml's user name + password.
func TestOverlaySourcesFollowConfigSignIn(t *testing.T) {
	cfgSrc := Source{Name: "ocp-1", Type: "openshift", URL: "https://api.ocp1:6443", Username: "gilad", PasswordFile: "/etc/sanset/secrets/ocp-pw"}
	old := Source{Name: "ocp-1", Type: "openshift", URL: "https://api.ocp1:6443", TokenFile: "/etc/sanset/secrets/ocp-token", Site: "maof"}
	base := &Config{Sources: []Source{cfgSrc, {Name: "aria-1", Type: "aria"}}}

	// Overlay saved before the stamp existed: config.yaml's sign-in wins,
	// the screen's other fields stay, no source is added.
	ov := &Overlay{Sources: &[]Source{old}}
	got := ov.Apply(base).Sources
	if len(got) != 1 || got[0].Username != "gilad" || got[0].TokenFile != "" || got[0].Site != "maof" {
		t.Fatalf("pre-stamp overlay: %+v", got)
	}

	// Saved now: the screen's sign-in wins until config.yaml changes it.
	ov = &Overlay{Sources: &[]Source{old}}
	ov.StampSources(base)
	if got := ov.Apply(base).Sources; got[0].TokenFile == "" || got[0].Username != "" {
		t.Fatalf("stamped overlay lost the screen's sign-in: %+v", got[0])
	}
	if got := ov.Apply(base).Sources; len(got) != 1 {
		t.Fatalf("source deleted on the screen came back: %d", len(got))
	}
	changed := &Config{Sources: []Source{cfgSrc, {Name: "aria-1", Type: "aria"}, {Name: "ocp-2", Type: "openshift"}}}
	changed.Sources[0].PasswordFile = "/etc/sanset/secrets/ocp-pw2"
	got = ov.Apply(changed).Sources
	if got[0].Username != "gilad" || got[0].PasswordFile != "/etc/sanset/secrets/ocp-pw2" || got[0].TokenFile != "" {
		t.Fatalf("config.yaml change after the save ignored: %+v", got[0])
	}
	if len(got) != 2 || got[1].Name != "ocp-2" {
		t.Fatalf("source new in config.yaml not added: %+v", got)
	}
}
