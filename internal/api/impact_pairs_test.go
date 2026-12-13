package api

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// The page merges one pair seen at two sites into one row (no site),
// keeps them apart with a site, and filters by kind, HBA and text.
func TestPairsPage(t *testing.T) {
	sw := &topology.PairSweep{Pairs: []topology.FailurePair{
		{A: topology.PairElem{Kind: "fi", Value: "ucs-dc1/A"}, B: topology.PairElem{Kind: "fi", Value: "ucs-dc1/B"}, Site: "maof", VMs: 10, Hosts: 2},
		{A: topology.PairElem{Kind: "switch", Value: "mds-a-01"}, B: topology.PairElem{Kind: "switch", Value: "mds-b-01"}, Site: "maof", VMs: 5, Hosts: 1},
		{A: topology.PairElem{Kind: "switch", Value: "mds-a-01"}, B: topology.PairElem{Kind: "switch", Value: "mds-b-01"}, Site: "fn", VMs: 7, Hosts: 1},
		{A: topology.PairElem{Kind: "switch", Value: "mds-a-04"}, B: topology.PairElem{Kind: "hba", Value: ""}, Site: "fn", VMs: 30, Hosts: 9},
	}, Clusters: []topology.ClusterRisk{{VC: "vc1", Cluster: "C1", Site: "maof", OneAwayHosts: 1}, {VC: "vc2", Cluster: "C2", Site: "fn", TwoAwayHosts: 3}}}
	for _, c := range []struct {
		name, site string
		kinds      []string
		noHBA      bool
		text       string
		want       string // first row's A value and VMs, row count
		rows       int
	}{
		{"all, merged", "", nil, false, "", "mds-a-04", 3},
		{"no HBA rows", "", nil, true, "", "mds-a-01", 2},
		{"one site", "maof", nil, false, "", "ucs-dc1/A", 2},
		{"kind", "", []string{"fi"}, false, "", "ucs-dc1/A", 1},
		{"text", "", nil, false, "MDS-B-01", "mds-a-01", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := pairsPage(sw, c.site, c.kinds, c.noHBA, c.text, "", 0, 50, 0, 20)
			rows := out["Rows"].([]topology.FailurePair)
			if len(rows) != c.rows || out["Total"] != c.rows {
				t.Fatalf("%d rows: %+v", len(rows), rows)
			}
			if rows[0].A.Value != c.want && rows[0].B.Value != c.want {
				t.Errorf("first row %+v, want %s", rows[0], c.want)
			}
			if c.name == "no HBA rows" && rows[0].VMs != 12 {
				t.Errorf("two sites not summed: %+v", rows[0])
			}
		})
	}
	if out := pairsPage(sw, "fn", nil, false, "", "", 0, 50, 0, 20); out["ClustersTotal"] != 1 || out["TwoAwayHosts"] != 3 || out["OneAwayHosts"] != 0 {
		t.Errorf("clusters at fn: %v %v %v", out["ClustersTotal"], out["TwoAwayHosts"], out["OneAwayHosts"])
	}
	if out := pairsPage(sw, "", nil, false, "", "", 99, 50, 0, 20); len(out["Rows"].([]topology.FailurePair)) != 0 {
		t.Error("offset past the end")
	}
}

type pairsResp struct {
	Rows                       []topology.FailurePair
	Total, ClustersTotal       int
	Clusters                   []topology.ClusterRisk
	OneAwayHosts, TwoAwayHosts int
	Devices, Families          int
	Millis                     int64
}

// On the demo estate the sweep finds the planted weak spots: the two
// directors every host of an array is zoned to on both fabrics, both FIs of
// a UCS domain, a PowerFlex protection domain, and the host whose fabric B
// HBA is logged out one failure away. SANSET_PAIRS_SCALE=full runs it at
// the site's size and logs the time.
func TestDemoFailurePairs(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	sc := demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400}
	if os.Getenv("SANSET_PAIRS_SCALE") == "full" {
		sc = demo.Full
	}
	e := demo.Build(sc)
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	dm := &demo.Metrics{E: e, NoBaselines: true}
	vm := httptest.NewServer(dm)
	defer vm.Close()
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}
	h := srv.Handler()

	start := time.Now()
	var r pairsResp
	if code := get(t, h, "/api/impact/pairs?limit=500&climit=500", &r); code != 200 {
		t.Fatalf("pairs: %d", code)
	}
	t.Logf("sweep: %d ms in the topology (%d ms with the request), %d host-devices, %d lane families, %d pairs, %d clusters",
		r.Millis, time.Since(start).Milliseconds(), r.Devices, r.Families, r.Total, r.ClustersTotal)
	if os.Getenv("SANSET_PAIRS_DUMP") != "" {
		for _, p := range r.Rows {
			t.Logf("%-40s %-40s %-5s vms=%d pvs=%d hosts=%d", p.A.Label, p.B.Label, p.Site, p.VMs, p.PVs, p.Hosts)
		}
		for _, c := range r.Clusters {
			t.Logf("%+v", c)
		}
	}
	if r.Total == 0 || r.Rows[0].VMs == 0 {
		t.Fatalf("no pairs: %+v", r)
	}
	kinds := map[string]bool{}
	for _, p := range r.Rows {
		kinds[p.A.Kind+"+"+p.B.Kind] = true
		if p.A.Kind == "fabric" && p.B.Kind == "fabric" {
			t.Errorf("both fabrics listed: %+v", p)
		}
		if p.VMs > 0 && (len(p.SampleVMs) == 0 || len(p.TopClusters) == 0) {
			t.Errorf("no samples: %+v", p)
		}
	}
	for _, k := range []string{"director+director", "fi+fi", "switch+switch", "pfpd+pfpd", "switch+hba"} {
		if !kinds[k] {
			t.Errorf("no %s pair in the demo; have %v", k, kinds)
		}
	}
	one := false
	for _, c := range r.Clusters {
		if c.OneAwayHosts > 0 && len(c.Singles) > 0 {
			one = true
		}
	}
	if !one || r.OneAwayHosts == 0 {
		t.Errorf("no cluster one failure away (the demo's logged-out HBA): %+v", r.Clusters[:min(3, len(r.Clusters))])
	}
	// A listed pair: Impact agrees that its VMs lose access.
	for _, p := range r.Rows {
		if p.A.Kind != "director" || p.B.Kind != "director" {
			continue
		}
		ref, _ := snaps.Acquire()
		im, err := ref.Snap.ImpactMany(context.Background(), []topology.Element{{Kind: p.A.Kind, Value: p.A.Value}, {Kind: p.B.Kind, Value: p.B.Value}})
		if err != nil || len(im.LoseAccess) < p.VMs {
			t.Errorf("impact of %s + %s: %v, %d VMs lose access, sweep says %d", p.A.Value, p.B.Value, err, len(im.LoseAccess), p.VMs)
		}
		ref.Release()
		break
	}
	// Site and kind filters.
	var at pairsResp
	if code := get(t, h, "/api/impact/pairs?site=dr&kind=fi", &at); code != 200 {
		t.Fatalf("site: %d", code)
	}
	for _, p := range at.Rows {
		if p.A.Kind != "fi" && p.B.Kind != "fi" {
			t.Errorf("kind filter: %+v", p)
		}
		for _, v := range p.SampleVMs {
			if !strings.HasPrefix(v.VC, "vcsa-dr") {
				t.Errorf("VM of another site at dr: %+v", v)
			}
		}
	}
	var byPV pairsResp
	if code := get(t, h, "/api/impact/pairs?sort=-pvs&limit=1", &byPV); code != 200 || len(byPV.Rows) != 1 || byPV.Rows[0].PVs == 0 {
		t.Errorf("sort by PVs: %d %+v", code, byPV.Rows)
	}
	if code := get(t, h, "/api/impact/pairs?kind=rack", nil); code != 400 {
		t.Errorf("bad kind: %d", code)
	}
	if txt, isErr, err := srv.RunTool(context.Background(), "failure_pairs", map[string]any{"limit": 5}); err != nil || isErr || !strings.Contains(txt, `"Rows"`) {
		t.Errorf("failure_pairs tool: %v %v %.300s", err, isErr, txt)
	}
}

// Merging a pair seen at two sites must not write into the cached sweep's
// sample lists (spare capacity shared with the sweep, read by other requests).
func TestPairsPageMergeKeepsSweep(t *testing.T) {
	a := make([]topology.PairVM, 1, 5)
	a[0] = topology.PairVM{Name: "vm-a"}
	b := []topology.PairVM{{Name: "vm-b"}}
	A, B := topology.PairElem{Kind: "switch", Value: "x"}, topology.PairElem{Kind: "switch", Value: "y"}
	sw := &topology.PairSweep{Pairs: []topology.FailurePair{
		{A: A, B: B, Site: "s1", VMs: 1, SampleVMs: a}, {A: A, B: B, Site: "s2", VMs: 1, SampleVMs: b}}}
	pairsPage(sw, "", nil, false, "", "", 0, 50, 0, 20)
	if got := a[:2][1].Name; got != "" {
		t.Fatalf("merge wrote into the sweep's backing array: %q", got)
	}
}
