package topology

import (
	"context"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// impactEstate: esx1 has one HBA per fabric, both on edge switches (mds-a2,
// mds-b2); its array ports sit on the core switches mds-a1 and mds-b1, behind
// an ISL. vm-pm is on a PowerMax device, vm-na on a NetApp LUN. esx2 has an
// HBA on fabric A only and runs vm-pf, whose datastore is on PowerFlex (IP).
func impactEstate(t *testing.T) *Snapshot { t.Helper(); return impactEstateWith(t, nil) }

// impactEstateWith lets a test change the switches before the build.
func impactEstateWith(t *testing.T, edit func([]*mds.Inventory) []*mds.Inventory) *Snapshot {
	t.Helper()
	return impactEstateMask(t, edit, nil)
}

// impactEstateMask also gives the array masking views (nil: not read).
func impactEstateMask(t *testing.T, edit func([]*mds.Inventory) []*mds.Inventory, mask *unisphere.Masking) *Snapshot {
	t.Helper()
	const (
		arr   = "000120000001"
		pmDev = "naa.60000970000120000001533030303031"
		naDev = "naa.600a098038303053453f463045727a41"
		pfDev = "eui.7b2f7c3a3fa1e00f4a1b3c2d00000006"
		h1a   = "20:00:00:25:b5:0a:00:01"
		h1b   = "20:00:00:25:b5:0b:00:01"
		h2a   = "20:00:00:25:b5:0a:00:02"
		h2b   = "20:00:00:25:b5:0b:00:02" // logged in nowhere
		tA1   = "50:00:09:73:00:00:00:00" // FA-1D:4
		tA2   = "50:00:09:73:00:00:01:00" // FA-2D:4
		tB1   = "50:00:09:73:00:00:00:01" // FA-1D:5
		tB2   = "50:00:09:73:00:00:01:01" // FA-2D:5
		nA    = "20:01:00:a0:98:5a:00:40" // NetApp LIF, fabric A
		nB    = "20:01:00:a0:98:5a:10:40" // NetApp LIF, fabric B
	)
	ex := []*kuparashit.Export{{VC: "vc-x",
		ESX: map[string]kuparashit.Host{
			"esx1": {PWWNs: []string{h1a, h1b}, LUNs: []string{pmDev, naDev}, Cluster: "CL1"},
			"esx2": {PWWNs: []string{h2a, h2b}, LUNs: []string{pfDev}, Cluster: "CL2"},
		},
		DS: map[string]kuparashit.Datastore{"ds-pm": {NAA: pmDev}, "ds-na": {NAA: naDev}, "ds-pf": {NAA: pfDev}},
		VMs: map[string]kuparashit.VM{
			"vm-pm": {Hostname: "esx1", Datastore: "ds-pm"},
			"vm-na": {Hostname: "esx1", Datastore: "ds-na"},
			"vm-pf": {Hostname: "esx2", Datastore: "ds-pf"},
		}}}
	login := func(port, w string) mds.Login { return mds.Login{Port: port, VSAN: 10, WWPN: w} }
	zone := func(name string, m ...string) mds.Zone { return mds.Zone{VSAN: 10, Name: name, Members: m} }
	zA := []mds.Zone{zone("z1a", h1a, tA1, tA2), zone("z1a_na", h1a, nA)}
	zB := []mds.Zone{zone("z1b", h1b, tB1, tB2), zone("z1b_na", h1b, nB)}
	fab := []*mds.Inventory{
		{Switch: "mds-a1", Fabric: "A", ZonesRead: true, Zones: zA,
			Logins: []mds.Login{login("fc9/1", tA1), login("fc9/2", tA2), login("fc9/3", nA), login("fc1/1", h2a)}},
		{Switch: "mds-a2", Fabric: "A", ZonesRead: true, Zones: zA, Logins: []mds.Login{login("fc1/1", h1a)}},
		{Switch: "mds-b1", Fabric: "B", ZonesRead: true, Zones: zB,
			Logins: []mds.Login{login("fc9/1", tB1), login("fc9/2", tB2), login("fc9/3", nB)}},
		{Switch: "mds-b2", Fabric: "B", ZonesRead: true, Zones: zB, Logins: []mds.Login{login("fc1/1", h1b)}},
	}
	if edit != nil {
		fab = edit(fab)
	}
	pm := &unisphere.Inventory{Source: "u4p", Arrays: []unisphere.ArrayInventory{{Array: arr,
		Volumes: []unisphere.Volume{{ID: "00001", NAA: pmDev, SGs: []string{"SG1"}}},
		Ports:   []unisphere.Port{{ID: "FA-1D:4", WWPN: tA1}, {ID: "FA-2D:4", WWPN: tA2}, {ID: "FA-1D:5", WWPN: tB1}, {ID: "FA-2D:5", WWPN: tB2}},
		Masking: mask}}}
	pf := &powerflex.Inventory{Name: "pf", SystemID: "7b2f7c3a3fa1e00f", System: "pf",
		Volumes: []powerflex.Volume{{ID: "4a1b3c2d00000006", Name: "v6", SDCs: []string{"s1"}}},
		SDCs:    []powerflex.SDC{{ID: "s1", Name: "esx2", OS: "Esx"}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{Fabric: fab, PowerMax: []*unisphere.Inventory{pm}, PowerFlex: []*powerflex.Inventory{pf}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestImpactBothSides(t *testing.T) {
	s := impactEstate(t)
	ctx := context.Background()
	names := func(vs []ImpactVM) []string {
		out := []string{}
		for _, v := range vs {
			out = append(out, v.Name)
		}
		sort.Strings(out)
		return out
	}
	for _, tc := range []struct {
		name       string
		els        []Element
		access, ok []string // lose access, lose redundancy
	}{
		{"array-side switch port", []Element{{"port", "mds-a1/fc9/1"}}, nil, []string{"vm-pm"}},
		{"core switch behind an ISL", []Element{{"switch", "mds-a1"}}, nil, []string{"vm-na", "vm-pm"}},
		{"both core switches", []Element{{"switch", "mds-a1"}, {"switch", "mds-b1"}}, []string{"vm-na", "vm-pm"}, nil},
		{"edge switch", []Element{{"switch", "mds-a2"}}, nil, []string{"vm-na", "vm-pm"}},
		{"fabric A", []Element{{"fabric", "A"}}, nil, []string{"vm-na", "vm-pm"}},
		{"array port", []Element{{"arrayport", "000120000001/FA-1D:4"}}, nil, []string{"vm-pm"}},
		{"array port by WWPN", []Element{{"arrayport", "50:00:09:73:00:00:01:00"}}, nil, []string{"vm-pm"}},
		{"NetApp LIF", []Element{{"arrayport", "20:01:00:a0:98:5a:00:40"}}, nil, []string{"vm-na"}},
		{"director", []Element{{"director", "000120000001/1D"}}, nil, []string{"vm-pm"}},
		{"both directors", []Element{{"director", "000120000001/FA-1D"}, {"director", "000120000001/2d"}}, []string{"vm-pm"}, nil},
		{"whole array", []Element{{"array", "000120000001"}}, []string{"vm-pm"}, nil},
		{"PowerFlex host", []Element{{"host", "vc-x/esx2"}}, []string{"vm-pf"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			im, err := s.ImpactMany(ctx, tc.els)
			if err != nil {
				t.Fatal(err)
			}
			if a, r := names(im.LoseAccess), names(im.LoseRedundancy); !same(a, tc.access) || !same(r, tc.ok) {
				t.Errorf("access %v redundancy %v, want %v %v", a, r, tc.access, tc.ok)
			}
			if im.Lanes == 0 {
				t.Error("no lanes")
			}
		})
	}
	for _, e := range []Element{{"switch", "mds-zz"}, {"port", "mds-a1/fc9/48"}, {"fabric", "C"}, {"host", "vc-x/esx9"},
		{"arrayport", "000120000001/FA-9H:1"}, {"arrayport", "20:00:00:25:b5:0a:00:01"}, {"director", "000120000009/1D"}, {"array", "000120000009"}} {
		if _, err := s.ImpactMany(ctx, []Element{e}); !IsUnknown(err) {
			t.Errorf("%v: %v, want unknown", e, err)
		}
	}
	for _, e := range []Element{{"port", "mds-a1"}, {"director", "1D"}, {"rack", "x"}} {
		if _, err := s.ImpactMany(ctx, []Element{e}); !IsBadElement(err) {
			t.Errorf("%v: %v, want a bad element", e, err)
		}
	}
}

// PowerFlex is storage over IP: one path row with no WWPN, no fabric count,
// no single-fabric issue, untouched by switch and fabric impact.
func TestPowerFlexPathIsIP(t *testing.T) {
	s := impactEstate(t)
	ctx := context.Background()
	rows, err := s.VMPath(ctx, "vc-x", "vm-pf")
	if err != nil || len(rows) != 1 || rows[0].WWPN != "" || rows[0].Platform != "powerflex" {
		t.Fatalf("path %+v %v", rows, err)
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM vm_paths p JOIN vms v ON v.id = p.vm_id WHERE v.name = 'vm-pf' AND p.wwpn != ''`).Scan(&n); err != nil || n != 0 {
		t.Errorf("PowerFlex lanes on FC HBAs: %d %v", n, err)
	}
	d, err := s.VM(ctx, "vc-x", "vm-pf")
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range d.Issues {
		if i.Kind == "single_fabric" {
			t.Errorf("PowerFlex VM flagged single-fabric: %+v", i)
		}
	}
	for _, e := range []Element{{"switch", "mds-a1"}, {"fabric", "A"}} {
		im, err := s.Impact(ctx, e.Kind, e.Value)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range append(im.LoseAccess, im.LoseRedundancy...) {
			if v.Name == "vm-pf" {
				t.Errorf("%v lists the PowerFlex VM", e)
			}
		}
	}
}

func same(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// A core switch that only carries ISLs: no lane has an end on it, so the
// answer counts no VM, but it says so and how many HBAs cross some ISL.
func TestImpactTransit(t *testing.T) {
	isl := func(name string) mds.Port { return mds.Port{Name: name, State: "up", Mode: "TE"} }
	s := impactEstateWith(t, func(f []*mds.Inventory) []*mds.Inventory {
		f[0].Ports = []mds.Port{isl("port-channel1"), {Name: "fc9/1", State: "up", Mode: "F"}}
		f[1].Ports = []mds.Port{isl("port-channel1")}
		// Port-channel1's two members show as TE ports too: counted once, with their port-channel.
		return append(f, &mds.Inventory{Switch: "mds-a3", Fabric: "A", Ports: []mds.Port{isl("port-channel1"), isl("port-channel2"), isl("fc2/1"), isl("fc2/2"), {Name: "fc1/1", State: "down", Mode: "F"}},
			PortChannels: []mds.PortChannel{{Name: "port-channel1", Members: []mds.PCMember{{Port: "fc2/2", State: "up"}, {Port: "fc2/1", State: "up"}}}}})
	})
	ctx := context.Background()
	pg, err := s.SwitchPage(ctx, "mds-a3")
	if err != nil || !pg.PortChannelsKnown || len(pg.PortChannels) != 1 || len(pg.PortChannels[0].Members) != 2 ||
		pg.PortChannels[0].Members[0].Port != "fc2/1" || pg.PortChannels[0].Members[0].State != "up" || pg.PortChannels[0].State != "up" {
		t.Fatalf("switch page port-channels %+v %v", pg, err)
	}
	im, err := s.Impact(ctx, "switch", "mds-a3")
	if err != nil {
		t.Fatal(err)
	}
	if len(im.LoseAccess)+len(im.LoseRedundancy) != 0 || im.Transit == nil || im.Transit.ISLPorts != 2 || im.Transit.Crossing != 1 ||
		!strings.Contains(im.Transit.Note, "not counted") {
		t.Fatalf("core switch: %+v %+v", im, im.Transit)
	}
	// An edge switch with an ISL whose own HBA is the only one crossing: every
	// lane has an end on it, nothing can pass through unseen.
	im, _ = s.Impact(ctx, "switch", "mds-a2")
	if len(im.LoseRedundancy) != 2 || im.Transit != nil {
		t.Errorf("edge switch: %+v %+v", im, im.Transit)
	}
	// An ISL port alone; an F port and a whole fabric are not transit.
	if im, _ = s.Impact(ctx, "port", "mds-a1/port-channel1"); im.Transit == nil || im.Transit.Switches[0] != "mds-a1/port-channel1" {
		t.Errorf("ISL port: %+v", im.Transit)
	}
	for _, e := range []Element{{"port", "mds-a1/fc9/1"}, {"fabric", "A"}, {"switch", "mds-b1"}} {
		if im, err := s.ImpactMany(ctx, []Element{e}); err != nil || im.Transit != nil {
			t.Errorf("%v: transit %+v %v", e, im.Transit, err)
		}
	}
}

// With the ISL map read on every fabric A switch, transit is followed: a1 and
// a2 meet only through the core a3, so taking a3 down cuts the one HBA that
// crosses; a direct a1-a2 ISL as well leaves a route and nothing is cut.
func TestImpactTransitISLMap(t *testing.T) {
	isl := func(name string) mds.Port { return mds.Port{Name: name, State: "up", Mode: "TE"} }
	for _, direct := range []bool{false, true} {
		s := impactEstateWith(t, func(f []*mds.Inventory) []*mds.Inventory {
			f[0].Ports = []mds.Port{isl("port-channel1"), {Name: "fc9/1", State: "up", Mode: "F"}}
			f[1].Ports = []mds.Port{isl("port-channel1")}
			f[0].ISLs = []mds.ISLPeer{{Port: "port-channel1", PeerName: "mds-a3", PeerPort: "port-channel1"}}
			f[1].ISLs = []mds.ISLPeer{{Port: "port-channel1", PeerName: "mds-a3", PeerPort: "port-channel2"}}
			if direct {
				f[0].Ports = append(f[0].Ports, isl("port-channel9"))
				f[1].Ports = append(f[1].Ports, isl("port-channel9"))
				f[0].ISLs = append(f[0].ISLs, mds.ISLPeer{Port: "port-channel9", PeerName: f[1].Switch, PeerPort: "port-channel9"})
			}
			for _, x := range f {
				x.ISLsRead = true
			}
			return append(f, &mds.Inventory{Switch: "mds-a3", Fabric: "A", ISLsRead: true, Ports: []mds.Port{isl("port-channel1"), isl("port-channel2")},
				ISLs: []mds.ISLPeer{{Port: "port-channel1", PeerName: "mds-a1", PeerPort: "port-channel1"}, {Port: "port-channel2", PeerName: "mds-a2", PeerPort: "port-channel1"}}})
		})
		im, err := s.Impact(context.Background(), "switch", "mds-a3")
		if err != nil {
			t.Fatal(err)
		}
		want := 1
		if direct {
			want = 0
		}
		if im.Transit == nil || !im.Transit.Checked || im.Transit.Cut != want {
			t.Errorf("direct=%v: transit %+v, want checked with %d cut", direct, im.Transit, want)
		}
	}
}

// An array port logged in to no switch carries no I/O: it is not the lane
// that survives. With FA-2D:4 logged out, FA-1D:4 is esx1's last array port
// on fabric A, so fabric B plus FA-1D:4 takes vm-pm's disk away.
func TestImpactLoggedOutArrayPort(t *testing.T) {
	s := impactEstateWith(t, func(f []*mds.Inventory) []*mds.Inventory {
		var keep []mds.Login
		for _, l := range f[0].Logins {
			if l.WWPN != "50:00:09:73:00:00:01:00" { // FA-2D:4
				keep = append(keep, l)
			}
		}
		f[0].Logins = keep
		return f
	})
	ctx := context.Background()
	for _, tc := range []struct {
		name         string
		els          []Element
		access, weak int
	}{
		{"fabric B and the last fabric-A array port", []Element{{"fabric", "B"}, {"arrayport", "000120000001/FA-1D:4"}}, 1, 1},
		{"the last fabric-A array port alone", []Element{{"arrayport", "000120000001/FA-1D:4"}}, 0, 1},
		// The logged-out port itself: its lane was dead already, nothing changes.
		{"the logged-out port", []Element{{"arrayport", "000120000001/FA-2D:4"}}, 0, 0},
	} {
		im, err := s.ImpactMany(ctx, tc.els)
		if err != nil {
			t.Fatal(err)
		}
		if len(im.LoseAccess) != tc.access || len(im.LoseRedundancy) != tc.weak {
			t.Errorf("%s: access %+v redundancy %+v, want %d %d", tc.name, im.LoseAccess, im.LoseRedundancy, tc.access, tc.weak)
		}
	}
}

// A fabric whose zoneset was not read: a switch or port that only the array
// side of a lane logs in to cannot be judged, so the answer must say so
// instead of "no VM has a path through it".
func TestImpactSwitchUnreadZoning(t *testing.T) {
	s := impactEstateWith(t, func(f []*mds.Inventory) []*mds.Inventory {
		for _, inv := range f {
			if inv.Fabric == "A" {
				inv.Zones, inv.ZonesRead = nil, false
			}
		}
		return f
	})
	ctx := context.Background()
	for _, e := range []Element{{"switch", "mds-a1"}, {"port", "mds-a1/fc9/1"}} {
		im, err := s.ImpactMany(ctx, []Element{e})
		if err != nil {
			t.Fatal(err)
		}
		if im.Unknown == 0 || im.UnknownWhy != "zoning" {
			t.Errorf("%v: unknown %d %q, want lanes not judged for zoning", e, im.Unknown, im.UnknownWhy)
		}
	}
	// The whole fabric down needs no zoning: every HBA on it is cut.
	if im, err := s.ImpactMany(ctx, []Element{{"fabric", "A"}}); err != nil || im.Unknown != 0 {
		t.Errorf("fabric A: unknown %d %v", im.Unknown, err)
	}
}

// TestImpactPortGroup: esx1 is zoned to four array ports (two per fabric),
// but the masking view of its device's storage group uses a port group with
// only FA-1D:4 and FA-1D:5. Taking those two down cuts every path. Without
// masking data the same window shows fewer paths, and says it judged by
// zoning alone.
func TestImpactPortGroup(t *testing.T) {
	const arr = "000120000001"
	els := []Element{{"arrayport", arr + "/FA-1D:4"}, {"arrayport", arr + "/FA-1D:5"}}
	narrow := &unisphere.Masking{
		Views:      []unisphere.MaskingView{{ID: "MV_esx1", SG: "SG1", PG: "PG_2", IG: "IH_esx1"}, {ID: "MV_other", SG: "SG1", PG: "PG_4", IG: "IH_other"}},
		PortGroups: []unisphere.PortGroup{{ID: "PG_2", Ports: []string{"FA-1D:4", "1D:5"}}, {ID: "PG_4", Ports: []string{"FA-1D:4", "FA-2D:4", "FA-1D:5", "FA-2D:5"}}},
		Initiators: []unisphere.InitiatorGroup{{ID: "IH_esx1", WWPNs: []string{"20:00:00:25:b5:0a:00:01", "20:00:00:25:B5:0B:00:01"}}, {ID: "IH_other", WWPNs: []string{"20:00:00:25:b5:0a:00:99"}}},
	}
	wide := &unisphere.Masking{
		Views:      []unisphere.MaskingView{{ID: "MV_esx1", SG: "SG1", PG: "PG_4", IG: "IH_esx1"}},
		PortGroups: narrow.PortGroups[1:],
	}
	noView := &unisphere.Masking{Views: []unisphere.MaskingView{{ID: "MV_x", SG: "SG_OTHER", PG: "PG_4"}}, PortGroups: narrow.PortGroups[1:]}
	for _, tc := range []struct {
		name       string
		mask       *unisphere.Masking
		lost, weak int
		byZoning   bool
	}{
		{"narrow port group", narrow, 1, 0, false},
		{"port group as wide as zoning", wide, 0, 1, false},
		{"no masking data", nil, 0, 1, true},
		{"masking read, device in no view", noView, 0, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := impactEstateMask(t, nil, tc.mask)
			im, err := s.ImpactMany(context.Background(), els)
			if err != nil {
				t.Fatal(err)
			}
			if len(im.LoseAccess) != tc.lost || len(im.LoseRedundancy) != tc.weak {
				t.Fatalf("lose access %+v, fewer paths %+v", im.LoseAccess, im.LoseRedundancy)
			}
			if tc.lost > 0 && im.LoseAccess[0].Name != "vm-pm" {
				t.Errorf("lost %+v", im.LoseAccess)
			}
			if (im.ByZoning > 0) != tc.byZoning || (im.ByZoningNote != "") != tc.byZoning {
				t.Errorf("by zoning %d %q", im.ByZoning, im.ByZoningNote)
			}
		})
	}
	// One port of the narrow group down: fewer paths, not lost.
	s := impactEstateMask(t, nil, narrow)
	im, err := s.Impact(context.Background(), "arrayport", arr+"/FA-1D:4")
	if err != nil || len(im.LoseAccess) != 0 || len(im.LoseRedundancy) != 1 {
		t.Errorf("one port: %+v %v", im, err)
	}
	// The ports outside the group carry nothing of the device: nothing breaks.
	im, err = s.ImpactMany(context.Background(), []Element{{"arrayport", arr + "/FA-2D:4"}, {"arrayport", arr + "/FA-2D:5"}})
	if err != nil || len(im.LoseAccess)+len(im.LoseRedundancy) != 0 {
		t.Errorf("ports outside the group: %+v %v", im, err)
	}
}
