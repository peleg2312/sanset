package topology

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

const (
	naLUN    = "naa.600a098038304b733030313530303030" // serial 80Ks00150000
	naLIF    = "20:01:00:a0:98:5a:00:40"              // ntap-11's FC LIF lif_fc_1a
	naLIF12  = "20:01:00:a0:98:6b:00:40"              // ntap-12's FC LIF, zoned with the same HBA
	esxHBA   = "20:00:00:25:b5:aa:00:01"              // esx-a1 (db01's host)
	pmTarget = "50:00:09:73:00:0f:0a:00"
)

// estateWithEverything builds the fixture estate with a NetApp RDM on db01,
// Harvest's view of it, a PowerMax array, a PowerFlex system and a switch.
func estateWithEverything(t *testing.T) *Snapshot { return estateWithMod(t, nil) }

// estateWithMod is estateWithEverything with mod run on the exports and the
// ONTAP inventory before the build.
func estateWithMod(t *testing.T, mod func(ex []*kuparashit.Export, inv *ontap.Inventory)) *Snapshot {
	t.Helper()
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ex {
		if v, ok := e.VMs["db01"]; ok {
			v.NAAs = append(v.NAAs, naLUN)
			e.VMs["db01"] = v
			h := e.ESX[v.Hostname]
			h.LUNs = append(h.LUNs, naLUN)
			e.ESX[v.Hostname] = h
		}
	}
	inv := &ontap.Inventory{
		Volumes: []ontap.Volume{
			{Cluster: "ntap-11", SVM: "svm_san1", Name: "vol_esx_01", Aggr: "aggr1_01", Node: "ntap-11-01", SizeBytes: 2 << 40},
			{Cluster: "ntap-11", SVM: "svm_nas", Name: "vol_home", Aggr: "aggr1_02", Node: "ntap-11-02"},
			{Cluster: "ntap-12", SVM: "svm_dr", Name: "vol_dst_01"},
		},
		LUNs: []ontap.LUN{
			{Cluster: "ntap-11", SVM: "svm_san1", Volume: "vol_esx_01", Name: "lun_db01", Node: "ntap-11-01", SerialHex: "38304b733030313530303030", SizeBytes: 1 << 40},
			{Cluster: "ntap-12", SVM: "svm_dr", Volume: "vol_dst_01", Name: "lun_dst", SerialHex: "38304b773030303030303031"}, // no ESXi host sees it
		},
		LIFs: []ontap.LIF{
			{Cluster: "ntap-11", SVM: "svm_san1", Name: "lif_fc_1a", WWPN: naLIF, HomeNode: "ntap-11-01", HomePort: "0e", State: "up"},
			{Cluster: "ntap-12", SVM: "svm_dr", Name: "lif_dr_1a", WWPN: naLIF12, HomeNode: "ntap-12-01", HomePort: "0e", State: "up"},
		},
	}
	if mod != nil {
		mod(ex, inv)
	}
	pm := &unisphere.Inventory{Source: "u4p-1", Arrays: []unisphere.ArrayInventory{{Array: "000120000001",
		Volumes: []unisphere.Volume{{ID: "0093C", Name: "ds01", NAA: pfx + "31", SizeBytes: 2 << 40, SGs: []string{"SG_CL-001"}}},
		Ports:   []unisphere.Port{{ID: "FA-2D:4", WWPN: pmTarget}}}}}
	pf := &powerflex.Inventory{Name: "pf", SystemID: "7b2f7c3a3fa1e00f", System: "pflex-07",
		Volumes: []powerflex.Volume{{ID: "4a1b3c2d00000006", Name: "pf07-vol-orders"}}}
	fab := []*mds.Inventory{{Switch: "mds-a01", Fabric: "A", ZonesRead: true,
		Ports: []mds.Port{{Name: "fc11/45", VSAN: 10, State: "up"}, {Name: "fc1/2", VSAN: 10, State: "up"}, {Name: "fc1/3", VSAN: 10, State: "up"},
			{Name: "fc1/4", VSAN: 10, State: "up"}},
		Logins: []mds.Login{{Port: "fc11/45", VSAN: 10, WWPN: esxHBA}, {Port: "fc1/2", VSAN: 10, WWPN: naLIF}, {Port: "fc1/3", VSAN: 10, WWPN: pmTarget},
			{Port: "fc1/4", VSAN: 10, WWPN: naLIF12}},
		Zones: []mds.Zone{{VSAN: 10, Name: "z_esx_a1_pm", Members: []string{esxHBA, pmTarget}},
			{VSAN: 10, Name: "z_esx_a1_na", Members: []string{esxHBA, naLIF, naLIF12}}}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	st, err := Build(context.Background(), path, ex, Inputs{ONTAP: inv, PowerMax: []*unisphere.Inventory{pm}, PowerFlex: []*powerflex.Inventory{pf}, Fabric: fab})
	if err != nil {
		t.Fatal(err)
	}
	if st.ONTAPLUNs != 2 || st.ONTAPLinked != 1 || st.ONTAPLIFs != 2 {
		t.Errorf("stats %+v", st)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// A NetApp device on a VM's path names its cluster, SVM, volume and LUN, as
// a PowerMax device names its array, storage group and device.
func TestNetAppPathAndLUN(t *testing.T) {
	s := estateWithEverything(t)
	ctx := context.Background()
	rows, err := s.VMPath(ctx, "vc-a", "db01")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range rows {
		if r.NAA != naLUN {
			continue
		}
		found = true
		if r.Platform != "netapp" || r.NetApp == nil || r.NetApp.Cluster != "ntap-11" || r.NetApp.SVM != "svm_san1" ||
			r.NetApp.Volume != "vol_esx_01" || r.NetApp.LUN != "lun_db01" || r.NetApp.Aggr != "aggr1_01" {
			t.Errorf("netapp row %+v %+v", r, r.NetApp)
		}
	}
	if !found {
		t.Fatal("no NetApp row on db01's path")
	}
	// The NetApp row's array ports are ntap-11's LIFs only (Harvest's
	// fc_lif_labels), with the switch port each logs in to: the HBA is also
	// zoned with ntap-12's LIF and a PowerMax port, which do not serve it.
	lanes := 0
	for _, r := range rows {
		if r.NAA != naLUN || r.WWPN != esxHBA {
			continue
		}
		lanes++
		if len(r.Targets) != 1 {
			t.Fatalf("netapp targets %+v", r.Targets)
		}
		g := r.Targets[0]
		if g.WWPN != naLIF || g.Vendor != "netapp" || g.Cluster != "ntap-11" || g.SVM != "svm_san1" || g.LIF != "lif_fc_1a" ||
			g.HomeNode != "ntap-11-01" || g.HomePort != "0e" || g.LIFState != "up" || g.Switch != "mds-a01" || g.SwitchPort != "fc1/2" {
			t.Errorf("netapp target %+v", g)
		}
	}
	if lanes != 1 {
		t.Errorf("%d NetApp lanes on %s, want 1", lanes, esxHBA)
	}
	d, err := s.LUN(ctx, naLUN)
	if err != nil {
		t.Fatal(err)
	}
	if d.NetApp == nil || d.NetApp.Cluster != "ntap-11" || d.System != "ntap-11" || d.Volume != "svm_san1/vol_esx_01/lun_db01" || d.SizeBytes != 1<<40 {
		t.Errorf("lun %+v %+v", d.LUNRow, d.NetApp)
	}
	// The LUN list's array filter takes a NetApp cluster; q matches volume names.
	for _, tc := range []struct {
		f    LUNFilter
		want string
	}{
		{LUNFilter{Array: "ntap-11"}, naLUN},
		{LUNFilter{Q: "vol_esx_01"}, naLUN},
		{LUNFilter{Q: "SG_CL-001"}, pfx + "31"},
		{LUNFilter{Q: "0093c"}, pfx + "31"},
		{LUNFilter{Q: "000120000001", Array: "000120000001"}, pfx + "31"},
	} {
		rows, n, err := s.ListLUNs(ctx, tc.f, Page{Limit: 10})
		if err != nil || n != 1 || rows[0].NAA != tc.want {
			t.Errorf("%+v: %d %+v %v", tc.f, n, rows, err)
		}
	}
	cl, err := s.ONTAPClusters(ctx)
	if err != nil || strings.Join(cl, ",") != "ntap-11,ntap-12" {
		t.Errorf("clusters %v %v", cl, err)
	}
	so, err := s.SourceObjects(ctx)
	if err != nil || len(so.ONTAP) != 2 {
		t.Errorf("source objects %+v %v", so, err)
	}
}

const (
	naDst    = "naa.600a098038304b773030303030303031" // lun_dst: no ESXi host sees it
	pfOrders = "eui.7b2f7c3a3fa1e00f4a1b3c2d00000006" // pf07-vol-orders: no ESXi host, no SDC
)

// Every ONTAP LUN and PowerFlex volume is in the LUN list, also those no ESXi
// host sees, and its page says "check first", never safe.
func TestNoESXiDevicesListed(t *testing.T) {
	s := estateWithEverything(t)
	ctx := context.Background()
	for _, tc := range []struct {
		array, want string
	}{{"ntap-12", naDst}, {"pflex-07", pfOrders}} {
		rows, n, err := s.ListLUNs(ctx, LUNFilter{Array: tc.array}, Page{Limit: 10})
		if err != nil || n != 1 || rows[0].NAA != tc.want || rows[0].Kind != KindNoHost {
			t.Errorf("%s: %d %+v %v", tc.array, n, rows, err)
		}
		d, err := s.LUN(ctx, tc.want)
		if err != nil {
			t.Fatal(err)
		}
		want, holds := "check_first", 1 // NetApp: igroups not read
		if tc.want == pfOrders {
			want, holds = "check_first", 1 // PowerFlex: mapped to no SDC, but this estate has no OpenShift read
		}
		if d.Delete.Verdict != want || len(d.Delete.Hold) != holds {
			t.Errorf("%s: delete %+v", tc.want, d.Delete)
		}
	}
	d, _ := s.LUN(ctx, naDst)
	if d.NetApp == nil || d.NetApp.Volume != "vol_dst_01" || d.System != "ntap-12" {
		t.Errorf("netapp %+v %+v", d.LUNRow, d.NetApp)
	}
	// A volume with no LUN shows under the cluster's LUN list.
	vs, n, err := s.ONTAPVolumesNoLUN(ctx, "ntap-11", "VOL_HOME", 10)
	if err != nil || n != 1 || vs[0].SVM != "svm_nas" {
		t.Errorf("volumes %d %+v %v", n, vs, err)
	}
	if vs, n, _ := s.ONTAPVolumesNoLUN(ctx, "ntap-11", "vol_esx_01", 10); n != 0 {
		t.Errorf("volume with a LUN listed: %+v", vs)
	}
}

// Search finds every SAN object, each hit opening the right page and saying
// where the object lives.
func TestSearchEverySANObject(t *testing.T) {
	s := estateWithEverything(t)
	ctx := context.Background()
	for _, tc := range []struct{ q, kind, ref, where string }{
		{"SG_CL-001", "sg", "/o/pmax-sg?array=000120000001&sg=SG_CL-001", "PowerMax 000120000001"},
		{"000120000001", "array", "/arrays/000120000001?platform=powermax", "PowerMax · u4p-1"},
		{"0093C", "device", "/luns/" + pfx + "31", "PowerMax 000120000001"},
		{"mds-a01", "switch", "/fabric/mds-a01", "Fabric A"},
		{"mds-a01 fc11/45", "port", "/fabric/mds-a01?port=fc11%2F45", "Fabric A"},
		{"FA-2D:4", "feport", "/o/pmax-port?array=000120000001&port=FA-2D%3A4", "PowerMax 000120000001 · mds-a01 fc1/3"},
		{"FA-2D:4", "port", "/fabric/mds-a01?port=fc1%2F3", ""}, // the switch port it logs in on, second
		{"FA-2D", "director", "/o/pmax-director?array=000120000001&director=FA-2D", "PowerMax 000120000001"},
		{"z_esx_a1_pm", "zone", "/o/mds-zone?fabric=A&name=z_esx_a1_pm&vsan=10", "Fabric A · VSAN 10"},
		{pmTarget, "target", "/fabric/mds-a01?port=fc1%2F3", "PowerMax 000120000001 FA-2D:4 · mds-a01 fc1/3"},
		{"500009730", "target", "/fabric/mds-a01?port=fc1%2F3", ""}, // WWPN without colons
		{naLIF, "target", "/fabric/mds-a01?port=fc1%2F2", "NetApp ntap-11 svm_san1 lif_fc_1a · mds-a01 fc1/2"},
		{"lif_fc_1a", "lif", "/o/netapp-lif?cluster=ntap-11&lif=lif_fc_1a&svm=svm_san1", "NetApp ntap-11 · svm_san1 · mds-a01 fc1/2"},
		{"lif_fc_1a", "target", "/fabric/mds-a01?port=fc1%2F2", ""},
		{"pf07-vol-orders", "pfvol", "/o/pflex-volume?system=pflex-07&volume=pf07-vol-orders", "PowerFlex pflex-07 · "},
		{"pflex-07", "array", "/arrays/pflex-07?platform=powerflex", "PowerFlex"},
		{"ntap-11", "array", "/arrays/ntap-11?platform=ontap", "NetApp cluster"},
		{"svm_san1", "svm", "/o/netapp-svm?cluster=ntap-11&svm=svm_san1", "NetApp ntap-11"},
		{"vol_esx_01", "ontap_volume", "/o/netapp-volume?cluster=ntap-11&svm=svm_san1&volume=vol_esx_01", "NetApp ntap-11 · svm_san1"},
		{"vol_home", "ontap_volume", "/o/netapp-volume?cluster=ntap-11&svm=svm_nas&volume=vol_home", "NetApp ntap-11 · svm_nas"},
		{"lun_db01", "ontap_lun", "/luns/" + naLUN, "NetApp ntap-11 · svm_san1/vol_esx_01"},
		{"lun_dst", "ontap_lun", "/luns/" + naDst, "NetApp ntap-12 · svm_dr/vol_dst_01"},
		{"600a098038304b733030", "lun", naLUN, "NetApp ntap-11 · svm_san1/vol_esx_01/lun_db01"}, // NAA without "naa."
		{naLUN, "lun", naLUN, "NetApp ntap-11 · svm_san1/vol_esx_01/lun_db01"},
		{"20000025b5aa", "host", "", "vc-a"}, // HBA WWPN without colons
	} {
		hits, err := s.Search(ctx, tc.q, 20)
		if err != nil {
			t.Fatalf("%s: %v", tc.q, err)
		}
		ok := false
		for _, h := range hits {
			if h.Kind == tc.kind && (tc.ref == "" || h.Ref == tc.ref) && (tc.where == "" || h.Where == tc.where) {
				ok = true
			}
		}
		if !ok {
			t.Errorf("%q: no %s hit %q at %q in %+v", tc.q, tc.kind, tc.ref, tc.where, hits)
		}
	}
}

// Taking down another cluster's LIF zoned with the same HBA does not touch a
// NetApp LUN: Harvest's fc_lif_labels say which cluster each LIF serves.
// db01's other disk (a PowerMax device Unisphere does not list) has no known
// platform, so every zoned port counts for it: one device either way.
func TestImpactNetAppLIFByCluster(t *testing.T) {
	s := estateWithEverything(t)
	ctx := context.Background()
	devs := func(wwpn string) int {
		im, err := s.Impact(ctx, "arrayport", wwpn)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range append(append([]ImpactVM{}, im.LoseAccess...), im.LoseRedundancy...) {
			if v.Name == "db01" {
				return v.Devices
			}
		}
		return 0
	}
	if n := devs(naLIF); n != 2 {
		t.Errorf("ntap-11's LIF down: db01 has %d devices touched, want 2 (the NetApp LUN and the unknown one)", n)
	}
	if n := devs(naLIF12); n != 1 {
		t.Errorf("ntap-12's LIF down: db01 has %d devices touched, want 1 (not its ntap-11 LUN)", n)
	}
}

// A NetApp volume in the noisy-neighbour list counts the VMs on its LUNs
// (db01's RDM), so the page never shows "–" for a volume VMs use.
func TestONTAPVolumeVMs(t *testing.T) {
	s := estateWithEverything(t)
	got, err := s.ONTAPVolumeVMs(context.Background(), [][2]string{{"ntap-11", "svm_san1/vol_esx_01"}, {"ntap-12", "svm_dr/vol_dst_01"}})
	if err != nil {
		t.Fatal(err)
	}
	if got[[2]string{"ntap-11", "svm_san1/vol_esx_01"}] != 1 || got[[2]string{"ntap-12", "svm_dr/vol_dst_01"}] != 0 {
		t.Errorf("VMs per ONTAP volume %v, want vol_esx_01 1, vol_dst_01 0", got)
	}
}
