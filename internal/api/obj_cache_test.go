package api

import (
	"context"
	"fmt"
	"math"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// An object page answers the same whether its reads come from the metrics
// store or from the page answer cache (metrics.QueryCache, which also
// shares a read between the page's reads that run beside each other): the
// page read cold and again warm at one fixed time (at=) match. (Two cold
// reads are not compared: the demo store's curves follow the wall clock,
// demo.PinClock, so they differ in the last digits and row order.)
func TestObjCacheSameAnswer(t *testing.T) {
	// The demo estate with its fake metrics store over HTTP.
	e := demo.Build(demo.Scale{VCenters: 1, Hosts: 40, VMs: 400})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	vm := httptest.NewServer(&demo.Metrics{E: e})
	t.Cleanup(vm.Close)
	s := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}
	h := s.Handler()
	snap, err := s.Snaps.Get()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	one := func(q string) map[string]any {
		t.Helper()
		rows, err := snap.Rows(ctx, q)
		if err != nil || len(rows) == 0 {
			t.Fatalf("%s: %v (%d rows)", q, err, len(rows))
		}
		return rows[0]
	}
	aggr := one(`SELECT cluster, aggr, node, svm FROM ontap_volumes WHERE aggr != '' GROUP BY cluster, aggr ORDER BY count(*) DESC`)
	sg := one(`SELECT v.array, g.sg FROM pmax_vol_sgs g JOIN pmax_volumes v ON v.id = g.volume GROUP BY 1, 2 ORDER BY count(*) DESC`)
	pool := one(`SELECT system, name FROM pflex_pools ORDER BY system, name`)
	pd := one(`SELECT system, name FROM pflex_pds ORDER BY system, name`)
	cl := one(`SELECT c.name AS vc, h.cluster AS cluster FROM hosts h JOIN vcenters c ON c.id = h.vc_id WHERE h.cluster != '' GROUP BY 1, 2 ORDER BY count(*) DESC`)
	ds := one(`SELECT c.name AS vc, d.name AS name FROM datastores d JOIN vcenters c ON c.id = d.vc_id ORDER BY 1, 2`)
	cluster := rowStr(aggr, "cluster")
	pages := []string{
		"netapp-aggr?" + url.Values{"cluster": {cluster}, "aggr": {rowStr(aggr, "aggr")}}.Encode(),
		"netapp-node?" + url.Values{"cluster": {cluster}, "node": {rowStr(aggr, "node")}}.Encode(),
		"netapp-svm?" + url.Values{"cluster": {cluster}, "svm": {rowStr(aggr, "svm")}}.Encode(),
		"pmax-sg?" + url.Values{"array": {rowStr(sg, "array")}, "sg": {rowStr(sg, "sg")}}.Encode(),
		"pflex-pool?" + url.Values{"system": {rowStr(pool, "system")}, "pool": {rowStr(pool, "name")}}.Encode(),
		"pflex-pd?" + url.Values{"system": {rowStr(pd, "system")}, "pd": {rowStr(pd, "name")}}.Encode(),
		"pflex-system?" + url.Values{"system": {rowStr(pool, "system")}}.Encode(),
		"vm-cluster?" + url.Values{"vc": {rowStr(cl, "vc")}, "cluster": {rowStr(cl, "cluster")}}.Encode(),
		"vcenter?" + url.Values{"name": {rowStr(cl, "vc")}}.Encode(),
		"datastore?" + url.Values{"vc": {rowStr(ds, "vc")}, "name": {rowStr(ds, "name")}}.Encode(),
	}
	// The rolled-up verdicts (health, failure pairs) are worked out once
	// per snapshot: load them first, so every read below sees them.
	s.health(snap)
	s.pairSweep(snap)
	at := time.Now().Add(-2 * time.Hour).Truncate(time.Hour).Unix()
	for _, pg := range pages {
		path := fmt.Sprintf("/api/obj/%s&range=6h&at=%d", pg, at)
		var cold, warm any
		s.objQueries.Reset()
		if code := get(t, h, path, &cold); code != 200 {
			t.Errorf("%s: %d", path, code)
			continue
		}
		get(t, h, path, &warm)
		if d := jsonDiff(cold, warm, "", 1e-12); d != "" { // sums over a map add in any order
			t.Errorf("%s: cold and warm differ: %s", pg, d)
		}
	}
}

// jsonDiff is the first difference of two decoded JSON values ("" when
// none); numbers match within tol (relative, or absolute near zero).
func jsonDiff(a, b any, path string, tol float64) string {
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return path + ": keys differ"
		}
		for k, v := range x {
			if d := jsonDiff(v, y[k], path+"."+k, tol); d != "" {
				return d
			}
		}
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return path + ": lengths differ"
		}
		for i := range x {
			if d := jsonDiff(x[i], y[i], fmt.Sprintf("%s[%d]", path, i), tol); d != "" {
				return d
			}
		}
	case float64:
		y, ok := b.(float64)
		if !ok || math.Abs(x-y) > tol*math.Max(1, math.Max(math.Abs(x), math.Abs(y))) {
			return fmt.Sprintf("%s: %v vs %v", path, a, b)
		}
	default:
		if a != b {
			return fmt.Sprintf("%s: %v vs %v", path, a, b)
		}
	}
	return ""
}
