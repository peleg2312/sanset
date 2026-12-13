package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

// queryParams reads every query parameter name this package reads, so a
// parameter added later is fuzzed too.
func queryParams(t *testing.T) []string {
	t.Helper()
	files, _ := filepath.Glob("*.go")
	res := []*regexp.Regexp{
		regexp.MustCompile(`(?:q|Query\(\))\.(?:Get|Has)\("([a-zA-Z_0-9]+)"\)`),
		regexp.MustCompile(`intParam\(r, "([a-z_]+)"`),
		regexp.MustCompile(`Query\(\)\["([a-z_]+)"\]`),
		regexp.MustCompile(`FormValue\("([a-z_]+)"\)`),
	}
	seen := map[string]bool{"limit": true, "offset": true, "sort": true, "q": true}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, _ := os.ReadFile(f)
		for _, re := range res {
			for _, m := range re.FindAllStringSubmatch(string(b), -1) {
				seen[m[1]] = true
			}
		}
	}
	var out []string
	for k := range seen {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// badValues are what people (and old bookmarks, and scripts) send.
var badValues = []string{
	"", "-1", "0", "99999999999", "1e309", "NaN", "abc", "שלום", "vm 00001", strings.Repeat("x", 5000),
	`'"<>;%*\`, "\x00a", "a\nb", "../../etc/passwd", "-name", "-", "2026-13-45", "24h", "-24h", "9999h", "1ns",
}

// The fixture's real objects, then names that do not exist or are odd.
var pathValues = map[string][]string{
	"vc":      {"vc-a", "nope", "שלום", strings.Repeat("v", 3000)},
	"name":    {"db01", "esx-a1", "nope", "שלום", "a b"},
	"naa":     {"naa.600009700001200000015330303030ff", "nope", "שלום", "naa."},
	"switch":  {"mds-a", "nope", "שלום"},
	"id":      {"1", "-1", "nope", "99999999999999999999"},
	"kind":    {"sg", "array", "port", "bogus", ""},
	"section": {"thresholds", "nope"},
	"sheet":   {"vms.csv", "nope", "שלום"},
	"key":     {"sg:SG_PROD", "nope", "שלום"},
	"domain":  {"ucs-dc1", "nope", "שלום"},
	"side":    {"A", "c", ""},
	"system":  {"000120000153", "nope", "שלום"}, // fingerprints
}

func walkServer(t *testing.T) http.Handler {
	t.Helper()
	s, _ := settingsServer(t, config.EditorsEveryone)
	s.Snaps = &Snapshots{}
	if err := s.Snaps.LoadFile(fixtureDB(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Snaps.Close)
	vm := httptest.NewServer(fakeVM{})
	t.Cleanup(vm.Close)
	s.Metrics = &VMClient{URL: vm.URL}
	s.UI = fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}
	return s.Handler()
}

// fillPath puts v into every {x} of a route pattern.
func fillPath(path string, pick func(name string) string) string {
	return pathVar.ReplaceAllStringFunc(path, func(m string) string {
		name := strings.TrimSuffix(strings.Trim(m, "{}"), "...")
		return url.PathEscape(pick(name))
	})
}

// No route answers a bad parameter with a 5xx (other than "the store or
// source is not there": 502/503), a panic, a hang or a huge body.
func TestEveryRouteSurvivesBadParams(t *testing.T) {
	vals := badValues
	if testing.Short() {
		vals = []string{"", "-1", "99999999999", "abc", "שלום", strings.Repeat("x", 5000), `'"<>;%*\`, "\x00a"}
	}
	if raceOn && testing.Short() {
		// -race makes this walk ~17x slower (5 min of the 20-min race tier):
		// the values that found real bugs, the full set runs without -race.
		vals = []string{"", "-1", "abc", strings.Repeat("x", 5000), "\x00a"}
	}
	h := walkServer(t)
	params := queryParams(t)
	check := func(method, target, body string) {
		t.Helper()
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		start := time.Now()
		func() {
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("%s %s: panic %v", method, target, p)
				}
			}()
			h.ServeHTTP(rec, req)
		}()
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%s %.80s: took %s", method, target, d)
		}
		switch {
		case rec.Code == http.StatusBadGateway, rec.Code == http.StatusServiceUnavailable:
		case rec.Code >= 500:
			t.Errorf("%s %.120q: %d %.200s", method, target, rec.Code, rec.Body.String())
		case rec.Code >= 400 && !strings.Contains(rec.Body.String(), `"Error"`) && !strings.Contains(rec.Body.String(), `"error"`) && rec.Code != 405 && rec.Code != 404:
			t.Errorf("%s %.120q: %d without an error message: %.200s", method, target, rec.Code, rec.Body.String())
		}
		if n := rec.Body.Len(); n > 8<<20 {
			t.Errorf("%s %.80s: %d bytes", method, target, n)
		}
	}
	routes := routePatterns(t)
	for _, p := range routes {
		method, path, _ := strings.Cut(p, " ")
		if path == "/api/system/upgrade" && method == "POST" || path == "/api/settings/{section}" && method != "GET" {
			continue // uploads and settings writes have their own tests; a walk would change the fixture
		}
		// Path values: each odd value in each slot, the rest real.
		base := fillPath(path, func(n string) string { return pathValues[n][0] })
		for name, vals := range pathValues {
			if !strings.Contains(path, "{"+name) {
				continue
			}
			for _, v := range vals {
				check(method, fillPath(path, func(n string) string {
					if n == name {
						return v
					}
					return pathValues[n][0]
				}), "{}")
			}
		}
		if method != "GET" {
			for _, body := range []string{"{}", "null", "[]", `{"x":`, `"x"`, `{"q":"` + strings.Repeat("א", 20000) + `"}`, `{"value":1e999}`} {
				check(method, base, body)
			}
			continue
		}
		for _, name := range params {
			for _, v := range vals {
				check(method, base+"?"+url.Values{name: {v}}.Encode(), "")
			}
		}
		// Everything at once, and repeated.
		var all []string
		for _, name := range params {
			all = append(all, fmt.Sprintf("%s=1&%s=abc", name, name))
		}
		check(method, base+"?"+strings.Join(all, "&"), "")
		check(method, base+"?limit=100000000&offset=0", "")
		check(method, base+"?limit=50&offset=99999999", "")
		check("HEAD", base, "")
	}
	// Wrong methods: refused, never run.
	for _, p := range routes {
		method, path, _ := strings.Cut(p, " ")
		if method != "GET" {
			continue
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("PATCH", fillPath(path, func(n string) string { return pathValues[n][0] }), strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		if rec.Code < 400 || rec.Code >= 500 {
			t.Errorf("PATCH %s: %d, want 4xx", path, rec.Code)
		}
	}
}

// An old link to an object that is gone is a 404, not a metrics store fault
// (502 made the LUN page say the store was down).
func TestGoneObjectsAre404(t *testing.T) {
	h := walkServer(t)
	for _, p := range []string{
		"/api/luns/naa.6000097000012000000153303030ffff/health",
		"/api/luns/nope/health",
		"/api/luns/nope",
		"/api/vms/vc-a/nope",
		"/api/vms/vc-a/nope/hops",
		"/api/vms/vc-a/nope/diagnosis",
		"/api/hosts/vc-a/nope",
		"/api/fabric/nope",
	} {
		if code := get(t, h, p, nil); code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", p, code)
		}
	}
	if code := get(t, h, "/api/luns?group="+url.QueryEscape("x/a\x00b"), nil); code != http.StatusOK {
		t.Errorf("group with a NUL: %d, want 200 (no match)", code)
	}
}

// A query string that does not parse (a bare % typed in the address bar, or
// more than 10,000 parameters) is refused: Go drops such a query whole, so
// the list came back unfiltered as if it were the answer.
func TestBadQueryStringRefused(t *testing.T) {
	h := walkServer(t)
	many := strings.Repeat("group=x/sg&", 10001) + "q=db01"
	for _, q := range []string{"q=100%", "q=%zz", many} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/luns?"+q, nil))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "bad query string") {
			t.Errorf("%.40s: %d %s", q, rec.Code, rec.Body.String())
		}
	}
	if code := get(t, h, "/api/luns?q=100%25", nil); code != http.StatusOK {
		t.Errorf("encoded %%: %d", code)
	}
}
