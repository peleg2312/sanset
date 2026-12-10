package topology

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// mtLIF is ntap-11's FC LIF i (0..3): two on node 01, two on node 02.
func mtLIF(i int) string { return fmt.Sprintf("20:0%d:00:a0:98:5a:00:4%d", i+1, i) }

// mtOpts changes the multi-target fixture.
type mtOpts struct {
	lifDown  map[int]bool   // LIF state "down"
	lifOut   map[int]bool   // LIF logged in to no switch
	lifMoved map[int]string // LIF failed over or migrated: its current node (home stays)
	pmaxOut  bool           // the PowerMax port is not logged in
	lunNode  string
	noNode   bool // Harvest gave no node for the LUN
	zoneLIFs int  // LIFs in the HBA's zone (default 4)
	// fabricB: db01's second HBA is zoned on fabric B to one ntap-11 LIF, which is
	// "down" (bDown) or logged in nowhere (bOut).
	fabricB, bDown, bOut bool
}

const mtLIFB = "20:09:00:a0:98:5a:10:49"

// multiTargetEstate: db01's HBA is zoned with 4 ntap-11 LIFs (2 per node) and
// 2 PowerMax FE ports on 2 directors; db01 has a NetApp RDM (on node lunNode)
// and a PowerMax datastore device.
func multiTargetEstate(t *testing.T, o mtOpts) *Snapshot {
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
	if o.lunNode == "" {
		o.lunNode = "ntap-11-01"
	}
	if o.zoneLIFs == 0 {
		o.zoneLIFs = 4
	}
	nodeSet := o.lunNode
	if o.noNode {
		nodeSet = ""
	}
	inv := &ontap.Inventory{
		Volumes: []ontap.Volume{{Cluster: "ntap-11", SVM: "svm_san1", Name: "vol_esx_01", Aggr: "aggr1_01", Node: nodeSet, SizeBytes: 2 << 40}},
		LUNs: []ontap.LUN{{Cluster: "ntap-11", SVM: "svm_san1", Volume: "vol_esx_01", Name: "lun_db01", Node: nodeSet,
			SerialHex: "38304b733030313530303030", SizeBytes: 1 << 40}},
	}
	pmA, pmB := "50:00:09:73:00:0f:0a:00", "50:00:09:73:00:0f:0b:00"
	ports := []mds.Port{{Name: "fc11/45", VSAN: 10, State: "up"}}
	logins := []mds.Login{{Port: "fc11/45", VSAN: 10, WWPN: esxHBA}}
	members := []string{esxHBA, pmA, pmB}
	for i := 0; i < 4; i++ {
		st := "up"
		if o.lifDown[i] {
			st = "down"
		}
		inv.LIFs = append(inv.LIFs, ontap.LIF{Cluster: "ntap-11", SVM: "svm_san1", Name: fmt.Sprintf("lif_fc_a%d", i+1), WWPN: mtLIF(i),
			HomeNode: fmt.Sprintf("ntap-11-%02d", i/2+1), HomePort: "0e", State: st, Node: o.lifMoved[i], Port: map[bool]string{true: "0e", false: ""}[o.lifMoved[i] != ""]})
		if !o.lifOut[i] {
			p := fmt.Sprintf("fc1/%d", i+2)
			ports = append(ports, mds.Port{Name: p, VSAN: 10, State: "up"})
			logins = append(logins, mds.Login{Port: p, VSAN: 10, WWPN: mtLIF(i)})
		}
		if i < o.zoneLIFs {
			members = append(members, mtLIF(i))
		}
	}
	ports = append(ports, mds.Port{Name: "fc1/10", VSAN: 10, State: "up"}, mds.Port{Name: "fc1/11", VSAN: 10, State: "up"})
	logins = append(logins, mds.Login{Port: "fc1/10", VSAN: 10, WWPN: pmA})
	if !o.pmaxOut {
		logins = append(logins, mds.Login{Port: "fc1/11", VSAN: 10, WWPN: pmB})
	}
	pm := &unisphere.Inventory{Source: "u4p-1", Arrays: []unisphere.ArrayInventory{{Array: "000120000001",
		Volumes: []unisphere.Volume{{ID: "0093C", Name: "ds01", NAA: pfx + "31", SizeBytes: 2 << 40, SGs: []string{"SG_CL-001"}},
			{ID: "0093D", Name: "rdm01", NAA: pfx + "32", SizeBytes: 1 << 40, SGs: []string{"SG_CL-001"}}},
		Ports: []unisphere.Port{{ID: "FA-1D:4", WWPN: pmA}, {ID: "FA-2D:4", WWPN: pmB}}}}}
	bZones := []mds.Zone(nil)
	bLogins := []mds.Login{{Port: "fc1/1", VSAN: 20, WWPN: "20:00:00:25:35:aa:00:02"}}
	if o.fabricB {
		st := "up"
		if o.bDown {
			st = "down"
		}
		inv.LIFs = append(inv.LIFs, ontap.LIF{Cluster: "ntap-11", SVM: "svm_san1", Name: "lif_fc_b1", WWPN: mtLIFB, HomeNode: "ntap-11-01", HomePort: "0f", State: st})
		bZones = []mds.Zone{{VSAN: 20, Name: "z_esx_a1_b", Members: []string{"20:00:00:25:35:aa:00:02", mtLIFB}}}
		if !o.bOut {
			bLogins = append(bLogins, mds.Login{Port: "fc1/2", VSAN: 20, WWPN: mtLIFB})
		}
	}
	fab := []*mds.Inventory{{Switch: "mds-a01", Fabric: "A", ZonesRead: true, Ports: ports, Logins: logins,
		Zones: []mds.Zone{{VSAN: 10, Name: "z_esx_a1", Members: members}}},
		// fabric B: db01's second HBA is logged in and zoned to nothing
		{Switch: "mds-b01", Fabric: "B", ZonesRead: true, Ports: []mds.Port{{Name: "fc1/1", VSAN: 20, State: "up"}, {Name: "fc1/2", VSAN: 20, State: "up"}},
			Logins: bLogins, Zones: bZones}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{ONTAP: inv, PowerMax: []*unisphere.Inventory{pm}, Fabric: fab}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func pathCounts(t *testing.T, s *Snapshot) map[string]PathCount {
	t.Helper()
	d, err := s.VM(context.Background(), "vc-a", "db01")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]PathCount{}
	for _, c := range d.PathCounts {
		out[c.NAA] = c
	}
	return out
}

// Each HBA x each zoned target port is one path: 4 NetApp LIFs are 4 paths
// (no dedupe to one target), 2 optimised on the LUN's node and 2 not.
func TestPathsPerTarget(t *testing.T) {
	s := multiTargetEstate(t, mtOpts{})
	d, err := s.VM(context.Background(), "vc-a", "db01")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range d.Paths {
		if r.NAA == naLUN && r.WWPN == esxHBA {
			if len(r.Targets) != 4 {
				t.Fatalf("NetApp targets %d, want 4: %+v", len(r.Targets), r.Targets)
			}
			for _, g := range r.Targets {
				want := ALUANonOptimized
				if g.HomeNode == "ntap-11-01" {
					want = ALUAOptimized
				}
				if g.ALUA != want {
					t.Errorf("LIF %s on %s: ALUA %q, want %q", g.LIF, g.HomeNode, g.ALUA, want)
				}
			}
		}
	}
	c := pathCounts(t, s)[naLUN]
	if c.Total != 4 || c.Live != 4 || c.Optimized != 2 || c.NonOptimized != 2 || c.No || len(c.Fabrics) != 1 || c.Fabrics[0].Fabric != "A" || c.Fabrics[0].Live != 4 {
		t.Errorf("NetApp paths %+v, want 4 of 4 live, 2 optimised", c)
	}
	if !c.OneFabric {
		t.Errorf("live paths on fabric A only should say one fabric: %+v", c)
	}
}

// A LIF that is down, or logged in nowhere, takes one path away: fewer paths,
// not "no path". Every LIF down is no path, with the zoning unchanged.
func TestPathsTargetDown(t *testing.T) {
	cases := []struct {
		name        string
		o           mtOpts
		live, optim int
		no          bool
	}{
		{"one LIF down", mtOpts{lifDown: map[int]bool{0: true}}, 3, 1, false},
		{"one LIF not logged in", mtOpts{lifOut: map[int]bool{3: true}}, 3, 2, false},
		{"a node's LIFs down", mtOpts{lifDown: map[int]bool{0: true, 1: true}}, 2, 0, false},
		{"all LIFs down", mtOpts{lifDown: map[int]bool{0: true, 1: true, 2: true, 3: true}}, 0, 0, true},
		{"LUN on the other node", mtOpts{lunNode: "ntap-11-02"}, 4, 2, false},
	}
	for _, tc := range cases {
		c := pathCounts(t, multiTargetEstate(t, tc.o))[naLUN]
		if c.Total != 4 || c.Live != tc.live || c.Optimized != tc.optim || c.No != tc.no {
			t.Errorf("%s: %+v, want %d live (%d optimised), no=%v", tc.name, c, tc.live, tc.optim, tc.no)
		}
	}
	// The PowerMax device: 2 ports, one not logged in -> 1 live.
	c := pathCounts(t, multiTargetEstate(t, mtOpts{pmaxOut: true}))
	if pc := c[pfx+"32"]; pc.Total != 2 || pc.Live != 1 || pc.No {
		t.Errorf("PowerMax device with one of two ports logged out: %+v, want 1 of 2 live", pc)
	}
}

// Losing one of 4 LIFs is fewer paths, a node's two LIFs likewise, all four a
// lost device; a LIF already down is not counted as a path that was there.
func TestImpactManyTargets(t *testing.T) {
	ctx := context.Background()
	type want struct {
		access, redundancy, pathsCut int
	}
	cases := []struct {
		name string
		o    mtOpts
		els  []Element
		w    want
	}{
		{"one LIF", mtOpts{}, []Element{{"arrayport", mtLIF(0)}}, want{0, 1, 1}},
		{"node 01", mtOpts{}, []Element{{"node", "ntap-11/ntap-11-01"}}, want{0, 1, 2}},
		{"node by name only", mtOpts{}, []Element{{"node", "ntap-11-02"}}, want{0, 1, 2}},
		{"node short form", mtOpts{}, []Element{{"node", "ntap-11/02"}}, want{0, 1, 2}},
		// LIF 0 (home node 01) is on node 02 now: its node's reboot takes it, not node 01's.
		{"node 01, a LIF moved away", mtOpts{lifMoved: map[int]string{0: "ntap-11-02"}}, []Element{{"node", "ntap-11-01"}}, want{0, 1, 1}},
		{"node 02, a LIF moved in", mtOpts{lifMoved: map[int]string{0: "ntap-11-02"}}, []Element{{"node", "ntap-11-02"}}, want{0, 1, 3}},
		{"both nodes", mtOpts{}, []Element{{"node", "ntap-11-01"}, {"node", "ntap-11-02"}}, want{1, 0, 4}},
		{"the cluster", mtOpts{}, []Element{{"array", "ntap-11"}}, want{1, 0, 4}},
		{"one LIF while another is down", mtOpts{lifDown: map[int]bool{3: true}}, []Element{{"arrayport", mtLIF(0)}}, want{0, 1, 1}},
		{"the last live LIFs", mtOpts{lifDown: map[int]bool{2: true, 3: true}}, []Element{{"node", "ntap-11-01"}}, want{1, 0, 2}},
		{"a LIF of a zone of two", mtOpts{zoneLIFs: 2}, []Element{{"arrayport", mtLIF(0)}}, want{0, 1, 1}},
	}
	for _, tc := range cases {
		s := multiTargetEstate(t, tc.o)
		im, err := s.ImpactMany(ctx, tc.els)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		hasDB := func(vs []ImpactVM) int {
			n := 0
			for _, v := range vs {
				if v.Name == "db01" {
					n++
				}
			}
			return n
		}
		// db01's PowerMax disk is judged by zoning too, but its ports are not touched here.
		got := want{hasDB(im.LoseAccess), hasDB(im.LoseRedundancy), im.PathsCut}
		if got != tc.w {
			t.Errorf("%s: db01 loses access %d redundancy %d, paths cut %d; want %+v", tc.name, got.access, got.redundancy, got.pathsCut, tc.w)
		}
	}
	if _, err := multiTargetEstate(t, mtOpts{}).ImpactMany(ctx, []Element{{"node", "nosuch-01"}}); !IsUnknown(err) {
		t.Errorf("unknown node: %v", err)
	}
}

// The one-fabric logic counts working lanes: an HBA zoned to 4 ports of which 3
// are down still works; one whose every zoned port is down (a LIF that is down,
// or logged in nowhere) is no lane, so its fabric does not count for the VM.
func TestFabricsCountWorkingLanes(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name    string
		o       mtOpts
		fabrics int
		hostSt  string
	}{
		{"both fabrics up", mtOpts{fabricB: true}, 2, PathsOK},
		{"fabric B's only LIF is down", mtOpts{fabricB: true, bDown: true}, 1, PathsOne},
		{"fabric B's only LIF is logged out", mtOpts{fabricB: true, bOut: true}, 1, PathsOne},
		{"3 of fabric A's 4 LIFs down, fabric B up", mtOpts{fabricB: true, lifDown: map[int]bool{0: true, 1: true, 2: true}}, 2, PathsOK},
		// the HBA is zoned to two live PowerMax ports as well: its lane works
		{"all of fabric A's LIFs down, PowerMax ports up", mtOpts{fabricB: true, lifDown: map[int]bool{0: true, 1: true, 2: true, 3: true}}, 2, PathsOK},
	}
	for _, tc := range cases {
		s := multiTargetEstate(t, tc.o)
		vms, _, err := s.ListVMs(ctx, VMFilter{Q: "db01"}, Page{})
		if err != nil || len(vms) != 1 {
			t.Fatalf("%s: %v %d", tc.name, err, len(vms))
		}
		if vms[0].Fabrics != tc.fabrics {
			t.Errorf("%s: db01 on %d fabrics, want %d", tc.name, vms[0].Fabrics, tc.fabrics)
		}
		hs, _, err := s.ListHostsFilter(ctx, HostFilter{Q: "esx-a1"}, Page{})
		if err != nil || len(hs) != 1 {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if hs[0].Paths.State != tc.hostSt {
			t.Errorf("%s: host paths %q, want %q", tc.name, hs[0].Paths.State, tc.hostSt)
		}
	}
}

// Several ports on one director (or LIFs on one node) are one point of failure.
func TestCheckOneDirector(t *testing.T) {
	for _, tc := range []struct {
		name string
		o    mtOpts
		want int
	}{
		{"4 LIFs on both nodes, 2 PowerMax ports on 2 directors", mtOpts{}, 0},
		{"2 LIFs, both on node 01", mtOpts{zoneLIFs: 2}, 1},
	} {
		s := multiTargetEstate(t, tc.o)
		fs, err := s.Findings(context.Background(), "hba_one_director")
		if err != nil {
			t.Fatal(err)
		}
		if len(fs) != tc.want {
			t.Errorf("%s: %d findings %v, want %d", tc.name, len(fs), fs, tc.want)
		}
	}
}

// Two vHBAs of one host that log in through one FI uplink port and are zoned to
// the same FE port are two lanes for the what-if, not one.
func TestWILanesPerHBA(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	h2, pm := "20:00:00:25:35:aa:00:02", "50:00:09:73:00:0f:0a:00"
	pmInv := &unisphere.Inventory{Source: "u4p-1", Arrays: []unisphere.ArrayInventory{{Array: "000120000001",
		Ports: []unisphere.Port{{ID: "FA-1D:4", WWPN: pm}}}}}
	fab := []*mds.Inventory{{Switch: "mds-a01", Fabric: "A", ZonesRead: true,
		Ports:  []mds.Port{{Name: "fc1/1", VSAN: 10, State: "up"}, {Name: "fc1/2", VSAN: 10, State: "up"}},
		Logins: []mds.Login{{Port: "fc1/1", VSAN: 10, WWPN: esxHBA}, {Port: "fc1/1", VSAN: 10, WWPN: h2}, {Port: "fc1/2", VSAN: 10, WWPN: pm}},
		Zones:  []mds.Zone{{VSAN: 10, Name: "z1", Members: []string{esxHBA, pm}}, {VSAN: 10, Name: "z2", Members: []string{h2, pm}}}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{PowerMax: []*unisphere.Inventory{pmInv}, Fabric: fab}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var id int64
	if err := s.db.QueryRowContext(context.Background(), "SELECT host_id FROM hbas WHERE wwpn = ?", esxHBA).Scan(&id); err != nil {
		t.Fatal(err)
	}
	lanes, err := s.WILanes(context.Background(), []int64{id}, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(lanes) != 2 {
		t.Errorf("%d lanes for two HBAs on one switch port and one FE port, want 2: %+v", len(lanes), lanes)
	}
}

// A LUN whose node Harvest did not give: its paths are "not known", neither
// optimised nor non-optimised; PowerMax paths are all active.
func TestALUANotKnown(t *testing.T) {
	c := pathCounts(t, multiTargetEstate(t, mtOpts{noNode: true}))
	n := c[naLUN]
	if n.Live != 4 || n.Optimized != 0 || n.NonOptimized != 0 || n.Unknown != 4 || n.Policy != PolicyALUA {
		t.Errorf("NetApp %+v, want 4 live all not known", n)
	}
	if pm := c[pfx+"32"]; pm.Policy != PolicyActiveActive || pm.Unknown != 0 || pm.Optimized != 0 {
		t.Errorf("PowerMax %+v, want active-active", pm)
	}
}
