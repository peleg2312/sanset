package topology

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ucs"
)

// A server whose vHBA UCS gave no readable WWPN for (N/A, zeros) is still on
// its FI: it logged in on the FI uplink's MDS port. Direct-attached HBAs and
// ports shared by two FIs stay out.
func TestFIPageCarriesLoginOnlyVHBAs(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	const upA, upB = "20:41:00:de:fb:00:00:01", "20:42:00:de:fb:00:00:01"
	const hba3 = "20:00:00:25:b5:aa:00:03"
	fab := []*mds.Inventory{
		{Switch: "mds-a1", Fabric: "A", Ports: []mds.Port{{Name: "fc1/1", VSAN: 10, State: "up"}, {Name: "fc1/2", VSAN: 10, State: "up"}},
			Logins: []mds.Login{{Port: "fc1/1", VSAN: 10, WWPN: upA}, {Port: "fc1/1", VSAN: 10, WWPN: hba1}, {Port: "fc1/2", VSAN: 10, WWPN: hba3}}},
		{Switch: "mds-b1", Fabric: "B", Ports: []mds.Port{{Name: "fc1/1", VSAN: 20, State: "up"}},
			Logins: []mds.Login{{Port: "fc1/1", VSAN: 20, WWPN: upB}, {Port: "fc1/1", VSAN: 20, WWPN: hba2}}},
	}
	// hba1 is on FI-A's uplink port but UCS did not list it; hba2 is listed; hba3 is on a port no FI uplink uses.
	dom := &ucs.Inventory{Domain: "ucs1", VHBAs: []ucs.VHBA{{WWPN: hba2, FI: "B", Name: "vhba-b", Profile: "esx-a1"}},
		Uplinks: []ucs.Uplink{{FI: "A", Port: "1/1", State: "up", WWPN: upA}, {FI: "B", Port: "1/1", State: "up", WWPN: upB}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{Fabric: fab, UCS: []*ucs.Inventory{dom}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a, err := s.FIDetail(context.Background(), "ucs1", "A")
	if err != nil {
		t.Fatal(err)
	}
	if len(a.VHBAs) != 1 || a.VHBAs[0].WWPN != hba1 || !a.VHBAs[0].LoginOnly || a.VHBAs[0].Host != "esx-a1" {
		t.Fatalf("FI-A vHBAs %+v", a.VHBAs)
	}
	b, err := s.FIDetail(context.Background(), "ucs1", "B")
	if err != nil {
		t.Fatal(err)
	}
	if len(b.VHBAs) != 1 || b.VHBAs[0].LoginOnly {
		t.Fatalf("FI-B vHBAs %+v", b.VHBAs)
	}
}

// An HBA logged in nowhere whose FI's uplinks are up in UCS but logged in on
// no polled switch (they end on an NPV-mode MDS SANset cannot read) is not
// known to be down: not "not logged in", not "one fabric".
func TestHBAUnknownBehindFIWithUnseenUplinks(t *testing.T) {
	ctx := context.Background()
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	const upA, upB = "20:41:00:de:fb:00:00:01", "20:42:00:de:fb:00:00:01"
	fab := []*mds.Inventory{
		{Switch: "mds-a1", Fabric: "A", Ports: []mds.Port{{Name: "fc1/1", VSAN: 10, State: "up"}},
			Logins: []mds.Login{{Port: "fc1/1", VSAN: 10, WWPN: upA}, {Port: "fc1/1", VSAN: 10, WWPN: hba1}}},
		{Switch: "mds-b1", Fabric: "B", Ports: []mds.Port{{Name: "fc1/1", VSAN: 20, State: "up"}},
			Logins: []mds.Login{{Port: "fc1/1", VSAN: 20, WWPN: "50:00:09:73:00:00:00:09"}}},
	}
	dom := &ucs.Inventory{Domain: "ucs1", VHBAs: []ucs.VHBA{{WWPN: hba1, FI: "A", Name: "a"}, {WWPN: hba2, FI: "B", Name: "b"}},
		Uplinks: []ucs.Uplink{{FI: "A", Port: "1/1", State: "up", WWPN: upA}, {FI: "B", Port: "1/1", State: "up", WWPN: upB}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(ctx, path, ex, Inputs{Fabric: fab, UCS: []*ucs.Inventory{dom}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var unk, notIn int
	_ = s.db.QueryRow(`SELECT count(*) FROM hba_login_unknown WHERE wwpn = ?`, hba2).Scan(&unk)
	_ = s.db.QueryRow(`SELECT count(*) FROM issues WHERE kind = 'hba_not_logged_in' AND detail LIKE '%' || ? || '%'`, hba2).Scan(&notIn)
	if unk != 1 || notIn != 0 {
		t.Fatalf("hba2: unknown %d, not-logged-in issues %d", unk, notIn)
	}
	sym, err := s.Symmetry(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sym.HostsOneFabric != 0 {
		t.Errorf("host with an unknown HBA counted as one-fabric: %d", sym.HostsOneFabric)
	}
	rows, _, err := s.ListHostsFilter(ctx, HostFilter{Q: "esx-a1"}, Page{})
	if err != nil || len(rows) != 1 || rows[0].Paths.State != PathsUnknown {
		t.Fatalf("host paths %+v %v", rows, err)
	}
}
