package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestLinkCheck crawls the links the API hands the UI (Link, Links, Href,
// ObjectLinks, Ref, Page fields of the report, estate, problems, Array ports
// and every object page reached from them) on a small demo estate, and opens
// each one's own API: none may answer 404 or 400 (docs/ui-objects.md: every
// object name is a link, and every link opens a page). Then search finds
// the objects that had no hit before (SRP, FE port, director, protection
// domain, SDC, zone, port group) and each hit opens its /o/ page.
func TestLinkCheck(t *testing.T) {
	sc := demo.Scale{VCenters: 2, Hosts: 60, VMs: 600}
	if testing.Short() {
		sc = demo.Scale{VCenters: 2, Hosts: 24, VMs: 200}
	}
	e := demo.Build(sc)
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	dm := &demo.Metrics{E: e, NoBaselines: true}
	vm := httptest.NewServer(dm)
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}
	h := srv.Handler()
	snap, err := topology.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	ctx := context.Background()
	one := func(q string) string {
		r, err := snap.Rows(ctx, q)
		if err != nil || len(r) == 0 {
			t.Fatalf("%s: %v (%d rows)", q, err, len(r))
		}
		for _, v := range r[0] {
			if s, ok := v.(string); ok {
				return s
			}
		}
		return ""
	}

	// Seeds: the pages whose links the audit found broken, plus object pages of every kind.
	pm := one(`SELECT array FROM pmax_ports ORDER BY array, port LIMIT 1`)
	seeds := []string{"/api/report", "/api/estate", "/api/problems", "/api/obj/array-load",
		"/api/obj/pmax-srp?array=" + url.QueryEscape(pm), "/api/obj/vcenter?name=" + url.QueryEscape(one(`SELECT name FROM vcenters ORDER BY name LIMIT 1`))}
	for _, q := range []string{
		`SELECT '/api/obj/netapp-svm?cluster=' || cluster || '&svm=' || svm FROM ontap_volumes GROUP BY cluster, svm ORDER BY count(*) LIMIT 3`,
		`SELECT '/api/obj/netapp-aggr?cluster=' || cluster || '&aggr=' || aggr FROM ontap_volumes WHERE COALESCE(aggr,'') <> '' GROUP BY cluster, aggr LIMIT 2`,
		`SELECT '/api/obj/pmax-port?array=' || array || '&port=' || port FROM pmax_ports ORDER BY array, port LIMIT 2`,
		`SELECT '/api/obj/pflex-system?system=' || system FROM pflex_pds GROUP BY system LIMIT 1`,
		`SELECT DISTINCT '/api/obj/pmax-sg?array=' || m.array || '&sg=' || g.sg FROM pmax_vol_sgs g JOIN pmax_volumes m ON m.id = g.volume LIMIT 2`,
	} {
		rows, err := snap.Rows(ctx, q)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		for _, r := range rows {
			for _, v := range r {
				if s, ok := v.(string); ok {
					seeds = append(seeds, s)
				}
			}
		}
	}

	seen := map[string]bool{}
	from := map[string]string{}
	queue := append([]string(nil), seeds...)
	for _, s := range seeds {
		seen[s] = true
		from[s] = "(seed)"
	}
	var bad []string
	checked := 0
	const maxPages = 450 // each object page is a few dozen fake-metrics queries
	for len(queue) > 0 && checked < maxPages {
		p := queue[0]
		queue = queue[1:]
		checked++
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
		if rec.Code == http.StatusNotFound || rec.Code == http.StatusBadRequest {
			bad = append(bad, rec.Result().Status+" "+p+" <- "+from[p]+": "+strings.TrimSpace(rec.Body.String()))
			continue
		}
		if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Type"), "json") {
			continue
		}
		var body any
		if json.Unmarshal(rec.Body.Bytes(), &body) != nil {
			continue
		}
		// Only object pages and the seeds are followed further: lists of VMs or LUNs would never end.
		follow := strings.HasPrefix(p, "/api/obj/") || from[p] == "(seed)"
		for _, l := range uiLinks(body) {
			a := apiPath(l)
			if a == "" || seen[a] {
				continue
			}
			seen[a] = true
			from[a] = p
			if follow || strings.HasPrefix(a, "/api/obj/") {
				queue = append(queue, a)
			} else {
				queue = append([]string{a}, queue...) // a leaf: checked, not followed
				from[a] = p + " (leaf)"
			}
		}
	}
	sort.Strings(bad)
	for _, b := range bad {
		t.Errorf("broken link: %s", b)
	}
	if checked < 40 {
		t.Errorf("only %d links checked: the crawl found too little to mean anything", checked)
	}
	t.Logf("%d links checked, %d broken, %d left unchecked", checked, len(bad), len(queue))

	// Search: each of these opens its own page.
	pd := one(`SELECT name FROM pflex_pds ORDER BY name LIMIT 1`)
	sdc := one(`SELECT name FROM pflex_sdcs ORDER BY name LIMIT 1`)
	zone := one(`SELECT name FROM zones ORDER BY name LIMIT 1`)
	feport := one(`SELECT port FROM pmax_ports WHERE port LIKE 'FA-1D:%' ORDER BY port LIMIT 1`)
	pg := one(`SELECT pg FROM pmax_mviews WHERE pg <> '' ORDER BY pg LIMIT 1`)
	for _, c := range []struct{ q, page string }{
		{"SRP_1", "/o/pmax-srp?"},
		{feport, "/o/pmax-port?"},
		{"FA-1D", "/o/pmax-director?"},
		{pd, "/o/pflex-pd?"},
		{sdc, "/o/pflex-sdc?"},
		{zone, "/o/mds-zone?"},
		{pg, "/o/pmax-mview?"},
		{pm, "/arrays/"},
	} {
		var refs []string
		// SRPs come from the capacity series, read in the background the first time (search never waits on metrics).
		for try := 0; try < 50; try++ {
			var res struct{ Hits []topology.Hit }
			get(t, h, "/api/search?limit=20&q="+url.QueryEscape(c.q), &res)
			refs = refs[:0]
			for _, x := range res.Hits {
				refs = append(refs, cmpStr(x.Page, x.Ref))
			}
			if hasPrefix(refs, c.page) || c.q != "SRP_1" {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if !hasPrefix(refs, c.page) {
			t.Errorf("search %q: no hit opens %s…: %v", c.q, c.page, refs)
			continue
		}
		for _, r := range refs {
			if a := apiPath(r); strings.HasPrefix(r, c.page) && a != "" {
				if code := get(t, h, a, nil); code == 404 || code == 400 {
					t.Errorf("search %q: hit %s answers %d", c.q, r, code)
				}
			}
		}
	}
}

func hasPrefix(l []string, p string) bool {
	for _, s := range l {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// uiLinks are the UI addresses in an API answer: string values of link
// fields (Link, Href, Ref, Page, Links, ObjectLinks, More) that start with "/".
func uiLinks(v any) []string {
	var out []string
	var walk func(k string, v any)
	walk = func(k string, v any) {
		switch x := v.(type) {
		case map[string]any:
			for kk, vv := range x {
				walk(kk, vv)
			}
		case []any:
			for _, vv := range x {
				walk(k, vv)
			}
		case string:
			switch k {
			case "Link", "Href", "Ref", "Page", "Links", "ObjectLinks", "More":
				if strings.HasPrefix(x, "/") {
					out = append(out, x)
				}
			}
		}
	}
	walk("", v)
	return out
}

// apiPath is the API answer behind a UI page address, "" for pages that are
// lists or have no API of their own (a list with any filter answers 200).
func apiPath(ui string) string {
	u, err := url.Parse(ui)
	if err != nil {
		return ""
	}
	seg := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
	q := ""
	if u.RawQuery != "" {
		q = "?" + u.RawQuery
	}
	switch {
	case len(seg) == 2 && seg[0] == "o":
		return "/api/obj/" + seg[1] + q
	case len(seg) == 2 && seg[0] == "arrays":
		if p := u.Query().Get("platform"); p != "" {
			return "/api/arrays/" + seg[1] + "?platform=" + url.QueryEscape(p)
		}
		return "/api/arrays/" + seg[1]
	case len(seg) == 4 && seg[0] == "fabric" && seg[1] == "fi":
		return "/api/fabric/fi/" + seg[2] + "/" + seg[3]
	case len(seg) == 2 && seg[0] == "fabric":
		return "/api/fabric/" + seg[1]
	case len(seg) == 2 && seg[0] == "luns":
		return "/api/luns/" + seg[1]
	case len(seg) == 3 && (seg[0] == "vms" || seg[0] == "hosts"):
		return "/api/" + seg[0] + "/" + seg[1] + "/" + seg[2]
	}
	return ""
}

// TestLinkCheckGoneLUN: Home and What changed name a LUN that a change
// unpresented and the map no longer has (the demo's naa…0111533030304646).
// Its change marks it Gone, so the UI names it without a link; every LUN a
// change still links opens its page.
func TestLinkCheckGoneLUN(t *testing.T) {
	sc := demo.Scale{VCenters: 2, Hosts: 24, VMs: 200}
	db := filepath.Join(t.TempDir(), "topology.db")
	ctx := context.Background()
	now := time.Now().Truncate(time.Minute)
	// The build just before the masking cleanup three hours ago, then now.
	var before func(*demo.Estate)
	var at time.Time
	for _, p := range demo.Past(now) {
		if !p.At.After(now.Add(-3 * time.Hour)) {
			before, at = p.Shape, p.At
		}
	}
	if before == nil {
		t.Fatal("the demo history has no build before the masking cleanup")
	}
	past := demo.Build(sc)
	before(past)
	past.Inputs.At = at
	if _, err := topology.Build(ctx, db, past.Exports, past.Inputs); err != nil {
		t.Fatal(err)
	}
	e := demo.Build(sc)
	e.Inputs.At = now
	if _, err := topology.Build(ctx, db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps}).Handler()
	const gone = "lun:naa.60000970000197900111533030304646"
	var pg topology.ChangePage
	if code := get(t, h, "/api/changes?since=24h&limit=200", &pg); code != 200 {
		t.Fatalf("/api/changes: %d", code)
	}
	found := false
	for _, c := range pg.Rows {
		isGone := map[string]bool{}
		for _, g := range c.Gone {
			isGone[g] = true
		}
		if isGone[gone] {
			found = true
		}
		for _, r := range c.Refs {
			naa, ok := strings.CutPrefix(r, "lun:")
			if !ok {
				continue
			}
			code := get(t, h, "/api/luns/"+url.PathEscape(naa), nil)
			switch {
			case isGone[r] && code != 404:
				t.Errorf("%s %s: %s is marked gone but its page answers %d", c.Kind, c.Action, r, code)
			case !isGone[r] && (code == 404 || code == 400):
				t.Errorf("broken link: %s %s links %s, which answers %d", c.Kind, c.Action, r, code)
			}
		}
	}
	if !found {
		t.Errorf("no change marks %s gone: %+v", gone, pg.Rows)
	}
}
