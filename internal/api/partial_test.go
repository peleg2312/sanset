package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// fullDemo is the site-scale demo with two Arias and three Unispheres, and
// a log of the queries its fake VictoriaMetrics answered.
type fullDemo struct {
	e     *demo.Estate
	dm    *demo.Metrics
	snaps *Snapshots
	srcs  []config.Source
	url   string
	mu    sync.Mutex
	qs    []string
}

func newFullDemo(t *testing.T) *fullDemo {
	t.Helper()
	e := demo.Build(demo.Full)
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	d := &fullDemo{e: e}
	var ds []demo.Source
	add := func(typ, name string) {
		s := config.Source{Name: name, Type: typ}
		s.Interval.Duration = 5 * time.Minute
		d.srcs = append(d.srcs, s)
		ds = append(ds, demo.Source{Type: typ, Name: name})
	}
	add("aria", "aria-01")
	add("aria", "aria-02")
	for i := 1; i <= 3; i++ {
		add("unisphere", fmt.Sprintf("unis%02d", i))
	}
	d.dm = &demo.Metrics{E: e, Sources: ds}
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		d.qs = append(d.qs, r.FormValue("query"))
		d.mu.Unlock()
		d.dm.ServeHTTP(w, r)
	}))
	t.Cleanup(vm.Close)
	d.url = vm.URL
	d.snaps = &Snapshots{}
	if err := d.snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.snaps.Close)
	return d
}

func (d *fullDemo) server() (*Server, http.Handler) {
	s := &Server{Snaps: d.snaps, Metrics: &VMClient{URL: d.url}, Sources: SourceList(d.srcs)}
	return s, s.Handler()
}

// queries returns and clears the logged queries.
func (d *fullDemo) queries() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	q := d.qs
	d.qs = nil
	return q
}

func has28d(qs []string) []string {
	var out []string
	for _, q := range qs {
		if strings.Contains(q, "[28d]") {
			out = append(out, q)
		}
	}
	return out
}

// The VM page's hops and the slow-VM list read the stored normals: no
// 28-day query once they are loaded, and the same normals as live.
func TestHopsAndSlowListReadStoredNormals(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the site-scale demo")
	}
	d := newFullDemo(t)
	srv, h := d.server()
	if _, err := srv.stored(); err != nil {
		t.Fatal(err)
	}
	d.queries()

	t0 := time.Now()
	var hh HopHealth
	if code := get(t, h, "/api/vms/vcsa-prod-01/ora-prod-db71/hops", &hh); code != 200 {
		t.Fatalf("hops %d", code)
	}
	took := time.Since(t0)
	if q := has28d(d.queries()); len(q) > 0 {
		t.Errorf("hops ran %d 28-day queries: %s", len(q), q[0])
	}
	if hh.Write.Normal == nil || hh.Read.Normal == nil || len(hh.Groups) == 0 || hh.Groups[0].Normal == nil {
		t.Fatalf("hops without stored normals: %+v", hh)
	}
	t.Logf("hops cold (stored normals loaded): %v", took)

	// The same answer from live 28-day reads.
	live, lh := d.server()
	d.dm.NoBaselines = true
	var lv HopHealth
	get(t, lh, "/api/vms/vcsa-prod-01/ora-prod-db71/hops", &lv)
	d.dm.NoBaselines = false
	_ = live
	if lv.Write.Normal == nil || *lv.Write.Normal != *hh.Write.Normal || *lv.Read.Normal != *hh.Read.Normal {
		t.Errorf("stored write/read normal %v/%v, live %v/%v", *hh.Write.Normal, *hh.Read.Normal, lv.Write.Normal, lv.Read.Normal)
	}

	// The slow list: no root causes, no 28-day query, same count as Home.
	d.queries()
	t0 = time.Now()
	var sl slowResp
	if code := get(t, h, "/api/estate/slow", &sl); code != 200 {
		t.Fatalf("slow list %d", code)
	}
	took = time.Since(t0)
	qs := d.queries()
	if q := has28d(qs); len(q) > 0 {
		t.Errorf("slow list ran a 28-day query: %s", q[0])
	}
	for _, q := range qs {
		if strings.Contains(q, "storage_group") || strings.Contains(q, "powerflex") {
			t.Errorf("slow list read storage metrics: %s", q)
		}
	}
	if sl.SlowTotal == 0 || len(sl.Slow) == 0 || sl.Slow[0].Now == nil || sl.Slow[0].Cluster == "" {
		t.Fatalf("slow list: %d slow, %+v", sl.SlowTotal, sl.Slow[:min(1, len(sl.Slow))])
	}
	t.Logf("slow list cold: %v, %d slow", took, sl.SlowTotal)
	// As served: the VM latency map and the normals are warm (warm.go), the list is not.
	srv.slowCache.reset()
	t0 = time.Now()
	get(t, h, "/api/estate/slow", &sl)
	t.Logf("slow list, VM latency and normals warm: %v", time.Since(t0))
	t0 = time.Now()
	var cold Estate
	get(t, h, "/api/estate", &cold)
	t.Logf("estate (slow set cached): %v", time.Since(t0))
	var est Estate
	get(t, h, "/api/estate", &est)
	if est.SlowTotal != sl.SlowTotal || est.Slow[0].Name != sl.Slow[0].Name {
		t.Errorf("estate %d slow (first %s), slow list %d (first %s)", est.SlowTotal, est.Slow[0].Name, sl.SlowTotal, sl.Slow[0].Name)
	}
}

// One Aria down: only its vCenters' VMs are "as of"; one Unisphere down: its
// arrays keep their rows and causes, marked "as of".
func TestEstateOneAriaOneUnisphereDown(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the site-scale demo")
	}
	d := newFullDemo(t)
	srv, h := d.server()
	var fresh Estate
	if code := get(t, h, "/api/estate", &fresh); code != 200 {
		t.Fatalf("estate %d", code)
	}
	if fresh.VMsAsOf != nil || fresh.ArraysAsOf != nil || len(fresh.StaleVCs) > 0 {
		t.Fatalf("fresh estate marked stale: %v %v %v", fresh.VMsAsOf, fresh.ArraysAsOf, fresh.StaleVCs)
	}
	dir := "director:" + d.e.Arrays[0]
	if !slices.ContainsFunc(fresh.Causes, func(c Cause) bool { return c.Key == dir }) {
		t.Fatalf("no %s cause", dir)
	}

	// The Aria of vcsa-prod-01 and the Unisphere of the busy array stop.
	down := time.Now().Add(-30 * time.Minute)
	aria := d.dm.AriaOf("vcsa-prod-01")
	d.dm.Down = map[string]time.Time{aria: down, "unis01": down}
	reset := func(s *Server) {
		s.freshCache.reset()
		s.srcCache.reset()
		s.vmMetricCache.reset()
	}
	reset(srv)
	var f freshnessResp
	get(t, h, "/api/freshness", &f)
	if f.Aria["vcsa-prod-01"] != aria {
		t.Fatalf("vCenter -> Aria %v", f.Aria)
	}
	var st Estate
	get(t, h, "/api/estate", &st)
	if st.VMsAsOf == nil || st.VMsUnknown || len(st.StaleVCs) == 0 || !slices.Contains(st.StaleVCs, "vcsa-prod-01") {
		t.Fatalf("one Aria down: as of %v, unknown %v, stale vCenters %v", st.VMsAsOf, st.VMsUnknown, st.StaleVCs)
	}
	for _, vc := range st.StaleVCs {
		if d.dm.AriaOf(vc) != aria {
			t.Errorf("%s marked stale, its Aria %s is up", vc, d.dm.AriaOf(vc))
		}
	}
	if st.SlowTotal != fresh.SlowTotal {
		t.Errorf("one Aria down: %d slow, was %d", st.SlowTotal, fresh.SlowTotal)
	}
	if at, ok := st.ArraysAsOf[d.e.Arrays[0]]; !ok || at.Unix() != down.Unix() {
		t.Errorf("late Unisphere's array not as of %v: %v", down, st.ArraysAsOf)
	}
	if _, ok := st.ArraysAsOf[d.e.Arrays[1]]; ok {
		t.Errorf("array on a fresh Unisphere marked as of")
	}
	if !slices.ContainsFunc(st.Causes, func(c Cause) bool { return c.Key == dir }) {
		t.Errorf("late Unisphere: cause %s dropped", dir)
	}
	if !slices.ContainsFunc(st.Arrays, func(a ArrayHealth) bool { return a.Array == d.e.Arrays[0] && a.Groups > 0 }) {
		t.Errorf("late Unisphere: array %s dropped", d.e.Arrays[0])
	}
	var rep Report
	get(t, h, "/api/report", &rep)
	if !slices.ContainsFunc(rep.Headline, func(c ReportCount) bool {
		return strings.HasPrefix(c.Label, "VMs slow now ("+st.StaleVCs[0]) && strings.Contains(c.Label, " as of ")
	}) {
		t.Errorf("report headline %+v", rep.Headline)
	}

	// A replica that never saw that Aria fresh: those vCenters unknown, the others live.
	srv2, h2 := d.server()
	_ = srv2
	var unk Estate
	get(t, h2, "/api/estate", &unk)
	if !unk.VMsUnknown || len(unk.StaleVCs) == 0 || unk.SlowTotal == 0 || unk.SlowTotal >= fresh.SlowTotal {
		t.Errorf("never fresh: unknown %v, stale %v, %d slow (all live: %d)", unk.VMsUnknown, unk.StaleVCs, unk.SlowTotal, fresh.SlowTotal)
	}
	var sl slowResp
	get(t, h2, "/api/estate/slow", &sl)
	if sl.SlowTotal != unk.SlowTotal || !slices.Equal(sl.StaleVCs, unk.StaleVCs) {
		t.Errorf("slow list %d %v, estate %d %v", sl.SlowTotal, sl.StaleVCs, unk.SlowTotal, unk.StaleVCs)
	}
	for _, v := range sl.Slow {
		if slices.Contains(unk.StaleVCs, v.VC) {
			t.Errorf("VM of a down Aria listed live: %s/%s", v.VC, v.Name)
			break
		}
	}
	// The diagnosis: no data only for the VMs of the down Aria.
	var dg Diagnosis
	get(t, h2, "/api/vms/vcsa-prod-01/ora-prod-db71/diagnosis", &dg)
	if dg.Verdict.State != "nodata" {
		t.Errorf("VM of the down Aria: %+v", dg.Verdict)
	}
	other := ""
	for _, v := range d.e.VMs {
		if d.dm.AriaOf(v.VC) != aria && v.Hot > 0 {
			other = v.VC + "/" + v.Name
			break
		}
	}
	if other != "" {
		var od Diagnosis
		get(t, h2, "/api/vms/"+other+"/diagnosis", &od)
		if od.Verdict.State == "nodata" {
			t.Errorf("VM %s of a live Aria: %+v", other, od.Verdict)
		}
	}
}
