package api

import (
	"context"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// The host connection pages (LIF, igroup, PowerMax IG and masking view) answer
// with real numbers and rows in the demo, and their links point at pages that exist.
func TestObjHostConnDemo(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 4, Hosts: 300, VMs: 6000}) // big enough for the NA-SQL clusters
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	vm := httptest.NewServer(&demo.Metrics{E: e})
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()
	snap, err := snaps.Get()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	one := func(q string) map[string]any {
		rows, err := snap.Rows(ctx, q)
		if err != nil || len(rows) == 0 {
			t.Fatalf("%s: %v (%d rows)", q, err, len(rows))
		}
		return rows[0]
	}
	lif := one(`SELECT l.cluster, l.svm, l.name FROM ontap_lifs l WHERE l.name LIKE 'lif_fc_a%' ORDER BY l.name LIMIT 1`)
	ig := one(`SELECT cluster, svm, igroup FROM ontap_igroups WHERE igroup LIKE 'ig_%' AND igroup <> 'ig_smart' ORDER BY igroup LIMIT 1`)
	mv := one(`SELECT array, name, ig FROM pmax_mviews ORDER BY array, name LIMIT 1`)
	pages := []struct {
		kind   string
		q      url.Values
		tables []string // keys that must have rows
		metric bool
	}{
		{"netapp-lif", url.Values{"cluster": {rowStr(lif, "cluster")}, "svm": {rowStr(lif, "svm")}, "lif": {rowStr(lif, "name")}}, []string{"luns", "inits", "igroups", "zones"}, true},
		{"netapp-igroup", url.Values{"cluster": {rowStr(ig, "cluster")}, "svm": {rowStr(ig, "svm")}, "igroup": {rowStr(ig, "igroup")}}, []string{"luns", "inits", "lifs"}, false},
		{"pmax-ig", url.Values{"array": {rowStr(mv, "array")}, "ig": {rowStr(mv, "ig")}}, []string{"masking", "inits", "groups", "ports"}, true},
		{"pmax-mview", url.Values{"array": {rowStr(mv, "array")}, "name": {rowStr(mv, "name")}}, []string{"ports", "inits", "groups"}, true},
	}
	for _, pg := range pages {
		var p ObjPage
		if code := get(t, h, "/api/obj/"+pg.kind+"?"+pg.q.Encode(), &p); code != 200 {
			t.Fatalf("%s %v: %d", pg.kind, pg.q, code)
		}
		if p.Concept == "" {
			t.Errorf("%s: no concept", pg.kind)
		}
		if pg.metric && len(p.Metrics) == 0 {
			t.Errorf("%s: no numbers", pg.kind)
		}
		have := map[string]int{}
		for _, tb := range p.Tables {
			have[tb.Key] = len(tb.Rows)
			for _, r := range tb.Rows {
				for _, c := range r.Cells {
					if strings.HasPrefix(c.Href, "/o/") {
						u, _ := url.Parse(c.Href)
						objMu.RLock()
						_, ok := objKinds[strings.TrimPrefix(u.Path, "/o/")]
						objMu.RUnlock()
						if !ok {
							t.Errorf("%s: link to unknown kind %s", pg.kind, c.Href)
						}
					}
				}
			}
		}
		for _, k := range pg.tables {
			if have[k] == 0 {
				t.Errorf("%s: table %q empty (%v)", pg.kind, k, have)
			}
		}
		t.Logf("%s %s: %s; tables %v; problems %d", pg.kind, p.Name, p.Verdict.Title, have, len(p.Problems))
	}
	// A LIF's LUNs follow Selective LUN Map: only maps reported by its node.
	var p ObjPage
	get(t, h, "/api/obj/netapp-lif?"+pages[0].q.Encode(), &p)
	node := ""
	for _, f := range p.Facts {
		if f.Label == "Now on" {
			node, _, _ = strings.Cut(f.Value, " ")
		}
	}
	for _, tb := range p.Tables {
		if tb.Key != "luns" {
			continue
		}
		for _, r := range tb.Rows {
			if r.Cells[3].Text != "no map read" && !strings.Contains(r.Cells[3].Text, node) {
				t.Errorf("LUN %s reported by %s, not by the LIF's node %s", r.Cells[0].Text, r.Cells[3].Text, node)
			}
		}
	}
	// Bad and missing objects are 404, not 500.
	for _, u := range []string{"/api/obj/netapp-lif?cluster=x&lif=y", "/api/obj/netapp-igroup?cluster=x&svm=y&igroup=z", "/api/obj/pmax-ig?array=x&ig=y", "/api/obj/pmax-mview?array=x&name=y"} {
		if code := get(t, h, u, nil); code != 404 {
			t.Errorf("%s: %d, want 404", u, code)
		}
	}
}
