package topology

import (
	"context"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

// An NPV site: the HBAs of esx1 log in on the port-channel to the FI
// ("port-channel120"), not on its member ports. Taking down every member
// port (or the one member of a one-member channel) takes the channel, and
// its logins, with it. Taking one member of two leaves the channel up.
func TestImpactPortChannelMembers(t *testing.T) {
	edit := func(f []*mds.Inventory) []*mds.Inventory {
		for _, inv := range f {
			if inv.Switch != "mds-a2" {
				continue
			}
			inv.Logins = []mds.Login{{Port: "port-channel120", VSAN: 10, WWPN: "20:00:00:25:b5:0a:00:01"}}
			inv.Ports = []mds.Port{{Name: "fc1/1", State: "up", Mode: "TF"}, {Name: "fc1/2", State: "up", Mode: "TF"}, {Name: "port-channel120", State: "up", Mode: "TF"}}
			inv.PortChannels = []mds.PortChannel{{Name: "port-channel120", Members: []mds.PCMember{{Port: "fc1/1", State: "up"}, {Port: "fc1/2", State: "up"}}}}
		}
		return f
	}
	s := impactEstateWith(t, edit)
	ctx := context.Background()
	count := func(els ...Element) int {
		im, err := s.ImpactMany(ctx, els)
		if err != nil {
			t.Fatal(err)
		}
		return len(im.LoseAccess) + len(im.LoseRedundancy)
	}
	if n := count(Element{"port", "mds-a2/port-channel120"}); n == 0 {
		t.Fatal("the port-channel itself taken down breaks nothing")
	}
	if n := count(Element{"port", "mds-a2/fc1/1"}); n != 0 {
		t.Errorf("one member of two taken down breaks %d VMs, want 0", n)
	}
	if n := count(Element{"port", "mds-a2/fc1/1"}, Element{"port", "mds-a2/fc1/2"}); n == 0 {
		t.Error("every member of the port-channel taken down breaks nothing")
	}
}
