package api

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Every GET route (walked like TestEveryRouteSurvivesBadParams, so a page
// added later is covered too) on each absent-kind estate, with real path
// values where the estate has them and "nope" where it does not, plus the
// write-free POSTs the pages make (what if, change check). Nothing may 5xx;
// set ABSENT_DUMP=<dir> to keep every answer for reading.

// absentWalkCases adds sites to the kind cases: a site with no sites: list.
var absentWalkCases = append(slices.Clone(absentCases),
	absentCase{"no-sites", absentKinds},
	absentCase{"powermax-only-no-sites", []string{"unisphere"}},
)

// absentNoSites: cases built with no sites: list.
var absentNoSites = map[string]bool{"no-sites": true, "powermax-only-no-sites": true}

// -short (CI, under -race): no source, no switch, PowerMax only without sites.
var absentWalkShort = []string{"none", "no-mds", "powermax-only-no-sites"}

// firstField finds the first value of key (an object field at any depth) in a JSON body.
func firstField(b []byte, key string) string {
	var v any
	if json.Unmarshal(b, &v) != nil {
		return ""
	}
	var walk func(any) string
	walk = func(v any) string {
		switch x := v.(type) {
		case map[string]any:
			if s, ok := x[key]; ok {
				switch s := s.(type) {
				case string:
					if s != "" {
						return s
					}
				case float64:
					return fmt.Sprint(s)
				}
			}
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, k := range keys {
				if s := walk(x[k]); s != "" {
					return s
				}
			}
		case []any:
			for _, e := range x {
				if s := walk(e); s != "" {
					return s
				}
			}
		}
		return ""
	}
	return walk(v)
}

func TestAbsentSourcesEveryRoute(t *testing.T) {
	routes := routePatterns(t)
	dump := os.Getenv("ABSENT_DUMP")
	for _, c := range absentWalkCases {
		if testing.Short() && !slices.Contains(absentWalkShort, c.name) {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			a := newAbsent(t, c)
			get := func(p string) []byte {
				_, b := a.do(t, "GET", p, nil)
				return b
			}
			or := func(s, d string) string {
				if s == "" {
					return d
				}
				return s
			}
			vmb := get("/api/vms?limit=1")
			hb := get("/api/hosts?limit=1")
			val := map[string]map[string]string{
				"/api/vms/":    {"vc": or(firstField(vmb, "VC"), "nope"), "name": or(firstField(vmb, "Name"), "nope")},
				"/api/hosts":   {"vc": or(firstField(hb, "VC"), "nope"), "name": or(firstField(hb, "Name"), "nope")},
				"/api/arrays/": {"name": or(firstField(get("/api/arrays"), "Name"), "nope")},
				"/api/health/scores/": {"kind": or(firstField(get("/api/health/scores?limit=1"), "Kind"), "powermax"),
					"name": or(firstField(get("/api/health/scores?limit=1"), "Name"), "nope")},
				"/api/checks/":        {"id": or(firstField(get("/api/checks"), "ID"), "nope")},
				"/api/incidents/":     {"id": or(firstField(get("/api/incidents?limit=1"), "ID"), "nope")},
				"/api/advisories/":    {"id": or(firstField(get("/api/advisories"), "ID"), "nope")},
				"/api/memory/":        {"key": or(firstField(get("/api/memory"), "Key"), "nope")},
				"/api/export/estate/": {"sheet": "vms"},
			}
			naa := or(firstField(get("/api/luns?limit=1"), "NAA"), "nope")
			sw := or(firstField(get("/api/fabric/switch-health"), "Switch"), "nope")
			pick := func(path, name string) string {
				for pre, m := range val {
					if strings.HasPrefix(path, pre) && m[name] != "" {
						return m[name]
					}
				}
				switch name {
				case "naa":
					return naa
				case "switch":
					return sw
				}
				return "nope"
			}
			var paths []string
			for _, p := range routes {
				method, path, _ := strings.Cut(p, " ")
				if method != "GET" || path == "/api/system/upgrade" || path == "/metrics" || path == "/readyz" { // readyz answers 503 until the first warm pass, on purpose
					continue
				}
				paths = append(paths, fillPath(path, func(n string) string { return pick(path, n) }))
			}
			// The pages' own query strings for routes that need one.
			host := pick("/api/hosts", "name")
			paths = append(paths,
				"/api/impact?kind=host&value="+url.QueryEscape(host), "/api/impact?kind=switch&value="+url.QueryEscape(sw),
				"/api/impact?kind=array&value="+url.QueryEscape(pick("/api/arrays/", "name")), "/api/impact?kind=fabric&value=A",
				"/api/flows/luns?switch="+url.QueryEscape(sw), "/api/fabric/congestion?switch="+url.QueryEscape(sw),
				"/api/ontap/events?naa="+naa+"&since=7d", "/api/expiries?all=1", "/api/fabric/health?maps=0",
				"/api/memory/similar?vm="+url.QueryEscape(pick("/api/vms/", "name")), "/api/whatif/options?q=a",
				"/api/protection?platform=powermax", "/api/protection?platform=netapp", "/api/protection?platform=powerflex",
				"/api/contention?vc="+url.QueryEscape(pick("/api/vms/", "vc")), "/api/sites/objects?site=maof",
				"/api/capacity/find?kind=array&sort=name&limit=500", "/api/heatmap?platform=powerflex&range=24h",
				"/api/heatmap?platform=netapp&range=24h", "/api/health/scores?kind=mds", "/api/health/scores?kind=powerflex",
			)
			var bad []string
			for i, p := range paths {
				code, b := a.do(t, "GET", p, nil)
				if code >= 500 && !(code == 503 && strings.Contains(string(b), "is off")) { // memory off in this test server
					bad = append(bad, fmt.Sprintf("GET %s: %d %.200s", p, code, b))
				}
				if dump != "" {
					d := filepath.Join(dump, c.name)
					os.MkdirAll(d, 0o755)
					os.WriteFile(filepath.Join(d, fmt.Sprintf("%03d_%d_%s.json", i, code, regexp.MustCompile(`[^a-zA-Z0-9]+`).ReplaceAllString(p, "_"))), b, 0o644)
				}
			}
			for _, req := range []map[string]any{
				{"Action": "new", "IOPS": 5000, "MBs": 100, "SizeGB": 2000},
				{"Action": "scale", "Objects": []string{"vm:" + pick("/api/vms/", "name")}, "Factor": 2},
			} {
				if code, b := a.do(t, "POST", "/api/whatif", req); code >= 500 {
					bad = append(bad, fmt.Sprintf("POST /api/whatif %v: %d %.200s", req, code, b))
				} else if dump != "" {
					os.WriteFile(filepath.Join(dump, c.name, fmt.Sprintf("whatif_%v_%d.json", req["Action"], code)), b, 0o644)
				}
			}
			// No switch read: no host-to-array leg is "not logged in" (the LUN page said no route works).
			if !a.keep["mds"] {
				var ls struct{ Rows []struct{ NAA string } }
				json.Unmarshal(get("/api/luns?sort=-vms&limit=10"), &ls)
				for _, l := range ls.Rows {
					var dh struct{ Paths []DevicePath }
					json.Unmarshal(get("/api/luns/"+l.NAA+"/health"), &dh)
					for _, p := range dh.Paths {
						if !p.LoggedIn {
							bad = append(bad, fmt.Sprintf("LUN %s: leg %s/%s not logged in with no switch read", l.NAA, p.Host, p.WWPN))
							break
						}
					}
				}
			}
			// The report's all-clear lines name only kinds the site reads.
			var rep Report
			_, b := a.do(t, "GET", "/api/report", nil)
			json.Unmarshal(b, &rep)
			for _, sec := range rep.Sections {
				if sec.ID == "replication" && (!a.keep["netapp"] && strings.Contains(sec.Summary, "SnapMirror") || !a.keep["unisphere"] && strings.Contains(sec.Summary, "SRDF")) {
					bad = append(bad, fmt.Sprintf("report %s: %q", sec.ID, sec.Summary))
				}
			}
			for _, e := range bad {
				t.Error(e)
			}
			t.Logf("%d paths", len(paths))
		})
	}
}
