package api

import (
	"context"
	"net/url"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
)

// Every pool, controller and container page draws a total of the object
// itself (audit 2026-12-11, section 2.1 items 1 and 3; WP3): at least one
// Total metric with points and a normal band, and pools a capacity tile. Over
// a small demo estate with its fake VictoriaMetrics.
func TestObjTotals(t *testing.T) {
	s, h := demoSpeedServer(t, demo.Scale{VCenters: 1, Hosts: 40, VMs: 400})
	snap, err := s.Snaps.Get()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	one := func(q string, args ...any) map[string]any {
		t.Helper()
		rows, err := snap.Rows(ctx, q, args...)
		if err != nil || len(rows) == 0 {
			t.Fatalf("%s: %v (%d rows)", q, err, len(rows))
		}
		return rows[0]
	}
	aggr := one(`SELECT cluster, aggr, node FROM ontap_volumes WHERE aggr != '' GROUP BY cluster, aggr ORDER BY count(*) DESC`)
	pm := one(`SELECT array, port FROM pmax_ports ORDER BY array, port`)
	pool := one(`SELECT system, name FROM pflex_pools ORDER BY system, name`)
	pd := one(`SELECT system, name FROM pflex_pds ORDER BY system, name`)
	cl := one(`SELECT c.name AS vc, h.cluster AS cluster FROM hosts h JOIN vcenters c ON c.id = h.vc_id WHERE h.cluster != '' GROUP BY 1, 2 HAVING count(*) > 0 ORDER BY 1, 2`)
	host := one(`SELECT c.name AS vc, h.name AS host FROM hosts h JOIN vcenters c ON c.id = h.vc_id ORDER BY 1, 2`)
	a, port := rowStr(pm, "array"), rowStr(pm, "port")
	cases := []struct {
		kind   string
		q      url.Values
		pool   bool     // a capacity tile is expected
		groups []string // Totals charts expected (by group)
	}{
		{"netapp-aggr", url.Values{"cluster": {rowStr(aggr, "cluster")}, "aggr": {rowStr(aggr, "aggr")}}, true, []string{"iops", "mbps", "latency"}},
		{"netapp-node", url.Values{"cluster": {rowStr(aggr, "cluster")}, "node": {rowStr(aggr, "node")}}, false, []string{"iops", "mbps", "latency"}},
		{"pmax-srp", url.Values{"array": {a}}, true, []string{"iops", "mbps", "latency"}},
		{"pmax-director", url.Values{"array": {a}, "director": {pmaxDir(port)}}, false, []string{"iops", "mbps", "latency"}},
		{"pmax-port", url.Values{"array": {a}, "port": {port}}, false, []string{"iops", "mbps", "latency"}},
		{"pflex-pool", url.Values{"system": {rowStr(pool, "system")}, "pool": {rowStr(pool, "name")}}, true, []string{"iops", "mbps", "latency"}},
		{"pflex-pd", url.Values{"system": {rowStr(pd, "system")}, "pd": {rowStr(pd, "name")}}, false, []string{"iops", "mbps", "latency"}},
		{"pflex-system", url.Values{"system": {rowStr(pool, "system")}}, false, []string{"iops", "mbps", "latency"}},
		{"vm-cluster", url.Values{"vc": {rowStr(cl, "vc")}, "cluster": {rowStr(cl, "cluster")}}, false, []string{"iops", "mbps", "latency"}},
		{"esx-host", url.Values{"vc": {rowStr(host, "vc")}, "host": {rowStr(host, "host")}}, false, []string{"iops", "mbps", "latency"}},
		{"array", url.Values{"platform": {"powermax"}, "name": {a}}, false, []string{"iops", "mbps", "latency"}},
		{"array", url.Values{"platform": {"ontap"}, "name": {rowStr(aggr, "cluster")}}, false, []string{"iops", "mbps", "latency"}},
		{"array", url.Values{"platform": {"powerflex"}, "name": {rowStr(pool, "system")}}, false, []string{"iops", "mbps", "latency"}},
	}
	for _, c := range cases {
		path := "/api/obj/" + c.kind + "?" + c.q.Encode() + "&range=6h"
		t0 := time.Now()
		var p ObjPage
		if code := get(t, h, path, &p); code != 200 {
			t.Errorf("%s: %d", path, code)
			continue
		}
		took := time.Since(t0)
		have := map[string]bool{}
		band := false
		for _, m := range p.Metrics {
			if !m.Total {
				continue
			}
			if len(m.Points) < 2 || m.Now == nil {
				t.Errorf("%s: total %s has no history", c.kind, m.Key)
				continue
			}
			have[m.Group] = true
			band = band || (m.NormalLo != nil && m.NormalHi != nil && *m.NormalLo <= *m.NormalHi)
		}
		for _, g := range c.groups {
			if !have[g] {
				t.Errorf("%s: no total %s chart (totals: %v)", path, g, have)
			}
		}
		if !band {
			t.Errorf("%s: no total has a normal band", path)
		}
		if c.pool {
			cp := p.Capacity
			if cp == nil || cp.Size <= 0 || cp.Used <= 0 || len(cp.Points) < 2 || cp.Href == "" {
				t.Errorf("%s: capacity tile %+v", path, cp)
			}
		}
		if len(p.Up) == 0 {
			t.Errorf("%s: no Up links", path)
		}
		t.Logf("%-14s %3d metrics, %d total groups, %v", c.kind, len(p.Metrics), len(have), took.Round(time.Millisecond))
	}
}

// The demo's fake store and VictoriaMetrics read the same rate-weighted query.
func TestWavgQ(t *testing.T) {
	q := wavgQ("max by (a) (lat{x=\"1\"})", "max by (a) (ops{x=\"1\"})")
	if q != `sum(max by (a) (lat{x="1"}) * max by (a) (ops{x="1"})) / sum(max by (a) (ops{x="1"}))` {
		t.Fatal(q)
	}
}
