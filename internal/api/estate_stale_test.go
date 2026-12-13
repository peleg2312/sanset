package api

import (
	"context"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestEstateRootCausesAndAriaDown runs Home's estate on the site-scale demo:
// slow storage is grouped by root cause on every platform, and when Aria
// stops, the storage rows stay, slow VMs are kept "as of" (or "unknown"),
// never a green 0, and the report and VM verdict say so.
func TestEstateRootCausesAndAriaDown(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the site-scale demo")
	}
	e := demo.Build(demo.Full)
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	var srcs []config.Source
	var ds []demo.Source
	add := func(typ, name string) {
		s := config.Source{Name: name, Type: typ}
		s.Interval.Duration = 5 * time.Minute
		srcs = append(srcs, s)
		ds = append(ds, demo.Source{Type: typ, Name: name})
	}
	add("aria", "aria-01")
	for i := 1; i <= 3; i++ {
		add("unisphere", fmt.Sprintf("unis%02d", i))
	}
	dm := &demo.Metrics{E: e, Sources: ds}
	vm := httptest.NewServer(dm)
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	newSrv := func() *Server {
		return &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}, Sources: SourceList(srcs)}
	}
	srv := newSrv()
	h := srv.Handler()

	var fresh Estate
	if code := get(t, h, "/api/estate", &fresh); code != 200 {
		t.Fatalf("estate %d", code)
	}
	if fresh.VMsAsOf != nil || fresh.VMsUnknown || fresh.SlowTotal == 0 {
		t.Fatalf("fresh estate: %d slow, as of %v, unknown %v", fresh.SlowTotal, fresh.VMsAsOf, fresh.VMsUnknown)
	}
	byKey := map[string]Cause{}
	storage := []string{}
	for _, c := range fresh.Causes {
		byKey[c.Key] = c
		if c.Kind != "host" {
			storage = append(storage, c.Key)
		}
	}
	if fresh.StorageCauses != len(storage) {
		t.Errorf("StorageCauses %d, want %d", fresh.StorageCauses, len(storage))
	}
	// Each planted case lands under its real cause, not the host side.
	under := func(key, vmName string) {
		t.Helper()
		c, ok := byKey[key]
		if !ok {
			t.Errorf("no cause %s", key)
			return
		}
		if !slices.ContainsFunc(c.VMs, func(v string) bool { return strings.HasSuffix(v, "/"+vmName) }) {
			t.Errorf("%s not under %s (VMs %v)", vmName, key, c.VMs)
		}
	}
	// The case VMs and pools keep neutral names: find them by case.
	_, rebuildVM := e.ScenarioVM("pf-rebuild")
	rebuildPool := ""
	for _, v := range e.PFCaseVols {
		if v.Name == "vol_"+rebuildVM {
			rebuildPool = v.Pool
		}
	}
	under("pool:pflex-01/"+rebuildPool, rebuildVM)
	if !byKey["pool:pflex-01/"+rebuildPool].Rebuilding {
		t.Errorf("%s not marked rebuilding", rebuildPool)
	}
	under("director:"+e.Arrays[0], "ora-prod-db71")
	if c := byKey["director:"+e.Arrays[0]]; c.Busy == nil || *c.Busy < lim().DirBusyBad || len(c.Items) == 0 || !slices.Contains(c.Members, "SG_ORA_PROD") {
		t.Errorf("director cause: %+v", c)
	}
	// PowerMax write-only slowness: write pending on a whole array and an
	// SRDF/S RDF group are one row each, and their groups are not lone rows.
	for _, tc := range []struct{ vm, key string }{{"pmax-write-pending", "writepend:"}, {"pmax-srdf-sync", "srdf:"}} {
		_, tc.vm = e.ScenarioVM(tc.vm)
		i := slices.IndexFunc(e.VMs, func(v demo.VMInfo) bool { return v.Name == tc.vm })
		if i < 0 {
			t.Fatalf("demo has no %s", tc.vm)
		}
		v := e.VMs[i]
		key := tc.key + v.Array
		if tc.key == "srdf:" {
			key += "/11"
		}
		under(key, tc.vm)
		c := byKey[key]
		if !slices.Contains(c.Members, v.Group) || c.Count == 0 {
			t.Errorf("%s: %+v", key, c)
		}
		if tc.key == "writepend:" && (c.Pending == nil || *c.Pending < wpBad) || tc.key == "srdf:" && (c.RDFTime == nil || c.Remote == "") {
			t.Errorf("%s: pending %v, SRDF/S %v to %q", key, c.Pending, c.RDFTime, c.Remote)
		}
		for _, o := range fresh.Causes {
			if (o.Kind == "group" || o.Kind == "array") && o.Array == v.Array && (o.Group == v.Group || slices.Contains(o.Members, v.Group)) {
				t.Errorf("%s also under %s", v.Group, o.Key)
			}
		}
	}
	naUnder := false
	_, aggrVM := e.ScenarioVM("na-aggr")
	platformVM := map[string]bool{} // the PowerFlex and NetApp cases' VMs
	for _, sc := range e.Scenarios {
		if strings.HasPrefix(sc.Key, "pf-") || strings.HasPrefix(sc.Key, "na-") {
			platformVM["/"+sc.VM] = true
		}
	}
	for _, c := range fresh.Causes {
		if c.Kind == "aggr" && slices.ContainsFunc(c.VMs, func(v string) bool { return strings.HasSuffix(v, "/"+aggrVM) }) {
			naUnder = true
		}
		if c.Kind == "host" && slices.ContainsFunc(c.VMs, func(v string) bool {
			_, n, _ := strings.Cut(v, "/")
			return platformVM["/"+n]
		}) {
			t.Errorf("PowerFlex or NetApp VM on the host side: %+v", c)
		}
	}
	if !naUnder {
		t.Errorf("the na-aggr VM %s not under an ONTAP aggregate", aggrVM)
	}
	if fresh.Causes[0].Kind == "host" {
		t.Error("host side ranked first")
	}

	// Aria stops: 20 minutes without a sample.
	dm.AriaDown = time.Now().Add(-20 * time.Minute)
	srv.freshCache.reset()
	srv.srcCache.reset()
	srv.vmMetricCache.reset()
	var stale Estate
	get(t, h, "/api/estate", &stale)
	if stale.VMsAsOf == nil || stale.SlowTotal != fresh.SlowTotal {
		t.Errorf("Aria down: %d slow (was %d), as of %v", stale.SlowTotal, fresh.SlowTotal, stale.VMsAsOf)
	}
	for _, k := range storage {
		if !slices.ContainsFunc(stale.Causes, func(c Cause) bool { return c.Key == k }) {
			t.Errorf("Aria down: storage cause %s gone", k)
		}
	}
	if len(stale.Groups) != len(fresh.Groups) {
		t.Errorf("Aria down: %d slow groups, was %d", len(stale.Groups), len(fresh.Groups))
	}

	// A replica that never saw Aria fresh: "unknown", not 0, storage rows still there.
	srv2 := newSrv()
	h2 := srv2.Handler()
	var unk Estate
	get(t, h2, "/api/estate", &unk)
	if !unk.VMsUnknown || unk.SlowTotal != 0 || unk.StorageCauses != len(storage) {
		t.Errorf("never fresh: unknown %v, %d slow, %d storage causes (want %d)", unk.VMsUnknown, unk.SlowTotal, unk.StorageCauses, len(storage))
	}
	var rep Report
	if code := get(t, h2, "/api/report", &rep); code != 200 {
		t.Fatalf("report %d", code)
	}
	found := false
	for _, c := range rep.Headline {
		if strings.HasPrefix(c.Label, "VMs slow now") {
			found = true
			if c.Level != "unknown" || c.Text != "unknown" {
				t.Errorf("report VMs slow now while Aria is down: %+v", c)
			}
		}
	}
	if !found || rep.Problems == 0 {
		t.Errorf("report headline %+v, problems %d", rep.Headline, rep.Problems)
	}
	var rep1 Report
	get(t, h, "/api/report", &rep1)
	if !slices.ContainsFunc(rep1.Headline, func(c ReportCount) bool { return strings.Contains(c.Label, "as of") && c.N == float64(fresh.SlowTotal) }) {
		t.Errorf("report keeps the last known count: %+v", rep1.Headline)
	}
	md := rep1.Markdown()
	for _, want := range []string{"Root causes now", "FE directors busy now", "PowerFlex volumes slow now", "NetApp volumes slow now"} {
		if !strings.Contains(md, want) {
			t.Errorf("report markdown lacks %q", want)
		}
	}

	var d Diagnosis
	if code := get(t, h2, "/api/vms/vcsa-prod-01/ora-prod-db71/diagnosis", &d); code != 200 {
		t.Fatalf("diagnosis %d", code)
	}
	if d.Verdict.State != "nodata" || !strings.HasPrefix(d.Verdict.Title, "Aria has sent nothing for 20 min") {
		t.Errorf("verdict while Aria is down: %+v", d.Verdict)
	}
}
