package topology

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// Sites come from name patterns and source sites; an array with neither
// gets the site of the hosts that see its devices, and its LUNs follow it.
func TestSites(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	pm := &unisphere.Inventory{Source: "u4p-1", Arrays: []unisphere.ArrayInventory{{Array: "000120000001", Volumes: []unisphere.Volume{
		{ID: "00031", NAA: "naa.60000970000120000001533030303031", SizeBytes: 2 << 40},
		{ID: "000FF", NAA: "naa.6000097000012000000153303030ffff", SizeBytes: 1 << 30}, // no host sees it
	}}}}
	cfg := &config.Config{Sites: []config.Site{{Name: "maof", Match: []string{"VC-A"}}, {Name: "fn"}},
		Sources: []config.Source{{Name: "kup", Site: "fn"}}}
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "topology.db")
	// A PowerFlex system no rule names and no host uses: it has no site.
	pf := &powerflex.Inventory{Name: "pf-lab", System: "pf-lab"}
	if _, err := Build(ctx, path, ex, Inputs{PowerMax: []*unisphere.Inventory{pm}, PowerFlex: []*powerflex.Inventory{pf}, Sites: cfg.SiteRules(), VCSource: "kup"}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := s.SiteOf(ctx, SiteVCenter, "vc-a"); got != "maof" {
		t.Errorf("vc-a at %q, want maof (pattern, any case)", got)
	}
	if got := s.SiteOf(ctx, SiteVCenter, "vc-b"); got != "fn" {
		t.Errorf("vc-b at %q, want fn (its source's site)", got)
	}
	if got := s.SiteOf(ctx, SiteArray, "000120000001"); got != "maof" {
		t.Errorf("array at %q, want maof (from the hosts that see it)", got)
	}
	rows, _, err := s.ListLUNs(ctx, LUNFilter{NAA: "naa.6000097000012000000153303030ffff"}, Page{})
	if err != nil || len(rows) != 1 || rows[0].Site != "maof" {
		t.Errorf("unseen device %+v %v: want its array's site", rows, err)
	}
	vms, total, err := s.ListVMs(ctx, VMFilter{Site: "fn"}, Page{})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vms {
		if v.VC != "vc-b" || v.Site != "fn" {
			t.Errorf("site fn lists %+v", v)
		}
	}
	all, _, _ := s.ListVMs(ctx, VMFilter{}, Page{})
	if total == 0 || total >= len(all) {
		t.Errorf("fn has %d of %d VMs", total, len(all))
	}
	hosts, _, err := s.ListHostsAt(ctx, "", "", "", "maof", Page{})
	if err != nil || len(hosts) == 0 || hosts[0].VC != "vc-a" {
		t.Errorf("maof hosts %+v %v", hosts, err)
	}
	info, err := s.Sites(ctx)
	if err != nil || len(info) < 2 || info[0].Name != "maof" || info[0].Arrays != 1 || info[1].VCenters != 1 {
		t.Errorf("sites %+v %v", info, err)
	}
	// "All sites" is the sum of the sites and the no-site row: the PowerFlex
	// system with no site is counted there, not dropped.
	if last := info[len(info)-1]; last.Name != "" || last.PowerFlex != 1 {
		t.Errorf("no-site row %+v: want the PowerFlex system with no site", last)
	}
	if _, ok := s.HasSite(ctx, "MAOF"); !ok {
		t.Error("site names match in any case")
	}

	// No sites configured: nothing listed, every site empty.
	path2 := filepath.Join(t.TempDir(), "t2.db")
	if _, err := Build(ctx, path2, ex, Inputs{}); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(path2)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if info, err := s2.Sites(ctx); err != nil || info != nil {
		t.Errorf("no sites: %+v %v", info, err)
	}
}

// At full scale, with sites only on vCenters (every array and switch site
// worked out from use), the build stays in budget and site reads are fast.
func TestSitesAtScale(t *testing.T) {
	if testing.Short() {
		t.Skip("scale test")
	}
	ex := synthEstate(14, 2540, 36180, 83330)
	in := Inputs{Fabric: synthFabric(ex), PowerMax: synthPowerMax(ex), ONTAP: synthONTAP()}
	cfg := &config.Config{Sites: []config.Site{{Name: "maof", Match: []string{"vc0[1-7]*", "vc-0[1-7]*"}}, {Name: "fn", Match: []string{"vc-0[89]*", "vc-1*"}}}}
	in.Sites = cfg.SiteRules()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "topology.db")
	st, err := Build(ctx, path, ex, in)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("build with sites %v", st.Duration)
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	t0 := time.Now()
	info, err := s.Sites(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("sites %v: %+v", time.Since(t0), info)
	if len(info) < 2 || info[0].VMs == 0 || info[1].VMs == 0 || info[0].Arrays == 0 || info[0].Switches == 0 {
		t.Errorf("sites %+v", info)
	}
	t0 = time.Now()
	_, total, err := s.ListVMs(ctx, VMFilter{Site: "maof"}, Page{Limit: 50})
	if err != nil || total == 0 {
		t.Fatal(total, err)
	}
	if d := time.Since(t0); d > 300*time.Millisecond {
		t.Errorf("VM page at one site took %v", d)
	}
	t0 = time.Now()
	_, total, err = s.ListLUNs(ctx, LUNFilter{Site: "maof"}, Page{Limit: 50})
	if err != nil || total == 0 {
		t.Fatal(total, err)
	}
	if d := time.Since(t0); d > 300*time.Millisecond {
		t.Errorf("LUN page at one site took %v", d)
	}
}

// Each site has its own fabrics A and B: fabric B's zones read at one site
// do not make an HBA on the other site's fabric B (whose zone-reading switch
// is down or not set) show as "no zone"; it stays "zones not read".
func TestSiteFabricZonesRead(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	zone := mds.Zone{VSAN: 10, Zoneset: "ZS_A", Name: "esx-a1_hba0__fa1", Members: []string{hba1, target}}
	fab := []*mds.Inventory{
		{Switch: "mds-a1", Fabric: "A", ZonesRead: true,
			Logins: []mds.Login{{Port: "fc1/1", VSAN: 10, WWPN: hba1}, {Port: "fc1/2", VSAN: 10, WWPN: target}}, Zones: []mds.Zone{zone}},
		// fn's fabric B: hba2 logs in, zones not read.
		{Switch: "mds-b1", Fabric: "B", Logins: []mds.Login{{Port: "fc2/1", VSAN: 20, WWPN: hba2}}},
		// maof's fabric B reads its zones (none for hba2).
		{Switch: "mds-b9", Fabric: "B", ZonesRead: true},
	}
	cfg := &config.Config{Sites: []config.Site{{Name: "maof", Match: []string{"vc-a", "mds-a1", "mds-b9"}}, {Name: "fn", Match: []string{"vc-b", "mds-b1"}}}}
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(ctx, path, ex, Inputs{Fabric: fab, Sites: cfg.SiteRules()}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rows, err := s.VMPath(ctx, "vc-a", "app01")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		switch r.WWPN {
		case hba1:
			if !r.ZonesRead || len(r.Targets) != 1 {
				t.Errorf("maof/A hop %+v: want zones read and one target", r)
			}
			if r.FabricSite != "maof" { // zone links carry it (fsite): each site has its own fabric A
				t.Errorf("maof/A hop FabricSite %q, want maof", r.FabricSite)
			}
		case hba2:
			if r.Switch != "mds-b1" || r.ZonesRead {
				t.Errorf("fn/B hop %+v: zones of fn's fabric B were not read", r)
			}
			if r.FabricSite != "fn" {
				t.Errorf("fn/B hop FabricSite %q, want fn", r.FabricSite)
			}
		}
	}
	if n, _ := s.IssueCounts(ctx); n["hba_not_zoned"] != 0 {
		t.Errorf("hba_not_zoned %d, want 0 (fn/B zones not read)", n["hba_not_zoned"])
	}
	// Taking down a fabric A switch: the lanes on fn's unread fabric B are
	// not judged for zoning, so they count as unknown.
	im, err := s.Impact(ctx, "switch", "mds-a1")
	if err != nil || im.Unknown == 0 || im.UnknownWhy != "zoning" {
		t.Errorf("impact of mds-a1: unknown %d %q %v, want fn/B lanes unknown", im.Unknown, im.UnknownWhy, err)
	}
}
