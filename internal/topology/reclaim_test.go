package topology

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/ocp"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// The full-scale audit's cases: Reclaim must never call storage safe that a
// host sees, a datastore or PV uses, or that is a snapshot; and a device that
// is a datastore in two vCenters is judged (and sized) once.
func TestReclaimNeverSafeWhenUsed(t *testing.T) {
	const (
		pmShared = "naa.60000970000120000001533030303031" // datastore in vc-a (VMs) and vc-b (empty)
		pmEmpty2 = "naa.60000970000120000001533030303032" // datastore in vc-a and vc-b, both empty
		pmOCP    = "naa.60000970000120000001533030303033" // hosts see it, no datastore or RDM, a PV is on it
		pmOrphan = "naa.60000970000120000001533030303034" // hosts see it, nothing uses it
		pfSys    = "7b2f7c3a00000002"
		pfDS     = "eui." + pfSys + "4a1b000100000001" // backs a datastore with VMs, PowerFlex says mapped nowhere
	)
	host := func(vc, cl string, luns ...string) kuparashit.Host {
		return kuparashit.Host{PWWNs: []string{"20:00:00:25:b5:00:00:0" + vc[len(vc)-1:]}, LUNs: luns, Cluster: cl, VC: vc}
	}
	ex := []*kuparashit.Export{
		{VC: "vc-a",
			ESX: map[string]kuparashit.Host{"esx-a1": host("vc-a", "CL-A", pmShared, pmEmpty2, pmOCP, pmOrphan, pfDS)},
			VMs: map[string]kuparashit.VM{
				"app1": {Hostname: "esx-a1", Datastore: "DS-SHARED"},
				"app2": {Hostname: "esx-a1", Datastore: "DS-PF"},
			},
			DS: map[string]kuparashit.Datastore{
				"DS-SHARED": {NAA: pmShared, Size: 4 << 40},
				"DS-E2-A":   {NAA: pmEmpty2, Size: 2 << 40},
				"DS-PF":     {NAA: pfDS, Size: 1 << 40},
			}},
		{VC: "vc-b",
			ESX: map[string]kuparashit.Host{"esx-b1": host("vc-b", "CL-B", pmShared, pmEmpty2)},
			VMs: map[string]kuparashit.VM{},
			DS: map[string]kuparashit.Datastore{
				"DS-SHARED-B": {NAA: pmShared, Size: 4 << 40},
				"DS-E2-B":     {NAA: pmEmpty2, Size: 2 << 40},
			}},
	}
	alloc := func(b int64) *int64 { return &b }
	pm := &unisphere.Inventory{Source: "u4p", Arrays: []unisphere.ArrayInventory{{Array: "000120000001", Volumes: []unisphere.Volume{
		{ID: "00031", NAA: pmShared, SizeBytes: 4 << 40, SGs: []string{"SG_A"}, AllocBytes: alloc(1 << 40)},
		{ID: "00032", NAA: pmEmpty2, SizeBytes: 2 << 40, SGs: []string{"SG_A"}, AllocBytes: alloc(300 << 30)},
		{ID: "00033", NAA: pmOCP, SizeBytes: 100 << 30, SGs: []string{"SG_A"}},
		{ID: "00034", NAA: pmOrphan, SizeBytes: 100 << 30, SGs: []string{"SG_A"}, AllocBytes: alloc(10 << 30)},
	}}}}
	pf := &powerflex.Inventory{Name: "pflex-02", SystemID: pfSys, System: "pflex-02", Pools: []powerflex.Pool{{ID: "p1", Name: "SP1"}},
		Volumes: []powerflex.Volume{
			{ID: "4a1b000100000001", Name: "pf02-vol0001", PoolID: "p1", SizeInKb: 1 << 30},                                                            // datastore, no SDC
			{ID: "4a1b000100000002", Name: "pf02-vol0002", PoolID: "p1", SizeInKb: 1 << 20, AllocBytes: alloc(64 << 20)},                               // unmapped, unused
			{ID: "4a1b000100000003", Name: "pf02-vol0002-snap", PoolID: "p1", SizeInKb: 1 << 20, VolumeType: "Snapshot", Ancestor: "4a1b000100000002"}, // snapshot
		}}
	oc := &ocp.Inventory{Cluster: "ocp-3", Collected: time.Now(), PVs: []ocp.PV{
		{Name: "pv-data-00538", Claim: "ns238/data-00538", Phase: "Bound", NAA: pmOCP, SizeBytes: 100 << 30, Pods: []string{"ns238/db-0"}},
	}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{PowerMax: []*unisphere.Inventory{pm}, PowerFlex: []*powerflex.Inventory{pf}, OpenShift: []*ocp.Inventory{oc}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()

	// A LUN hosts see with a PV on it is OpenShift's, not unused (and Home's count follows).
	l, err := s.LUN(ctx, pmOCP)
	if err != nil {
		t.Fatal(err)
	}
	if l.Kind != KindOpenShift || l.Delete.Verdict != "in_use" {
		t.Errorf("LUN with a PV: kind %s verdict %s", l.Kind, l.Delete.Verdict)
	}
	sm, err := s.Summary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sm.LUNsByKind["unused"] != 1 {
		t.Errorf("unused LUNs %d, want 1 (only the orphan)", sm.LUNsByKind["unused"])
	}
	rows, _, err := s.ListLUNs(ctx, LUNFilter{Kind: "unused"}, Page{Limit: 50})
	if err != nil || len(rows) != 1 || rows[0].NAA != pmOrphan {
		t.Errorf("unused list %+v %v", rows, err)
	}

	// A PowerFlex snapshot is a restore point: check first.
	rc, err := s.Reclaim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]ReclaimItem{}
	for _, it := range rc.Items {
		// Only a plain unmapped PowerFlex volume may be safe: the site does not use PowerFlex replication.
		if it.Safe && (it.Kind != "powerflex" || strings.Contains(it.Name, "snap")) {
			t.Errorf("%s %s marked safe: %s", it.Kind, it.Name, it.Reason)
		}
		got[it.Kind+":"+it.Name] = it
	}
	if _, ok := got["powerflex:pf02-vol0001"]; ok {
		t.Error("PowerFlex volume that backs a datastore with VMs is listed")
	}
	if it, ok := got["powerflex:pf02-vol0002-snap"]; !ok || !strings.Contains(it.Reason, "snapshot") || it.Safe {
		t.Errorf("snapshot item %+v", it)
	}
	if it, ok := got["powerflex:pf02-vol0002"]; !ok || !it.Safe || it.AllocBytes == nil || *it.AllocBytes != 64<<20 {
		t.Errorf("unmapped volume %+v", it)
	}
	if _, ok := got["lun:00033"]; ok {
		t.Error("LUN with a PV listed as unused")
	}
	if it, ok := got["lun:00034"]; !ok || it.Array != "000120000001" || len(it.Groups) != 1 || it.Groups[0] != "SG_A" {
		t.Errorf("orphan LUN %+v", it)
	}

	// Datastores per device across vCenters.
	var ds []ReclaimItem
	for _, it := range rc.Items {
		if it.Kind == "datastore" {
			ds = append(ds, it)
		}
	}
	if len(ds) != 1 {
		t.Fatalf("datastore candidates %+v, want only the one empty in both vCenters", ds)
	}
	if d := ds[0]; d.Ref != pmEmpty2 || d.Where != "vc-a, vc-b" || d.SizeBytes != 2<<40 || d.AllocBytes == nil || *d.AllocBytes != 300<<30 ||
		!strings.Contains(d.Reason, "every vCenter") {
		t.Errorf("shared empty datastore %+v", d)
	}
	tot := rc.Totals["datastore"]
	if tot.Count != 1 || tot.Bytes != 2<<40 || tot.AllocBytes != 300<<30 || tot.AllocKnown != 1 {
		t.Errorf("datastore totals %+v: the device must count once", tot)
	}

	// The device page of the PowerFlex datastore still says in use.
	if d, err := s.LUN(ctx, pfDS); err != nil || d.Delete.Verdict != "in_use" {
		t.Errorf("PowerFlex datastore: %v %+v", err, d)
	}
}

func TestDeleteCheckHoldOnlyTightens(t *testing.T) {
	c := DeleteCheck{Verdict: "in_use", Reason: "datastore"}
	c.AddHold("replicated", "SRDF")
	if c.Verdict != "in_use" || c.Reason != "datastore" || len(c.Hold) != 1 {
		t.Errorf("%+v", c)
	}
	c = DeleteCheck{Verdict: "safe_to_unmask"}
	c.AddHold("check_first", "snapshot")
	c.AddHold("replicated", "SRDF")
	c.AddHold("check_first", "x")
	if c.Verdict != "replicated" || c.Reason != "SRDF" || len(c.Hold) != 3 {
		t.Errorf("%+v", c)
	}
}

// "Safe to unmask" needs OpenShift read: a worker node may use the device.
func TestDeleteCheckSafeNeedsOpenShift(t *testing.T) {
	for _, c := range []struct {
		name  string
		ocp   bool
		want  string
		holds int
	}{
		{"OpenShift read", true, "safe_to_unmask", 0},
		{"OpenShift not read", false, "check_first", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := &LUNDetail{LUNRow: LUNRow{Kind: KindNoHost}, PowerFlex: &PFVolume{System: "pflex-01"}, OpenShift: c.ocp}
			got := deleteCheck(d)
			if got.Verdict != c.want || len(got.Hold) != c.holds {
				t.Errorf("%+v, want %s with %d holds", got, c.want, c.holds)
			}
		})
	}
}
