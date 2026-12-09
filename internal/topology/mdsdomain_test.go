package topology

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

// A zone member "interface fc1/1 domain-id 2" is switch 2's port fc1/1, on
// every switch's copy of the zoneset; it used to resolve to the port fc1/1
// of whichever switch reported the zone (sansim -fault mds-zone-forms).
func TestZoneInterfaceByDomain(t *testing.T) {
	const h1, h2 = "10:00:00:00:c9:00:00:01", "10:00:00:00:c9:00:00:02"
	zones := []mds.Zone{{VSAN: 10, Name: "z_dom", Unresolved: 1, Refs: []mds.MemberRef{{Port: "fc1/1", Domain: 2}}}}
	fab := []*mds.Inventory{
		{Switch: "mds-a01", Fabric: "A", ZonesRead: true, SwitchWWN: "20:00:00:3a:9c:00:00:00", Ports: []mds.Port{{Name: "fc1/1", State: "up"}},
			Logins: []mds.Login{{Port: "fc1/1", VSAN: 10, FCID: "0x010000", WWPN: h1}}, Zones: zones},
		{Switch: "mds-a02", Fabric: "A", ZonesRead: true, SwitchWWN: "20:00:00:3a:9c:01:00:00", Ports: []mds.Port{{Name: "fc1/1", State: "up"}},
			Logins: []mds.Login{{Port: "fc1/1", VSAN: 10, FCID: "0x020000", WWPN: h2}}, Zones: zones},
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, nil, Inputs{Fabric: fab}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rows, err := s.db.Query(`SELECT m.wwpn FROM zone_members m JOIN zones z ON z.id = m.zone_id WHERE z.name = 'z_dom'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var w string
		rows.Scan(&w)
		got = append(got, w)
	}
	if len(got) != 1 || got[0] != h2 {
		t.Errorf("z_dom members %v, want only %s (domain 2's fc1/1)", got, h2)
	}
}
