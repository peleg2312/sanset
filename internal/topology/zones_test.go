package topology

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

// How members were given (zone_refs) and the device-alias database came
// without a schema bump: a snapshot built before them still lists zones and
// members, every member as a pWWN, with RefsKnown false.
func TestZoneIndexOldSnapshot(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "topology.db")
	const h, a = "20:00:00:25:b5:00:00:01", "50:00:09:73:00:00:00:01"
	fab := []*mds.Inventory{{Switch: "mds-a1", Fabric: "A", ZonesRead: true,
		Logins:  []mds.Login{{Port: "fc1/1", VSAN: 10, FCID: "0x010100", WWPN: h}},
		Aliases: map[string]string{"host1": h},
		Zones:   []mds.Zone{{VSAN: 10, Zoneset: "ZS", Name: "z1", Members: []string{a}, Refs: []mds.MemberRef{{Alias: "host1"}, {FCID: "0x0199ff"}}, Unresolved: 2}}}}
	if _, err := Build(ctx, path, nil, Inputs{Fabric: fab}); err != nil {
		t.Fatal(err)
	}
	for _, old := range []bool{false, true} {
		if old {
			db, err := sql.Open("sqlite", "file:"+path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec("DROP TABLE zone_refs; DROP TABLE device_aliases"); err != nil {
				t.Fatal(err)
			}
			db.Close()
		}
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		x, err := s.ZoneIndex(ctx)
		if err != nil {
			t.Fatal(err)
		}
		z, ok := x.FindZone("A", 10, "z1")
		if !ok || x.RefsKnown == old || z.Members != 2 || z.LoggedIn != 1 {
			t.Fatalf("old=%v: %+v %v", old, z, x.RefsKnown)
		}
		// The FCID matches no login: unresolved, known only from zone_refs.
		if want := map[bool]int{false: 1, true: 0}[old]; z.Unresolved != want {
			t.Errorf("old=%v: unresolved %d, want %d", old, z.Unresolved, want)
		}
		d, err := s.ZoneDetail(ctx, x, z)
		if err != nil {
			t.Fatal(err)
		}
		given := map[string]string{}
		for _, m := range d.List {
			given[m.WWPN] = m.Given + " " + m.GivenAs + " " + m.Alias
		}
		want := map[string]string{h: "device-alias host1 host1", a: "pwwn " + a + " ", "": "fcid 0x0199ff "}
		if old {
			want = map[string]string{h: "pwwn " + h + " ", a: "pwwn " + a + " "}
		}
		if len(given) != len(want) {
			t.Errorf("old=%v: members %v", old, given)
		}
		for w, g := range want {
			if given[w] != g {
				t.Errorf("old=%v: %q given %q, want %q", old, w, given[w], g)
			}
		}
		s.Close()
	}
}
