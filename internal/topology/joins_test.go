package topology

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ucs"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// TestSiteJoins builds a topology from inputs shaped as real sites give them
// and the simulator does not: WWPNs as integers and ESXi adapter ids, zone
// members by fcid, by switch port WWN (fwwn), by switch interface and by
// device-alias, a multi-initiator zone with
// a host SANset does not read, an array port cabled into both fabrics and
// one host listed by two vCenters.
func TestSiteJoins(t *testing.T) {
	const (
		hbaA    = "20:00:00:25:b5:0a:00:01" // esx1, fabric A
		hbaB    = "20:00:00:25:b5:0b:00:01" // esx1, fabric B
		fa      = "50:00:09:73:00:00:00:01" // PowerMax FA-1D:4
		fa2     = "50:00:09:73:00:00:00:02" // PowerMax FA-2D:4, zoned by its switch port
		bareMtl = "20:00:00:25:b5:0a:00:99" // a UCS blade that is no ESXi host (bare-metal OpenShift)
		portWWN = "20:09:00:3a:9c:00:00:09" // mds-a fc1/9, where fa2 logs in
		naa     = "naa.60000970000120000001533030303031"
	)
	// esx1's HBAs as pyVmomi integers and as an ESXi adapter id.
	vc1 := []byte(`{"vc":"vc1","esx":{"esx1":{"pwwns":[2305843171164815361, "fc.20000025b50b0000:20000025b50b0001"],"luns":["` + naa + `"],"cluster":"c1"}},
 "vms":{"vm1":{"hostname":"esx1","datastore":"ds1","naas":"not found"}},
 "ds":{"ds1":{"naa":"60000970000120000001533030303031"}}}`)
	// The same host left behind in an old vCenter.
	vc2 := []byte(`{"vc":"vc2","esx":{"esx1":{"pwwns":["20:00:00:25:B5:0A:00:01"]}}}`)
	var ex []*kuparashit.Export
	for _, b := range [][]byte{vc1, vc2} {
		e, err := kuparashit.Parse(b, "")
		if err != nil {
			t.Fatal(err)
		}
		ex = append(ex, e)
	}
	if got := strings.Join(ex[0].ESX["esx1"].PWWNs, ","); got != hbaA+","+hbaB {
		t.Fatalf("esx1 pwwns %s", got)
	}

	fab := []*mds.Inventory{
		{Switch: "mds-a", Fabric: "A", ZonesRead: true,
			Ports: []mds.Port{{Name: "fc1/1", VSAN: 10, State: "up"}, {Name: "fc1/2", VSAN: 10, State: "up"},
				{Name: "fc1/3", VSAN: 10, State: "up"}, {Name: "fc1/9", VSAN: 10, State: "up", PortWWN: portWWN}},
			Logins: []mds.Login{
				{Port: "fc1/1", VSAN: 10, FCID: "0x010001", WWPN: hbaA},
				{Port: "fc1/2", VSAN: 10, FCID: "0x010100", WWPN: fa},
				{Port: "fc1/3", VSAN: 10, FCID: "0x010200", WWPN: bareMtl},
				{Port: "fc1/9", VSAN: 10, FCID: "0x010900", WWPN: fa2},
				// The same FCID in another VSAN must not be picked.
				{Port: "fc1/3", VSAN: 20, FCID: "0x010001", WWPN: "20:00:00:25:b5:0a:00:77"},
			},
			Zones: []mds.Zone{
				// esx1's HBA as a logged-in device-alias (fcid only), the
				// array port, and a bare-metal blade in the same zone.
				{VSAN: 10, Name: "z_cluster", Members: []string{fa, bareMtl}, Unresolved: 2, FCIDs: []string{"0x010001", "0x01ffff"}},
				// The array port zoned by the switch port it is cabled to.
				{VSAN: 10, Name: "z_fwwn", Members: []string{hbaA, portWWN}},
			}},
		{Switch: "mds-b", Fabric: "B", ZonesRead: true, SwitchWWN: "20:00:00:2a:6a:fd:04:b0",
			Aliases: map[string]string{"pmax1_fa1d4": fa},
			Ports:   []mds.Port{{Name: "fc1/1", VSAN: 20, State: "up"}, {Name: "fc1/2", VSAN: 20, State: "up"}},
			Logins: []mds.Login{
				{Port: "fc1/1", VSAN: 20, FCID: "0x020001", WWPN: hbaB},
				{Port: "fc1/2", VSAN: 20, FCID: "0x020100", WWPN: fa}, // cabled into both fabrics
			},
			// esx1's fabric B HBA zoned by the switch port it logs in on
			// ("interface fc1/1 swwn ..."), the array port by its device-alias.
			Zones: []mds.Zone{{VSAN: 20, Name: "z_b", Unresolved: 2, Refs: []mds.MemberRef{
				{Port: "fc1/1", SWWN: "20:00:00:2a:6a:fd:04:b0"}, {Alias: "pmax1_fa1d4"}}}}},
	}
	dom := &ucs.Inventory{Domain: "ucs1", VHBAs: []ucs.VHBA{{WWPN: hbaA, FI: "A"}, {WWPN: hbaB, FI: "B"}, {WWPN: bareMtl, FI: "A", Profile: "ocp-bm-1"}}}
	pm := &unisphere.Inventory{Source: "u4p", Arrays: []unisphere.ArrayInventory{{Array: "000120000001",
		Volumes: []unisphere.Volume{{ID: "00031", NAA: naa, SGs: []string{"SG1"}}},
		Ports:   []unisphere.Port{{ID: "FA-1D:4", WWPN: "5000097300000001"}, {ID: "FA-2D:4", WWPN: "0x5000097300000002"}}}}}

	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{Fabric: fab, UCS: []*ucs.Inventory{dom}, PowerMax: []*unisphere.Inventory{pm}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()

	rows, err := s.VMPath(ctx, "vc1", "vm1")
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]PathRow{}
	for _, r := range rows {
		by[r.WWPN] = r
	}
	a := by[hbaA]
	var tg []string
	for _, x := range a.Targets {
		tg = append(tg, x.WWPN+"="+x.FEPort)
	}
	// fa via the fcid member, fa2 via the fwwn member; not the bare-metal blade.
	if strings.Join(tg, ",") != fa+"=FA-1D:4,"+fa2+"=FA-2D:4" {
		t.Errorf("fabric A targets %v", tg)
	}
	if a.Switch != "mds-a" || a.UCSDomain != "ucs1" || by[hbaB].Switch != "mds-b" {
		t.Errorf("hops %+v / %+v", a, by[hbaB])
	}

	issues, err := s.IssueCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if issues["zone_member_unresolved"] != 1 || issues["hba_not_zoned"] != 0 || issues["hba_not_logged_in"] != 0 {
		t.Errorf("issues %v (only z_cluster's unknown fcid is unresolved)", issues)
	}

	want := map[string]string{
		"wwpn_two_fabrics": fa,   // the array port on both fabrics
		"hba_two_hosts":    hbaA, // esx1 in vc1 and vc2
		"zone_no_target":   "",   // the multi-initiator zone has an array port
		"hba_one_target":   hbaB, // fabric B: fa only (fabric A has fa and fa2)
	}
	for id, obj := range want {
		f, err := s.Findings(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, x := range f {
			got = append(got, x.Object)
		}
		switch {
		case obj == "" && len(got) != 0:
			t.Errorf("%s: %v, want none", id, got)
		case obj != "" && (len(got) != 1 || !strings.Contains(got[0], obj)):
			t.Errorf("%s: %v, want %s", id, got, obj)
		}
	}
}
