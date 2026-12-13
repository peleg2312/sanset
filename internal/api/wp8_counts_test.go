package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/topology"
)

// WP8 (UX audit 2026-12-11): the same count from two places is equal.

// The report's capacity buckets are cumulative: a pool full within 30 days
// is also full within 90 days (F6).
func TestReportCapacityBucketsCumulative(t *testing.T) {
	d := func(v float64) *float64 { return &v }
	in := &reportIn{day: reportDay{Today: true}, capa: &capacityResp{Pools: []Pool{
		{Platform: "ontap", Array: "na1", Name: "aggr1", Used: 50, Total: 100, DaysLeft: d(20)},
		{Platform: "powermax", Array: "A1", Name: "SRP_1", Used: 50, Total: 100, DaysLeft: d(60)},
		{Platform: "powermax", Array: "A2", Name: "SRP_1", Used: 50, Total: 100, DaysLeft: d(400)},
	}}}
	sec := capacitySection(in)
	n := map[string]float64{}
	for _, c := range sec.Counts {
		n[c.Label] = c.N
	}
	if n["Pools full within 30 days"] != 1 || n["Pools full within 90 days"] != 2 {
		t.Errorf("buckets %v: want 1 within 30 and 2 within 90", n)
	}
}

// The report counts optics once: bad + weak + dropping, as Home and the
// Optics table (F18).
func TestReportOneOpticsCount(t *testing.T) {
	in := &reportIn{day: reportDay{Today: true}, optics: &opticsResp{Bad: 0, Weak: 2, Dropping: 2, Total: 100,
		Ports: []OpticPort{{Switch: "s", Port: "fc1/1", State: "weak"}, {Switch: "s", Port: "fc1/2", State: "weak"}, {Switch: "s", Port: "fc1/3", State: "dropping"}, {Switch: "s", Port: "fc1/4", State: "dropping"}}}}
	sec := fabricSection(in)
	var look float64
	for _, c := range sec.Counts {
		if c.Label == "Optics to look at" {
			look = c.N
		}
	}
	var rows int
	for _, tb := range sec.Tables {
		if tb.Title == "Optics" {
			rows = tb.Total
		}
	}
	if look != 4 || rows != 4 {
		t.Errorf("optics to look at %v, table %d: want 4 and 4", look, rows)
	}
}

// Port counters' credit losses reach the switch-health check (F135): the
// check and /congestion no longer disagree.
func TestPortCreditLossInHealth(t *testing.T) {
	out := &switchHealthResp{Switches: []SwitchHealth{
		{Switch: "mds-a-01", State: "pass", ReadAt: time.Unix(1, 0), Checks: []mds.Check{{Name: "creditloss", State: "pass", Reason: "No credit-loss event in 7 days."}}},
		{Switch: "mds-a-02", State: "pass", ReadAt: time.Unix(1, 0), Checks: []mds.Check{{Name: "creditloss", State: "pass"}}},
	}}
	portCreditLoss(out, map[string]float64{"mds-a-01\x00fc3/48": 3})
	if out.Warn != 1 || out.Pass != 1 || out.WarnChecks != 1 || out.Switches[0].Switch != "mds-a-01" || out.Switches[0].State != "warn" ||
		!strings.Contains(out.Switches[0].Checks[0].Reason, "fc3/48 3") {
		t.Errorf("%+v", out)
	}
}

// One row per (system, pool) whatever the store answers (F107).
func TestMergeMaxBy(t *testing.T) {
	ser := []metrics.Series{
		{Labels: map[string]string{"system": "pf", "pool": "p1", "sds": "a"}, Points: [][2]float64{{1, 2}, {2, 5}}},
		{Labels: map[string]string{"system": "pf", "pool": "p1", "sds": "b"}, Points: [][2]float64{{1, 4}, {3, 1}}},
		{Labels: map[string]string{"system": "pf", "pool": "p2", "sds": "a"}, Points: [][2]float64{{1, 1}}},
	}
	got := mergeMaxBy(ser, [2]string{"system", "pool"})
	if len(got) != 2 || len(got[0].Points) != 3 || got[0].Points[0][1] != 4 || got[0].Points[1][1] != 5 {
		t.Errorf("%+v", got)
	}
}

// A shared group's owner names the cluster and the count, not one namespace (F119).
func TestSharedOwner(t *testing.T) {
	if s := sharedOwner(GroupCap{Owner: "ocp-prod-02 / catalog-stg-3", Owners: 358}); s != "ocp-prod-02 (358 namespaces)" {
		t.Errorf("%q", s)
	}
	if s := sharedOwner(GroupCap{Owner: "VDI", Owners: 3}); s != "" {
		t.Errorf("%q", s)
	}
}

// The arrays list and the array page count the same units (F32).
func TestArrayUnits(t *testing.T) {
	for _, c := range []struct {
		inv  topology.ArrayInv
		want int
	}{
		{topology.ArrayInv{Platform: topology.PlatPowerMax, Groups: 18, Volumes: 12000}, 18},
		{topology.ArrayInv{Platform: topology.PlatONTAP, Groups: 136, Volumes: 251}, 136},
		{topology.ArrayInv{Platform: topology.PlatPowerFlex, Groups: 8, Volumes: 32, Snapshots: 1}, 32},
	} {
		if got := arrayUnits(c.inv); got != c.want {
			t.Errorf("%s: %d, want %d", c.inv.Platform, got, c.want)
		}
	}
}

// One demo estate, several pages: the same number on each (WP8 Check list).
func TestDemoWP8Consistency(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 300, VMs: 2400})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	var srcs []demo.Source
	var cfg []config.Source
	for _, sw := range e.MDS {
		srcs = append(srcs, demo.Source{Type: "mds", Name: sw})
		cfg = append(cfg, config.Source{Type: "mds", Name: sw})
	}
	vm := httptest.NewServer(&demo.Metrics{E: e, Sources: srcs})
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}
	srv.SetSources(cfg)
	h := srv.Handler()

	// F1: one NX-OS version per switch on Switch inventory, Sources and Advisories (the resolver).
	var inv InventoryResp
	if code := get(t, h, "/api/fabric/inventory", &inv); code != 200 {
		t.Fatalf("inventory: %d", code)
	}
	invVer := map[string]string{}
	for _, r := range inv.Rows {
		invVer[r.Name] = r.Version
	}
	est, err := srv.advEstate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var src sourcesResp
	get(t, h, "/api/sources", &src)
	srcVer := map[string]string{}
	for _, s := range src.Sources {
		if s.Type == "mds" {
			srcVer[s.Name] = s.Version
		}
	}
	n := 0
	for _, o := range est.objects {
		if o.Product != "mds" {
			continue
		}
		n++
		if o.Version == "" || o.Version != invVer[o.Name] || o.Version != srcVer[o.Name] {
			t.Errorf("%s: advisories %q, inventory %q, sources %q", o.Name, o.Version, invVer[o.Name], srcVer[o.Name])
		}
	}
	if n == 0 {
		t.Fatal("no switch versions")
	}

	// F2: ESXi rules match from the kuparashit builds; the coverage says so.
	var adv advisoriesResp
	if code := get(t, h, "/api/advisories", &adv); code != 200 {
		t.Fatalf("advisories: %d", code)
	}
	old := 0
	vs, _ := snaps.cur.Load().snap.Versions(context.Background())
	for _, v := range vs {
		if v.Component == topology.CompESXi && v.Version == "8.0U3b" {
			old++
		}
	}
	found := false
	for _, m := range adv.Matches {
		if m.Rule.ID == "VMSA-2026-0021" {
			found = true
			if m.Affected != old || old == 0 {
				t.Errorf("VMSA-2026-0021: %d affected, %d hosts on 8.0U3b", m.Affected, old)
			}
		}
	}
	if !found && srv.advisoryConf().Demo {
		t.Error("VMSA-2026-0021 not matched")
	}
	for _, c := range adv.Coverage {
		if c.Product == "esxi" && c.Known == 0 {
			t.Errorf("ESXi coverage %+v", c)
		}
	}

	// F32: the arrays list and each array page count the same units and SDCs.
	var arr arraysResp
	if code := get(t, h, "/api/arrays", &arr); code != 200 {
		t.Fatalf("arrays: %d", code)
	}
	for _, a := range arr.Arrays {
		if a.NotRead != nil {
			continue
		}
		var p ArrayPage
		if code := get(t, h, "/api/arrays/"+a.Name+"?platform="+a.Platform, &p); code != 200 {
			t.Fatalf("array %s: %d", a.Name, code)
		}
		if a.UnitCount != p.UnitsTotal {
			t.Errorf("%s: list %d units, page %d", a.Name, a.UnitCount, p.UnitsTotal)
		}
		if a.Platform == topology.PlatPowerFlex && len(p.SDCs) > 0 && a.Hosts != len(p.SDCs) {
			t.Errorf("%s: list %d hosts, page %d SDCs", a.Name, a.Hosts, len(p.SDCs))
		}
	}

	// F118: "No copy at all" counts each object once: PVs ride on their group or volume.
	var prot protResp
	if code := get(t, h, "/api/protection?limit=1", &prot); code == 200 {
		rows := prot.Counts["powermax"].Gaps + prot.Counts["netapp"].Gaps
		if prot.Total < rows || prot.Total > rows+prot.Counts["openshift"].Gaps {
			t.Errorf("protection total %d, groups and volumes %d", prot.Total, rows)
		}
		if os := prot.Counts["openshift"].Gaps; os > 0 && prot.Total == rows+os {
			t.Errorf("protection counts %d PVs twice", os)
		}
	}
}
