package api

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
	"github.com/peleg2312/sanset/internal/topology"
)

const (
	zHBA1 = "20:00:00:25:b5:aa:00:01" // esx-a1, logged in
	zHBA2 = "20:00:00:25:35:aa:00:02" // esx-a1, logged in nowhere
	zHBA3 = "20:00:00:25:b5:aa:00:03" // esx-a2, zoned by alias and by interface
	zFA1  = "50:00:09:73:00:00:00:01" // PowerMax FA-1D:4, logged in
	zFA2  = "50:00:09:73:00:00:00:02" // PowerMax FA-2D:4, logged in nowhere
	zUnk  = "10:00:00:00:c9:99:99:99" // unknown device, in no zone
	zSWWN = "20:00:00:0d:ec:00:00:01"
)

func zonesServer(t *testing.T) *Server {
	t.Helper()
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	zs := func(name string, members []string, refs ...mds.MemberRef) mds.Zone {
		return mds.Zone{VSAN: 10, Zoneset: "ZS_A", Name: name, Members: members, Refs: refs, Unresolved: len(refs)}
	}
	fab := []*mds.Inventory{{Switch: "mds-a1", Fabric: "A", Collected: time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC), ZonesRead: true, SwitchWWN: zSWWN,
		Ports: []mds.Port{{Name: "fc1/1", State: "up", Speed: "32G"}, {Name: "fc1/2", State: "up", Speed: "16G"}, {Name: "fc1/5", State: "up", Speed: "8G"}, {Name: "fc1/9", State: "up", Speed: "32G"}},
		Logins: []mds.Login{
			{Port: "fc1/1", VSAN: 10, FCID: "0x010100", WWPN: zHBA1},
			{Port: "fc1/2", VSAN: 10, FCID: "0x010200", WWPN: zHBA3},
			{Port: "fc1/5", VSAN: 10, FCID: "0x010500", WWPN: zUnk},
			{Port: "fc1/9", VSAN: 10, FCID: "0x010900", WWPN: zFA1},
		},
		Aliases: map[string]string{"esx-a2_hba0": zHBA3, "pmax_fa1": zFA1},
		Zones: []mds.Zone{
			zs("z_good", []string{zHBA1, zFA1}),
			zs("z_alias", []string{zFA1}, mds.MemberRef{Alias: "esx-a2_hba0"}),
			zs("z_multi", []string{zHBA1, zHBA2, zFA1}),
			zs("z_single", []string{zHBA1}),
			zs("z_iface", nil, mds.MemberRef{Port: "fc1/2", SWWN: zSWWN}, mds.MemberRef{Alias: "gone"}),
			zs("z_tgt", []string{zFA1, zFA2}),
		},
	}}
	pm := &unisphere.Inventory{Source: "u1", Arrays: []unisphere.ArrayInventory{{Array: "000120000001",
		Ports: []unisphere.Port{{ID: "FA-1D:4", WWPN: zFA1}, {ID: "FA-2D:4", WWPN: zFA2}}}}}
	p := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), p, ex, topology.Inputs{Fabric: fab, PowerMax: []*unisphere.Inventory{pm}}); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(p); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	return &Server{Snaps: snaps}
}

func TestZonesList(t *testing.T) {
	h := zonesServer(t).Handler()
	var all zonesResp
	if code := get(t, h, "/api/fabric/zones?sort=name&limit=100", &all); code != 200 {
		t.Fatalf("zones: %d", code)
	}
	byName := map[string]topology.ZoneRow{}
	for _, z := range all.Rows {
		byName[z.Name] = z
	}
	tests := []struct {
		zone                                      string
		members, init, targets, loggedIn, unresol int
		flags                                     []string
	}{
		{"z_good", 2, 1, 1, 2, 0, []string{}},
		{"z_alias", 2, 1, 1, 2, 0, []string{}},
		{"z_multi", 3, 2, 1, 2, 0, []string{topology.ZoneMemberOffline, topology.ZoneMultiInitiator}},
		{"z_single", 1, 1, 0, 1, 0, []string{topology.ZoneNoTarget, topology.ZoneSingleMember}},
		{"z_iface", 1, 1, 0, 1, 1, []string{topology.ZoneNoTarget, topology.ZoneUnresolved}},
		{"z_tgt", 2, 0, 2, 1, 0, []string{topology.ZoneMemberOffline, topology.ZoneNoInitiator}},
	}
	for _, tc := range tests {
		t.Run(tc.zone, func(t *testing.T) {
			z, ok := byName[tc.zone]
			if !ok {
				t.Fatalf("missing from %v", all.Rows)
			}
			got := [5]int{z.Members, z.Initiators, z.Targets, z.LoggedIn, z.Unresolved}
			if want := [5]int{tc.members, tc.init, tc.targets, tc.loggedIn, tc.unresol}; got != want {
				t.Errorf("members/init/targets/in/unresolved %v, want %v", got, want)
			}
			if !slices.Equal(z.Flags, tc.flags) {
				t.Errorf("flags %v, want %v", z.Flags, tc.flags)
			}
			if z.Fabric != "A" || z.VSAN != 10 || z.Zoneset != "ZS_A" {
				t.Errorf("row %+v", z)
			}
		})
	}
	if all.Total != 6 || all.Summary.Zones != 6 || all.Summary.Flags[topology.ZoneNoTarget] != 2 || all.Summary.Fabrics["A"] != 6 ||
		len(all.Summary.Zonesets) != 1 || all.Summary.Zonesets[0].Name != "ZS_A" || all.Summary.Zonesets[0].Read == "" || !all.Summary.RefsKnown {
		t.Errorf("summary %+v total %d", all.Summary, all.Total)
	}
	// Default order: most flags first.
	if len(all.Rows) == 0 {
		t.Fatal("no rows")
	}
	var def zonesResp
	get(t, h, "/api/fabric/zones", &def)
	if len(def.Rows[0].Flags) != 2 || len(def.Rows[len(def.Rows)-1].Flags) != 0 {
		t.Errorf("default order %v", def.Rows)
	}
	for _, c := range []struct {
		url   string
		total int
		first string
	}{
		{"/api/fabric/zones?flag=no_target&sort=name", 2, "z_iface"},
		{"/api/fabric/zones?flag=no_target,unresolved", 1, "z_iface"},
		{"/api/fabric/zones?q=esx-a2&sort=name", 2, "z_alias"},          // a member's host name
		{"/api/fabric/zones?q=pmax_fa1&sort=name", 4, "z_alias"},        // a member's device-alias
		{"/api/fabric/zones?fabric=B", 0, ""},                           // no fabric B
		{"/api/fabric/zones?vsan=20", 0, ""},                            // no VSAN 20
		{"/api/fabric/zones?sort=-members&size=1&page=1", 6, "z_multi"}, // page/size paging
		{"/api/fabric/zones?switch=mds-a1&sort=name&offset=1&limit=1", 6, "z_good"},
	} {
		var r zonesResp
		if code := get(t, h, c.url, &r); code != 200 {
			t.Errorf("%s: %d", c.url, code)
			continue
		}
		first := ""
		if len(r.Rows) > 0 {
			first = r.Rows[0].Name
		}
		if r.Total != c.total || first != c.first {
			t.Errorf("%s: total %d first %q, want %d %q", c.url, r.Total, first, c.total, c.first)
		}
	}
	// Chip counts ignore their own filter: with flag=no_target, the fabric still counts its no_target zones only.
	var f zonesResp
	get(t, h, "/api/fabric/zones?flag=no_target", &f)
	if f.Summary.Flags[topology.ZoneNoInitiator] != 1 || f.Summary.Fabrics["A"] != 2 {
		t.Errorf("summary with a flag %+v", f.Summary)
	}
	if code := get(t, h, "/api/fabric/zones?site=nowhere", nil); code != 400 {
		t.Errorf("unknown site: %d", code)
	}
}

func TestZoneDetail(t *testing.T) {
	h := zonesServer(t).Handler()
	var d topology.ZoneDetail
	if code := get(t, h, "/api/fabric/zones/detail?fabric=A&vsan=10&zone=z_iface", &d); code != 200 {
		t.Fatalf("detail: %d", code)
	}
	if len(d.List) != 2 {
		t.Fatalf("members %+v", d.List)
	}
	m := d.List[0]
	if m.Given != "interface" || m.GivenAs != "fc1/2 swwn "+zSWWN || m.WWPN != zHBA3 || m.Alias != "esx-a2_hba0" || m.Host != "esx-a2" || m.Kind != topology.DevHost ||
		len(m.Logins) != 1 || m.Logins[0].Port != "fc1/2" || m.Logins[0].Speed != "16G" {
		t.Errorf("interface member %+v", m)
	}
	if u := d.List[1]; u.Given != "device-alias" || u.GivenAs != "gone" || u.WWPN != "" {
		t.Errorf("unresolved member %+v", u)
	}
	// z_alias shares esx-a2's HBA with z_iface and FA-1D:4 with three others.
	var a topology.ZoneDetail
	get(t, h, "/api/fabric/zones/detail?fabric=A&vsan=10&zone=z_alias", &a)
	if len(a.List) != 2 || a.List[0].Given != "device-alias" || a.List[1].Kind != topology.DevStorage || a.List[1].ArrayPort != "FA-1D:4" || a.List[1].Alias != "pmax_fa1" {
		t.Errorf("alias zone %+v", a.List)
	}
	if a.SharedTotal != 4 || len(a.Shared) != 4 {
		t.Errorf("shared %d %+v", a.SharedTotal, a.Shared)
	}
	var off topology.ZoneDetail
	get(t, h, "/api/fabric/zones/detail?fabric=A&vsan=10&zone=z_multi", &off)
	for _, m := range off.List {
		if m.WWPN == zHBA2 && len(m.Logins) != 0 {
			t.Errorf("offline member has logins %+v", m)
		}
	}
	for url, want := range map[string]int{
		"/api/fabric/zones/detail?fabric=A&vsan=10&zone=nope": 404,
		"/api/fabric/zones/detail?fabric=A&zone=z_good":       400,
	} {
		if code := get(t, h, url, nil); code != want {
			t.Errorf("%s: %d, want %d", url, code, want)
		}
	}
}

func TestEndDevices(t *testing.T) {
	h := zonesServer(t).Handler()
	var all devicesResp
	if code := get(t, h, "/api/fabric/devices", &all); code != 200 {
		t.Fatalf("devices: %d", code)
	}
	if all.Total != 4 || all.Summary.Kinds["host"] != 2 || all.Summary.Kinds["storage"] != 1 || all.Summary.Kinds["unknown"] != 1 ||
		all.Summary.NotZoned != 1 || all.Summary.Fabrics["A"] != 4 || !slices.Equal(all.Summary.Switches, []string{"mds-a1"}) {
		t.Errorf("summary %+v total %d", all.Summary, all.Total)
	}
	// Switch-port order.
	if all.Rows[0].Port != "fc1/1" || all.Rows[0].Host != "esx-a1" || all.Rows[0].VC != "vc-a" || all.Rows[0].Speed != "32G" || all.Rows[0].Zones != 3 {
		t.Errorf("first row %+v", all.Rows[0])
	}
	for _, c := range []struct {
		url   string
		total int
		wwpn  string
	}{
		{"/api/fabric/devices?notzoned=1", 1, zUnk},
		{"/api/fabric/devices?kind=storage", 1, zFA1},
		{"/api/fabric/devices?q=esx-a2_hba0", 1, zHBA3},
		{"/api/fabric/devices?sort=-zones&limit=1", 4, zFA1},
		{"/api/fabric/devices?switch=other", 0, ""},
		{"/api/fabric/devices?fabric=B", 0, ""},
	} {
		var r devicesResp
		get(t, h, c.url, &r)
		w := ""
		if len(r.Rows) > 0 {
			w = r.Rows[0].WWPN
		}
		if r.Total != c.total || w != c.wwpn {
			t.Errorf("%s: total %d first %q, want %d %q", c.url, r.Total, w, c.total, c.wwpn)
		}
	}
	var st devicesResp
	get(t, h, "/api/fabric/devices?kind=storage", &st)
	if d := st.Rows[0]; d.Alias != "pmax_fa1" || d.Array != "000120000001" || d.ArrayPort != "FA-1D:4" || d.FCID != "0x010900" || d.VSAN != 10 {
		t.Errorf("array port %+v", d)
	}
	// Kind counts ignore the kind filter.
	if st.Summary.Kinds["host"] != 2 {
		t.Errorf("kinds with a kind filter %+v", st.Summary.Kinds)
	}
}
