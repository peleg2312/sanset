package sim

import (
	"context"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/ocp"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestSimTopologyCases builds a topology from the small estate through the
// real kuparashit, PowerFlex and OpenShift readers and finds every planted
// case: stale RDMs, LUN conflicts, two owners on one volume (PowerFlex in
// two clusters, a PowerMax datastore under a PV) and the unmapped PowerFlex
// datastores, and nothing else of those kinds.
// On a bad day system 3 (idx 2) rebuilds: its inventory says so, and the
// SDS-down impact then says check first.
func TestSimPowerFlexRebuildHealth(t *testing.T) {
	e := New(Small, 1)
	e.MakeBadDay()
	t.Setenv("SIM_PW", "x")
	for _, idx := range []int{1, 2} {
		srv := httptest.NewServer(e.PowerFlex(idx))
		c, err := powerflex.New(config.Source{Name: "pf", Type: config.TypePowerFlex, URL: srv.URL, Username: "ro", PasswordEnv: "SIM_PW",
			Budget: config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		inv, err := c.ReadInventory(context.Background(), time.Now())
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		h := inv.Pools[0].Health
		if h == nil || (h.RebuildBps > 0) != (idx == 2) || inv.Pools[0].SparePct != 13 || len(inv.PDs) != 1 || inv.SDSs[0].PDID != "pd01" || inv.Devices[0].MaxKb == 0 {
			t.Errorf("idx %d: health %+v pool %+v pds %v", idx, h, inv.Pools[0], inv.PDs)
		}
	}
}

func TestSimTopologyCases(t *testing.T) {
	s := Small
	s.OCPClusters = 2
	e := New(s, 1)
	dir := t.TempDir()
	if err := e.WriteExports(dir); err != nil {
		t.Fatal(err)
	}
	ex, err := kuparashit.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SIM_PW", "x")
	src := func(typ, url string, i int) config.Source {
		c := config.Source{Name: fmt.Sprintf("%s-%d", typ, i), Type: typ, URL: url, Username: "ro", PasswordEnv: "SIM_PW"}
		c.Budget = config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}
		return c
	}
	ctx := context.Background()
	var in topology.Inputs
	for i := 0; i < s.PowerFlex; i++ {
		srv := httptest.NewServer(e.PowerFlex(i))
		defer srv.Close()
		c, err := powerflex.New(src(config.TypePowerFlex, srv.URL, i), nil)
		if err != nil {
			t.Fatal(err)
		}
		inv, err := c.ReadInventory(ctx, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		in.PowerFlex = append(in.PowerFlex, inv)
	}
	for i := 0; i < s.OCPClusters; i++ {
		srv := httptest.NewServer(e.OpenShift(i))
		defer srv.Close()
		c, err := ocp.New(src(config.TypeOCP, srv.URL, i), nil)
		if err != nil {
			t.Fatal(err)
		}
		inv, err := c.ReadInventory(ctx, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		inv.Cluster = fmt.Sprintf("ocp%d", i+1)
		in.OpenShift = append(in.OpenShift, inv)
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(ctx, path, ex, in); err != nil {
		t.Fatal(err)
	}
	snap, err := topology.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	issues, err := snap.IssueCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// One SDS of a healthy system: survivable (13% spare covers one of 8 SDSs), never more.
	im, err := snap.Impact(ctx, "sds", "pflex-01/sds-01-03")
	if err != nil {
		t.Fatal(err)
	}
	if im.PowerFlex == nil || im.PowerFlex.Verdict != topology.PFSurvivable || im.PowerFlex.Volumes == 0 || len(im.LoseAccess) != 0 {
		t.Errorf("sds impact %+v", im.PowerFlex)
	}
	if issues["rdm_no_hosts"] != len(e.StaleRDMs) || issues["lun_conflict"] != len(e.Conflicts) {
		t.Errorf("issues %v: want %d stale RDMs and %d conflicts", issues, len(e.StaleRDMs), len(e.Conflicts))
	}
	// PowerFlex datastores are eui.<system id><volume id> and join their
	// volume; the SDC's own device on each ESXi host is no LUN.
	ds0 := "eui." + PFSystemID(0) + PFVolumeID(0, 0)
	if d, err := snap.LUN(ctx, ds0); err != nil || d.PowerFlex == nil || d.Kind != "datastore" {
		t.Errorf("PowerFlex datastore %s: %v %+v", ds0, err, d)
	}
	if len(e.PFESXi[0]) == 0 {
		t.Fatal("no ESXi SDC hosts")
	}
	if _, err := snap.LUN(ctx, "eui."+PFSystemID(0)+PFESXiSDCID(0, 0)); err == nil {
		t.Error("the SDC device is a LUN")
	}
	rc, err := snap.Reclaim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range rc.Items {
		if strings.Contains(it.Ref, "e5c1") {
			t.Errorf("SDC device on Reclaim: %+v", it)
		}
	}
	// Volume 0 of every system is an ESXi datastore PowerFlex maps to no SDC.
	if issues["powerflex_unmapped_in_use"] != s.PowerFlex {
		t.Errorf("unmapped in use: %d, want %d", issues["powerflex_unmapped_in_use"], s.PowerFlex)
	}
	fs, err := snap.Findings(ctx, "volume_two_owners")
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != len(e.TwoOwners) {
		t.Fatalf("two owners: %d findings, want %d: %+v", len(fs), len(e.TwoOwners), fs)
	}
	all := ""
	for _, f := range fs {
		all += f.Object + " " + f.Detail + " " + strings.Join(f.Refs, " ") + "\n"
	}
	for _, c := range e.TwoOwners {
		want := c.Object
		if strings.Contains(want, "/") { // PowerFlex: the finding names the volume
			want = "2 OpenShift clusters"
		}
		if !strings.Contains(all, want) {
			t.Errorf("case %s (%s) not found in:\n%s", c.What, c.Object, all)
		}
	}
	// Multipath: vc01's export carries records (luns_detail form); each planted host breaks its check.
	if len(e.MPBadHosts()) != 6 {
		t.Errorf("multipath plants: %v", e.MPBadHosts())
	}
	for check, host := range e.MPBadHosts() {
		fs, err := snap.Findings(ctx, check)
		if err != nil {
			t.Fatal(err)
		}
		hit := false
		for _, f := range fs {
			hit = hit || f.Object == host
		}
		if !hit {
			t.Errorf("%s: planted host %s not found in %+v", check, host, fs)
		}
	}
	// HBA versions: one vc01 host on an older driver and firmware; its cluster is mixed.
	oldHost, oldCluster := e.HBAOldHost()
	fs, err = snap.Findings(ctx, "hba_mixed_cluster")
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != 1 || fs[0].Object != oldCluster || !strings.Contains(fs[0].Detail, "nfnic 5.0.0.37 on 1 host") ||
		!strings.Contains(strings.Join(fs[0].Refs, " "), "host:"+oldHost) {
		t.Errorf("hba_mixed_cluster: want %s (%s), got %+v", oldCluster, oldHost, fs)
	}
}

// The small estate's vc01 has datastores that are not one SAN device: a
// VMFS on two extents with VMs' data disks, NFS (naa "" and no naa key,
// as at the site) and vSAN. Through the real reader and builder: the second
// extent is a datastore LUN in use, NFS/vSAN are no LUN, and VMs on NFS
// have no blind path.
func TestSimSpannedAndNFSDatastores(t *testing.T) {
	e := New(Small, 1)
	dir := t.TempDir()
	if err := e.WriteExports(dir); err != nil {
		t.Fatal(err)
	}
	ex, err := kuparashit.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var span kuparashit.Datastore
	var notSAN, onNFS int
	var nfsName string
	for _, x := range ex {
		for n, d := range x.DS {
			if strings.HasSuffix(n, "-SPAN01") {
				span = d
			}
			if d.NotSAN != "" || strings.HasSuffix(n, "-NFS01") {
				notSAN++
				if strings.HasSuffix(n, "-NFS01") {
					nfsName = x.VC + "/" + n
				}
			}
		}
		for _, v := range x.VMs {
			if strings.HasSuffix(v.Datastore, "-NFS01") {
				onNFS++
			}
		}
	}
	if len(span.Extents) != 2 || notSAN != 3 || onNFS == 0 {
		t.Fatalf("span %+v, %d not-SAN datastores, %d VMs on NFS", span, notSAN, onNFS)
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), path, ex, topology.Inputs{}); err != nil {
		t.Fatal(err)
	}
	s, err := topology.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d, err := s.LUN(context.Background(), span.Extents[1])
	if err != nil {
		t.Fatal(err)
	}
	if d.Kind != "datastore" || len(d.VMRefs) < 2 || d.Delete.Verdict != "in_use" {
		t.Errorf("second extent: %s, %d VMs, %s", d.Kind, len(d.VMRefs), d.Delete.Verdict)
	}
	if _, err := s.LUN(context.Background(), "naa.not found"); err == nil {
		t.Error(`a fake LUN "naa.not found" for ` + nfsName)
	}
	issues, _, err := s.IssuesOf(context.Background(), 10000, "path_host_blind")
	if err != nil {
		t.Fatal(err)
	}
	for _, is := range issues {
		if strings.Contains(is.Detail, "not found") || strings.Contains(is.Detail, "vsan") {
			t.Errorf("blind path to a non-SAN datastore: %+v", is)
		}
	}
}
