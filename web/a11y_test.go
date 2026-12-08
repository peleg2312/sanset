package web

// Accessibility guards on the UI sources (there is no JS test runner): colour contrast of the text tokens,
// reduced motion, Windows high contrast (forced colors) and screen-reader roles. Checked on the files in src/.

import (
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func readSrc(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("src", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func lum(hex string) float64 {
	hex = strings.TrimPrefix(hex, "#")
	var c [3]float64
	for i := range c {
		v, _ := strconv.ParseUint(hex[2*i:2*i+2], 16, 8)
		x := float64(v) / 255
		if x <= 0.03928 {
			c[i] = x / 12.92
		} else {
			c[i] = math.Pow((x+0.055)/1.055, 2.4)
		}
	}
	return 0.2126*c[0] + 0.7152*c[1] + 0.0722*c[2]
}

func contrast(a, b string) float64 {
	la, lb := lum(a), lum(b)
	return (math.Max(la, lb) + 0.05) / (math.Min(la, lb) + 0.05)
}

// tokens returns the custom properties of :root blocks; a later definition wins, like in the browser.
func tokens(css string) map[string]string {
	out := map[string]string{}
	for _, blk := range regexp.MustCompile(`(?s):root\s*\{(.*?)\}`).FindAllStringSubmatch(css, -1) {
		for _, m := range regexp.MustCompile(`(--[\w-]+):\s*(#[0-9a-fA-F]{6})\b`).FindAllStringSubmatch(blk[1], -1) {
			out[m[1]] = m[2]
		}
	}
	return out
}

func TestTextTokensContrast(t *testing.T) {
	tk := tokens(readSrc(t, "styles.css"))
	// Text colour on the grounds it is drawn on: page sand, panels, and the red tints of critical pills and callouts.
	for _, tc := range []struct{ fg, bg string }{
		{"--critical-ink", "#f8f3ec"}, {"--critical-ink", "#ffffff"}, {"--critical-ink", "#fbe9e3"}, {"--critical-ink", "#fdf1ed"},
		{"--warning", "#f8f3ec"}, {"--warning", "#ffffff"},
		{"--muted", "#f8f3ec"}, {"--muted", "#fbf7f2"}, {"--ink-2", "#f8f3ec"},
		{"--critical", "#ffffff"}, // the plain red is only for text on white (and fills)
		{"--fabric-a", "#f8f3ec"}, {"--fabric-a", "#ffffff"}, {"--fabric-b-ink", "#f8f3ec"}, {"--fabric-b-ink", "#ffffff"},
	} {
		fg := tk[tc.fg]
		if fg == "" {
			t.Fatalf("token %s missing", tc.fg)
		}
		if r := contrast(fg, tc.bg); r < 4.5 {
			t.Errorf("%s (%s) on %s: %.2f:1, want at least 4.5:1", tc.fg, fg, tc.bg, r)
		}
	}
}

// White text on the header's open-problems pill: both ends of its gradient.
func TestAlertsPillContrast(t *testing.T) {
	css := readSrc(t, "styles.css")
	ms := regexp.MustCompile(`\.alerts(?::hover)? \{[^}]*linear-gradient\(90deg, (#[0-9a-f]{6}), (#[0-9a-f]{6})\)`).FindAllStringSubmatch(css, -1)
	if len(ms) == 0 {
		t.Fatal("no .alerts gradient found")
	}
	for _, m := range ms {
		for _, c := range m[1:] {
			if r := contrast("#ffffff", c); r < 4.5 {
				t.Errorf("white on %s in .alerts: %.2f:1, want at least 4.5:1", c, r)
			}
		}
	}
}

// The plain critical red fails AA on its own tints: text on a tint uses --critical-ink.
func TestNoCriticalRedTextOnTints(t *testing.T) {
	tint := regexp.MustCompile(`background(?:-color)?:\s*(#fbe9e3|#fdf1ed|#fbe6de|#cf3f1c14)`)
	red := regexp.MustCompile(`(?:^|[;{\s])color:\s*var\(--critical\)`)
	err := fs.WalkDir(os.DirFS("src"), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".css") {
			return err
		}
		for i, line := range strings.Split(readSrc(t, p), "\n") {
			for _, rule := range strings.Split(line, "}") {
				if tint.MatchString(rule) && red.MatchString(rule) {
					t.Errorf("%s:%d: critical red text on a red tint (use var(--critical-ink)): %s", p, i+1, strings.TrimSpace(rule))
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestReducedMotion(t *testing.T) {
	css := readSrc(t, "styles.css")
	m := regexp.MustCompile(`@media \(prefers-reduced-motion: reduce\) \{([^\n]*)\}`).FindStringSubmatch(css)
	if m == nil {
		t.Fatal("no prefers-reduced-motion block in styles.css")
	}
	for _, want := range []string{"*::before", "*::after", "animation: none !important", "transition: none !important"} {
		if !strings.Contains(m[1], want) {
			t.Errorf("reduced-motion block lacks %q: %s", want, m[1])
		}
	}
	// Scrolls started from script ignore the CSS: they must go through smooth() (base.ts).
	err := fs.WalkDir(os.DirFS("src"), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".tsx") && !strings.HasSuffix(p, ".ts") {
			return err
		}
		if strings.Contains(readSrc(t, p), `behavior: "smooth"`) {
			t.Errorf("%s: scrolls with behavior \"smooth\"; use smooth() from base.ts so reduced motion is kept", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Windows high contrast repaints backgrounds with system colours: data drawn as colour must opt out,
// or the heatmap, scale keys, bars and status dots go blank.
func TestForcedColorsKeepsDataColours(t *testing.T) {
	css := readSrc(t, "styles.css")
	i := strings.Index(css, "@media (forced-colors: active)")
	if i < 0 {
		t.Fatal("no forced-colors block in styles.css")
	}
	blk := css[i:]
	adj := regexp.MustCompile(`(?s)[{}]([^{}]*)\{\s*forced-color-adjust: none;\s*\}`).FindStringSubmatch(blk)
	if adj == nil {
		t.Fatal("no forced-color-adjust: none rule for data colours")
	}
	for _, sel := range []string{".hc", ".legend i", ".dfill", ".ck-dot", ".lat-sw", ".st-iobar", ".ocp-bar", ".wi-track", ".wi-before", ".an-bars i"} {
		if !strings.Contains(adj[1], sel) {
			t.Errorf("forced colors: %s loses its colour (add it to the forced-color-adjust: none rule)", sel)
		}
	}
	for _, want := range []string{".nav a.active", `.seg button[aria-pressed="true"]`, `.tabs [aria-selected="true"]`, "input:focus-visible"} {
		if !strings.Contains(blk, want) {
			t.Errorf("forced colors: no rule for %s (selected/current/focus state would not show)", want)
		}
	}
}

// role="img" hides its children from screen readers; the SAN path has links and buttons inside.
func TestSanPathNotImageRole(t *testing.T) {
	src := readSrc(t, "components/SanPath.tsx")
	m := regexp.MustCompile(`<svg ref=\{pauseOffscreen\}[^>]*?role="(\w+)"`).FindStringSubmatch(src)
	if m == nil {
		t.Fatal("SAN path <svg> not found")
	}
	if m[1] == "img" && strings.Contains(src, `role="button"`) {
		t.Error(`SAN path <svg role="img"> holds buttons and links; use role="group"`)
	}
}

// A selected/pressed/current state drawn only as a fill or an inset shadow vanishes in Windows high contrast
// (backgrounds are repainted, shadows dropped). Each such rule needs a forced-colors rule for its state selector.
func TestForcedColorsSelectedStates(t *testing.T) {
	css := readSrc(t, "styles.css")
	i := strings.Index(css, "@media (forced-colors: active)")
	if i < 0 {
		t.Fatal("no forced-colors block in styles.css")
	}
	end := strings.Index(css[i:], "\n}\n")
	blk := css[i : i+end]
	comment := regexp.MustCompile(`(?s)/\*.*?\*/`)
	var forced []string
	for _, m := range regexp.MustCompile(`([^{}]+)\{`).FindAllStringSubmatch(comment.ReplaceAllString(blk, ""), -1) {
		for _, p := range strings.Split(m[1], ",") {
			if p = strings.TrimSpace(p); p != "" {
				forced = append(forced, p)
			}
		}
	}
	state := regexp.MustCompile(`\[aria-(pressed|selected|checked|current)(="(true|page)")?\]|\.(on|sel|active)\b`)
	shape := regexp.MustCompile(`outline|border(-[a-z]+)*:|text-decoration|font-weight|content:|transform`)
	err := fs.WalkDir(os.DirFS("src"), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".css") {
			return err
		}
		src := comment.ReplaceAllString(readSrc(t, p), "")
		if p == "styles.css" {
			src = strings.Replace(src, comment.ReplaceAllString(blk, ""), "", 1)
		}
		for _, m := range regexp.MustCompile(`([^{}@]+)\{([^{}]*)\}`).FindAllStringSubmatch(src, -1) {
			body := m[2]
			if !strings.Contains(body, "background") && !strings.Contains(body, "box-shadow") || shape.MatchString(body) {
				continue
			}
			for _, part := range strings.Split(m[1], ",") {
				part = strings.TrimSpace(part)
				if !state.MatchString(part) || strings.Contains(part, ":hover") || strings.Contains(part, ":active") || strings.Contains(part, ":focus") {
					continue
				}
				if regexp.MustCompile(`(^|\s)\.sel(\.|\s|$)`).MatchString(part) && !strings.Contains(part, "tr") {
					continue // .sel is also the <select> class
				}
				covered := false
				for _, f := range forced {
					if strings.Contains(part, f) {
						covered = true
						break
					}
				}
				if !covered {
					t.Errorf("%s: %q shows its state only as a fill or shadow; add an outline for it in the forced-colors block", p, part)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Switches: the knob is a filled dot, so it must keep a colour there.
	for _, want := range []string{".set-sw.set-sw {", ".set-sw.set-sw i", `.set-sw.set-sw[aria-checked="true"]`} {
		if !strings.Contains(blk, want) {
			t.Errorf("forced colors: no rule for %s (the switch state would not show)", want)
		}
	}
}

// role="listbox" promises role="option" children and arrow-key selection; a list of plain buttons inside one
// is read as an empty list. Use a plain list (with aria-label) unless the options are real options.
func TestListboxHasOptions(t *testing.T) {
	err := fs.WalkDir(os.DirFS("src"), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".tsx") {
			return err
		}
		src := readSrc(t, p)
		if strings.Contains(src, `role="listbox"`) && !strings.Contains(src, `role="option"`) {
			t.Errorf(`%s: role="listbox" without role="option" children`, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The fabric B orange is a fill/stroke colour (2.5:1 on white); text in fabric B uses --fabric-b-ink.
func TestNoFabricBOrangeText(t *testing.T) {
	bad := regexp.MustCompile(`(?:^|[;{\s])color:\s*(var\(--fabric-b\)|#e8902a|#b86610)`)
	err := fs.WalkDir(os.DirFS("src"), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".css") {
			return err
		}
		for i, line := range strings.Split(readSrc(t, p), "\n") {
			if bad.MatchString(line) {
				t.Errorf("%s:%d: fabric B orange as text (use var(--fabric-b-ink)): %s", p, i+1, strings.TrimSpace(line))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
