package web

// Dark theme guards (docs/themes.md), next to the light ones in a11y_test.go: the dark tokens in theme.css
// reach 4.5:1 on the dark grounds, white text on the dark fills, and high contrast keeps the system colours.

import (
	"regexp"
	"strings"
	"testing"
)

func darkTokens(t *testing.T) map[string]string {
	t.Helper()
	m := regexp.MustCompile(`(?s):root\[data-theme="dark"\]\s*\{(.*?)\}`).FindStringSubmatch(readSrc(t, "theme.css"))
	if m == nil {
		t.Fatal("no dark token block in theme.css")
	}
	out := map[string]string{}
	for _, d := range regexp.MustCompile(`(--[\w-]+):\s*(#[0-9a-fA-F]{6})\b`).FindAllStringSubmatch(m[1], -1) {
		out[d[1]] = d[2]
	}
	return out
}

func TestDarkTokensContrast(t *testing.T) {
	tk := darkTokens(t)
	grounds := []string{tk["--sand"], tk["--sand-2"], tk["--panel"], tk["--line-2"]}
	for _, fg := range []string{"--ink", "--ink-2", "--muted", "--critical-ink", "--warning", "--ok", "--fabric-a", "--fabric-b-ink", "--on-fill"} {
		for _, bg := range grounds {
			if tk[fg] == "" || bg == "" {
				t.Fatalf("dark token %s or a ground missing", fg)
			}
			if fg == "--on-fill" {
				continue // light text for ink fills, checked below
			}
			if r := contrast(tk[fg], bg); r < 4.5 {
				t.Errorf("dark %s (%s) on %s: %.2f:1, want at least 4.5:1", fg, tk[fg], bg, r)
			}
		}
	}
	for _, fill := range []string{"--ink-fill", "--ink-2-fill", "--muted-fill", "--critical-ink-fill", "--warning-fill", "--ok-fill", "--fabric-a-fill", "--fabric-b-ink-fill"} {
		for _, fg := range []string{"#ffffff", tk["--on-fill"]} {
			if r := contrast(fg, tk[fill]); r < 4.5 {
				t.Errorf("%s on dark %s (%s): %.2f:1, want at least 4.5:1", fg, fill, tk[fill], r)
			}
		}
	}
}

// The dark theme must not repaint inside Windows high contrast (the system picks the colours there), and the
// canvas filter is switched off there.
func TestDarkThemeForcedColors(t *testing.T) {
	css := readSrc(t, "theme.css")
	if strings.Contains(css, "color-mix(") {
		t.Error("theme.css uses color-mix(): not in Chrome 109 / Firefox ESR 115")
	}
	i := strings.Index(css, "@media (forced-colors: active)")
	if i < 0 || !strings.Contains(css[i:], "filter: none") {
		t.Error("theme.css: no forced-colors rule that turns the canvas filter off")
	}
}
