package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// leakRows walks a JSON answer and returns the objects (or table rows) that
// name something at another site and nothing at site.
func leakRows(v any, site string, names map[string]string, path string, out *[]string) {
	leaf := func(m map[string]any) (other, here string) {
		for k, e := range m {
			var vals []string
			switch x := e.(type) {
			case string:
				vals = []string{x}
			case []any:
				for _, y := range x {
					if s, ok := y.(string); ok {
						vals = append(vals, s)
					}
				}
			}
			for _, s := range vals {
				switch at := siteOfName(s, names); {
				case at == site:
					here = k + "=" + s
				case at != "":
					other = k + "=" + s
				}
			}
		}
		return
	}
	switch x := v.(type) {
	case []any:
		for i, e := range x {
			leakRows(e, site, names, fmt.Sprintf("%s[%d]", path, i), out)
		}
	case map[string]any:
		if other, here := leaf(x); other != "" && here == "" {
			*out = append(*out, path+" "+other)
		}
		for k, e := range x {
			leakRows(e, site, names, path+"."+k, out)
		}
	}
}

func TestSiteWalkNoLeaks(t *testing.T) {
	if testing.Short() {
		t.Skip("full demo estate")
	}
	a := newAbsent(t, absentCase{"all", absentKinds})
	ref, err := a.srv.Snaps.Acquire()
	if err != nil {
		t.Fatal(err)
	}
	names := ref.Snap.NameSites(t.Context())
	ref.Release()
	routes := routePatterns(t)
	for _, site := range []string{"maof", "fn"} {
		for _, p := range routes {
			method, path, _ := strings.Cut(p, " ")
			if method != "GET" || strings.Contains(path, "{") || path == "/api/system/upgrade" || path == "/metrics" || path == "/readyz" || strings.HasPrefix(path, "/api/export") || strings.HasPrefix(path, "/api/sites") || path == "/api/sources" || path == "/api/openapi.json" {
				continue
			}
			u := path + "?site=" + site
			code, b := a.do(t, "GET", u, nil)
			if code != 200 {
				continue
			}
			var v any
			if json.Unmarshal(b, &v) != nil {
				continue
			}
			var out []string
			leakRows(v, site, names, "", &out)
			if len(out) > 0 {
				n := len(out)
				if n > 4 {
					out = out[:4]
				}
				t.Errorf("GET %s: %d rows at another site, e.g. %v", u, n, out)
			}
		}
	}
}

// A list the generic filter cut keeps its Total: the count must follow the rows.
func TestSiteWalkTotals(t *testing.T) {
	if testing.Short() {
		t.Skip("full demo estate")
	}
	a := newAbsent(t, absentCase{"all", absentKinds})
	for _, p := range routePatterns(t) {
		method, path, _ := strings.Cut(p, " ")
		if method != "GET" || strings.Contains(path, "{") || strings.HasPrefix(path, "/api/export") || strings.HasPrefix(path, "/api/sites") || path == "/api/system/upgrade" || path == "/metrics" || path == "/readyz" {
			continue
		}
		for _, site := range []string{"maof", "fn"} {
			code, b := a.do(t, "GET", path+"?site="+site+"&limit=1000", nil)
			if code != 200 {
				continue
			}
			_, b0 := a.do(t, "GET", path+"?limit=1000", nil)
			var v, v0 map[string]any
			if json.Unmarshal(b, &v) != nil || json.Unmarshal(b0, &v0) != nil {
				continue
			}
			for k, rows := range v {
				l, ok := rows.([]any)
				l0, ok0 := v0[k].([]any)
				if !ok || !ok0 || len(l) >= len(l0) || (k != "Rows" && k != "Items") {
					continue
				}
				for _, tk := range []string{"Total", "TotalCount", "Count"} {
					if n, ok := v[tk].(float64); ok && int(n) != len(l) && int(n) <= len(l0) && len(l) < 1000 {
						t.Errorf("GET %s site=%s: %s has %d rows (all sites %d) but %s = %v", path, site, k, len(l), len(l0), tk, n)
					}
				}
			}
		}
	}
}

// Search, the AI's tools and the exports at a picked site hold nothing of another site.
func TestSiteSearchExportTools(t *testing.T) {
	if testing.Short() {
		t.Skip("full demo estate")
	}
	a := newAbsent(t, absentCase{"all", absentKinds})
	ref, err := a.srv.Snaps.Acquire()
	if err != nil {
		t.Fatal(err)
	}
	names := ref.Snap.NameSites(t.Context())
	ref.Release()
	for _, site := range []string{"maof", "fn"} {
		var paths []string
		for _, q := range []string{"esx", "ora", "000197", "mds", "prod", "a", "vc"} {
			paths = append(paths, "/api/search?q="+q+"&site="+site)
		}
		for _, p := range paths {
			code, b := a.do(t, "GET", p, nil)
			var v any
			if code != 200 || json.Unmarshal(b, &v) != nil {
				t.Errorf("GET %s: %d", p, code)
				continue
			}
			var out []string
			leakRows(v, site, names, "", &out)
			if len(out) > 0 {
				t.Errorf("GET %s: %v", p, out[:min(3, len(out))])
			}
		}
		for _, sheet := range []string{"vms", "hosts", "luns"} {
			p := "/api/export/estate/" + sheet + ".csv?site=" + site
			code, b := a.do(t, "GET", p, nil)
			if code != 200 {
				t.Errorf("GET %s: %d", p, code)
				continue
			}
			_, all := a.do(t, "GET", "/api/export/estate/"+sheet+".csv", nil)
			if site == "fn" && len(b) >= len(all) { // the demo has every VM and host at maof
				t.Errorf("GET %s: %d bytes, all sites %d: nothing cut", p, len(b), len(all))
			}
			for _, ln := range strings.Split(string(b), "\n") {
				for _, cell := range strings.Split(ln, ",") {
					if at := siteOfName(strings.Trim(cell, `"`), names); at != "" && at != site && sheet != "luns" {
						t.Errorf("%s site=%s: row of site %s: %.120s", sheet, site, at, ln)
						break
					}
				}
			}
		}
	}
}
