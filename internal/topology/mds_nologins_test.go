package topology

import (
	"slices"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

// A switch with up F ports but no login at all was read in part (the login read failed): it counts as
// unread, so no HBA is called "not logged in" while it is out. A switch with logins, or with no live
// port, or one never read, is judged as before.
func TestMDSUnreadFlogiMissing(t *testing.T) {
	up := []mds.Port{{Name: "fc1/1", State: "up", Mode: "F"}}
	in := Inputs{
		MDSExpected: []string{"a1", "b1", "b2", "b3", "b4"},
		Fabric: []*mds.Inventory{
			{Switch: "a1", Ports: up, Logins: []mds.Login{{WWPN: "20:00:00:25:b5:0a:00:01"}}},
			{Switch: "b1", Ports: up}, // ports, no logins: unread
			{Switch: "b2", Ports: []mds.Port{{Name: "fc1/1", State: "down", Mode: "F"}}}, // nothing live: empty is true
			{Switch: "b3", Ports: []mds.Port{{Name: "fc1/1", State: "UP", Mode: "TE"}}},  // ISL only
		},
	}
	want := []string{"b1", "b4"}
	got := in.mdsUnread()
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("unread %v, want %v", got, want)
	}
}
