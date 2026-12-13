package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestDemoOpenShift checks the OpenShift volumes page against the demo estate:
// cards per cluster, slowest-first order across PowerMax groups and PowerFlex
// volumes, and the PowerFlex latency cells.
func TestDemoOpenShift(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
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

	var sum topology.OCPSummary
	if code := get(t, h, "/api/ocp", &sum); code != 200 || len(sum.Clusters) != len(demo.OCPClusters) {
		t.Fatalf("summary %d %+v", code, sum)
	}
	for _, c := range sum.Clusters {
		if c.PVs == 0 || c.Backends["powermax"] == 0 || c.Backends["powerflex"] == 0 || c.Backends["ontap"] == 0 || c.Backends["other"] != 0 || c.Unbound == 0 { // Trident NAS is ONTAP, not "other"
			t.Errorf("cluster %+v", c)
		}
	}
	var pvs struct {
		Rows  []topology.PVRow
		Total int
	}
	get(t, h, "/api/ocp/pvs?sort=-lat&limit=500", &pvs)
	if pvs.Total == 0 {
		t.Fatal("no PVs")
	}
	// The slowest are the edge cluster's PowerFlex volumes (a rebuild) and the slow OpenShift storage group.
	top := pvs.Rows[0]
	if top.Cluster != "ocp-edge-01" || top.PFVolume == "" {
		t.Errorf("slowest first: %+v", top)
	}
	sawGroup := false
	for _, r := range pvs.Rows {
		sawGroup = sawGroup || r.Group == "SG_OCP_PROD02"
	}
	if !sawGroup {
		t.Error("slow storage group SG_OCP_PROD02 not among the 500 slowest")
	}
	var st map[string]*VMStat
	get(t, h, "/api/pflexstats?v="+top.PFSystem+"/"+top.PFVolume, &st)
	if s := st[top.PFSystem+"/"+top.PFVolume]; s == nil || s.Write == nil || *s.Write < 4 || s.IOPS == nil || len(s.Spark) == 0 {
		t.Errorf("pflex stats %+v", s)
	}
	// Trident NVMe: the namespace is found in Harvest by the FlexVol name.
	get(t, h, "/api/ocp/pvs?backend=ontap&limit=50", &pvs)
	if pvs.Total == 0 || pvs.Rows[0].ONTAPVolume == "" {
		t.Fatalf("ontap rows %+v", pvs)
	}
	var os map[string]*OntapStat
	v := pvs.Rows[0].ONTAPVolume
	get(t, h, "/api/ontapstats?v="+v, &os)
	if s := os[v]; s == nil || s.Kind == "" || s.Write == nil || s.IOPS == nil || len(s.Spark) == 0 || s.SVM == "" || flexVolOf(s.Path) != v && s.Kind == "nvme" {
		t.Errorf("ontap stats %+v", s)
	} else if s.Kind == "nvme" && s.Subsystem == "" {
		t.Errorf("no subsystem %+v", s)
	}
	get(t, h, "/api/ocp/pvs?backend=ontap&sort=-lat&limit=5", &pvs)
	get(t, h, "/api/ontapstats?v="+pvs.Rows[0].ONTAPVolume, &os)
	if s := os[pvs.Rows[0].ONTAPVolume]; s == nil || s.Write == nil || *s.Write < 3 {
		t.Errorf("slowest NetApp PV should be on the busy aggregate: %+v", s)
	}
	get(t, h, "/api/ocp/pvs?health=unbound&limit=5", &pvs)
	if pvs.Total == 0 || pvs.Rows[0].Phase == "Bound" {
		t.Errorf("unbound %+v", pvs)
	}
}
