package topology

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/sources/ucs"
)

const (
	hba1   = "20:00:00:25:b5:aa:00:01" // esx-a1
	hba2   = "20:00:00:25:35:aa:00:02" // esx-a1
	target = "50:00:09:73:00:00:00:01" // array FA port
)

func TestFabricJoin(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	zone := mds.Zone{VSAN: 10, Zoneset: "ZS_A", Name: "esx-a1_hba0__fa1", Members: []string{hba1, target}}
	fab := []*mds.Inventory{
		{Switch: "mds-a1", Fabric: "A", ZonesRead: true,
			Ports:  []mds.Port{{Name: "fc1/1", VSAN: 10, State: "up"}, {Name: "fc1/2", VSAN: 10, State: "up"}},
			Logins: []mds.Login{{Port: "fc1/1", VSAN: 10, WWPN: hba1}, {Port: "fc1/2", VSAN: 10, WWPN: target}},
			Zones:  []mds.Zone{zone}},
		// A second switch of fabric A reports the same zoneset: stored once.
		{Switch: "mds-a2", Fabric: "A", ZonesRead: true, Zones: []mds.Zone{zone}},
		{Switch: "mds-b1", Fabric: "B", Logins: []mds.Login{{Port: "fc2/1", VSAN: 20, WWPN: hba2}}},
		// Fabric C reads zones but has no zone for hba3, so it is flagged.
		{Switch: "mds-c1", Fabric: "C", ZonesRead: true, Logins: []mds.Login{{Port: "fc1/1", VSAN: 30, WWPN: "20:00:00:25:b5:aa:00:03"}}},
	}
	dom := &ucs.Inventory{Domain: "ucs-dc1", VHBAs: []ucs.VHBA{{WWPN: hba1, FI: "A", Profile: "esx-a1"}, {WWPN: hba2, FI: "B", Profile: "esx-a1"}},
		Uplinks: []ucs.Uplink{{FI: "A", Port: "1/1", State: "up"}, {FI: "B", Port: "1/1", State: "down"}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	st, err := Build(context.Background(), path, ex, Inputs{Fabric: fab, UCS: []*ucs.Inventory{dom}})
	if err != nil {
		t.Fatal(err)
	}
	if st.Switches != 4 || st.Logins != 4 || st.Zones != 1 {
		t.Errorf("stats %+v", st)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rows, err := s.VMPath(context.Background(), "vc-a", "app01")
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows %v %v", rows, err)
	}
	by := map[string]PathRow{}
	for _, r := range rows {
		by[r.WWPN] = r
	}
	a := by[hba1]
	if a.Fabric != "A" || a.Switch != "mds-a1" || a.SwitchPort != "fc1/1" || a.VSAN != 10 || a.UCSDomain != "ucs-dc1" || a.FISide != "A" {
		t.Errorf("fabric A hop %+v", a)
	}
	if len(a.Targets) != 1 || a.Targets[0].WWPN != target || a.Targets[0].SwitchPort != "fc1/2" || a.Targets[0].Zone != zone.Name {
		t.Errorf("targets %+v", a.Targets)
	}
	b := by[hba2]
	if !a.ZonesRead || b.ZonesRead {
		t.Errorf("zones read: A %v, B %v (no fabric B switch read zones)", a.ZonesRead, b.ZonesRead)
	}
	if b.Fabric != "B" || b.SwitchPort != "fc2/1" || len(b.Targets) != 0 {
		t.Errorf("fabric B hop %+v", b)
	}
	issues, _ := s.IssueCounts(context.Background())
	if issues["hba_not_zoned"] != 1 { // esx-a2's HBA on fabric C; hba2 is unknown because fabric B zones were not read
		t.Errorf("hba_not_zoned %d", issues["hba_not_zoned"])
	}
	if issues["hba_not_logged_in"] != 1 { // the vc-b host
		t.Errorf("hba_not_logged_in %d (%v)", issues["hba_not_logged_in"], issues)
	}

	// Fabric pages and impact.
	sw, err := s.Switches(context.Background())
	if err != nil || len(sw) != 4 || sw[0].Name != "mds-a1" || sw[0].HostHBAs != 1 || sw[0].Ports != 2 {
		t.Fatalf("switches %+v %v", sw, err)
	}
	pg, err := s.SwitchPage(context.Background(), "mds-a1")
	if err != nil || len(pg.PortList) != 2 || pg.PortList[0].Logins[0].Host != "esx-a1" || pg.PortList[1].Logins[0].Host != "" {
		t.Fatalf("switch page %+v %v", pg, err)
	}
	// The switch page's Connected tab: hba1 is a UCS vHBA behind FI-A.
	if l := pg.PortList[0].Logins[0]; l.ViaFI != "ucs-dc1/A" || l.FI != "" {
		t.Errorf("hba1 login FI %q via %q, want via ucs-dc1/A", l.FI, l.ViaFI)
	}
	// app01 runs on esx-a1 with one HBA on fabric A, one on B: losing switch
	// mds-a1 costs redundancy, losing both fabrics' switches would cost access.
	im, err := s.Impact(context.Background(), "switch", "mds-a1")
	if err != nil {
		t.Fatal(err)
	}
	names := func(vs []ImpactVM) (out []string) {
		for _, v := range vs {
			out = append(out, v.VC+"/"+v.Name)
		}
		return
	}
	if len(im.LoseAccess) != 0 || !contains(names(im.LoseRedundancy), "vc-a/app01") {
		t.Errorf("switch impact: access %v redundancy %v", names(im.LoseAccess), names(im.LoseRedundancy))
	}
	im, _ = s.Impact(context.Background(), "port", "mds-a1/fc1/1")
	if len(im.LoseRedundancy) == 0 {
		t.Error("port impact empty")
	}
	im, _ = s.Impact(context.Background(), "host", "vc-a/esx-a1")
	if !contains(names(im.LoseAccess), "vc-a/app01") {
		t.Errorf("host impact %v", names(im.LoseAccess))
	}
	im, _ = s.Impact(context.Background(), "fi", "ucs-dc1/B")
	if !contains(names(im.LoseRedundancy), "vc-a/app01") || len(im.LoseAccess) != 0 {
		t.Errorf("FI-B impact: access %v redundancy %v", names(im.LoseAccess), names(im.LoseRedundancy))
	}
	fis, err := s.FIs(context.Background())
	if err != nil || len(fis) != 2 || fis[1].Side != "B" || fis[1].UplinksUp != 0 || fis[0].ESXiHBAs != 1 {
		t.Errorf("fis %+v %v", fis, err)
	}
	if _, err := s.Impact(context.Background(), "rack", "x"); err == nil {
		t.Error("unknown kind accepted")
	}
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func TestPortLess(t *testing.T) {
	if !portLess("fc1/2", "fc1/10") || portLess("fc1/10", "fc1/2") || !portLess("fc1/48", "fc2/1") {
		t.Error("port order")
	}
}

// A VM whose HBA on fabric B is not logged in reaches its disks through fabric
// A only: the list, the problems filter and the VM page must all say so.
func TestSingleFabricVM(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	build := func(bLogins []mds.Login) *Snapshot {
		fab := []*mds.Inventory{
			{Switch: "mds-a1", Fabric: "A", Logins: []mds.Login{{Port: "fc1/1", VSAN: 10, WWPN: hba1}}},
			{Switch: "mds-b1", Fabric: "B", Logins: bLogins},
		}
		path := filepath.Join(t.TempDir(), "topology.db")
		if _, err := Build(context.Background(), path, ex, Inputs{Fabric: fab}); err != nil {
			t.Fatal(err)
		}
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	ctx := context.Background()
	app01 := func(s *Snapshot, f VMFilter) *VMRow {
		f.Q = "app01"
		rows, _, err := s.ListVMs(ctx, f, Page{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		for i := range rows {
			if rows[i].Name == "app01" {
				return &rows[i]
			}
		}
		return nil
	}

	dual := build([]mds.Login{{Port: "fc2/1", VSAN: 20, WWPN: hba2}})
	if r := app01(dual, VMFilter{}); r == nil || r.Fabrics != 2 {
		t.Fatalf("dual: %+v", r)
	}
	if app01(dual, VMFilter{Problems: true}) != nil {
		t.Error("dual-fabric VM listed as a problem")
	}

	single := build(nil)
	if r := app01(single, VMFilter{}); r == nil || r.Fabrics != 1 {
		t.Fatalf("single: %+v", r)
	}
	if app01(single, VMFilter{Problems: true}) == nil {
		t.Error("single-fabric VM missing from the problems filter")
	}
	d, err := single.VM(ctx, "vc-a", "app01")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, i := range d.Issues {
		found = found || i.Kind == "single_fabric"
	}
	if !found {
		t.Errorf("VM page issues %+v", d.Issues)
	}
	rc, err := single.Reclaim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rc.Risks {
		if r.Kind == "single_fabric" && r.Count == 0 {
			t.Error("reclaim risk missed it")
		}
	}
}

// The switch page names what each login is: a UCS FI NPV uplink, a NetApp FC
// LIF (cluster and svm/lif), for the Connected tab.
func TestSwitchPageLoginKinds(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	const fiUp, lif = "20:41:00:de:fb:00:00:01", "20:03:00:a0:98:6e:00:42"
	fab := []*mds.Inventory{{Switch: "mds-a1", Fabric: "A",
		Ports:  []mds.Port{{Name: "fc1/1", VSAN: 10, State: "up"}, {Name: "fc1/2", VSAN: 10, State: "up"}},
		Logins: []mds.Login{{Port: "fc1/1", VSAN: 10, WWPN: fiUp}, {Port: "fc1/2", VSAN: 10, WWPN: lif}}}}
	dom := &ucs.Inventory{Domain: "ucs-dc1", Uplinks: []ucs.Uplink{{FI: "A", Port: "1/1", State: "up", WWPN: fiUp}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	na := &ontap.Inventory{LIFs: []ontap.LIF{{Cluster: "ntap-01", SVM: "svm1", Name: "lif2", WWPN: lif}}}
	if _, err := Build(context.Background(), path, ex, Inputs{Fabric: fab, UCS: []*ucs.Inventory{dom}, ONTAP: na}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	pg, err := s.SwitchPage(context.Background(), "mds-a1")
	if err != nil || len(pg.PortList) != 2 {
		t.Fatalf("switch page %+v %v", pg, err)
	}
	if l := pg.PortList[0].Logins[0]; l.FI != "ucs-dc1/A" {
		t.Errorf("FI uplink login %+v", l)
	}
	if l := pg.PortList[1].Logins[0]; l.Array != "ntap-01" || l.ArrayPort != "svm1/lif2" {
		t.Errorf("NetApp LIF login %+v", l)
	}
	ports, err := s.FabricPorts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ports {
		if p.Port == "fc1/2" && (p.Array != "ntap-01" || p.ArrayPort != "svm1/lif2") {
			t.Errorf("fabric port %+v", p)
		}
	}
}

// A port-channel bundles ports: it is listed on the switch page, but it is
// not one more port in the switch's port and ports-up counts.
func TestSwitchPortCountSkipsPortChannel(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	fab := []*mds.Inventory{{Switch: "mds-a1", Fabric: "A", Ports: []mds.Port{
		{Name: "fc1/1", VSAN: 10, State: "up"}, {Name: "fc1/2", VSAN: 10, State: "down"},
		{Name: "port-channel1", VSAN: 1, State: "up", Mode: "TE"}}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{Fabric: fab}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sws, err := s.Switches(context.Background())
	if err != nil || len(sws) != 1 {
		t.Fatalf("switches %+v %v", sws, err)
	}
	if sws[0].Ports != 2 || sws[0].PortsUp != 1 {
		t.Errorf("ports %d up %d, want 2 and 1", sws[0].Ports, sws[0].PortsUp)
	}
}
