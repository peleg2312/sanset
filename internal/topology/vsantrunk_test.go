package topology

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ucs"
)

// A vHBA whose VSAN the FI's F port-channel does not carry cannot log in:
// flagged only when both sides are known (site: F/NPV uplinks, TF trunks).
func TestVHBAVSANNotTrunked(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	const up1, down = "20:00:00:25:b5:aa:00:01", "20:00:00:25:b5:aa:00:09"
	at := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		pc      mds.Port
		vsan    int // the down vHBA's VSAN from UCS; 0 not known
		want    string
		finding bool
	}{
		{"trunk lacks the VSAN", mds.Port{Name: "port-channel101", State: "trunking", Mode: "TF", VSAN: 1, TrunkKnown: true, TrunkUp: []int{10}}, 20, "not_carried", true},
		{"trunk carries it (down for another reason)", mds.Port{Name: "port-channel101", State: "trunking", Mode: "TF", VSAN: 1, TrunkKnown: true, TrunkUp: []int{10, 20}}, 20, "carried", false},
		{"trunk VSANs not in the answer", mds.Port{Name: "port-channel101", State: "trunking", Mode: "TF", VSAN: 1}, 20, "unknown", false},
		{"F port-channel, other VSAN", mds.Port{Name: "port-channel101", State: "up", Mode: "F", VSAN: 10}, 20, "not_carried", true},
		{"vHBA VSAN not known", mds.Port{Name: "port-channel101", State: "trunking", Mode: "TF", VSAN: 1, TrunkKnown: true, TrunkUp: []int{10}}, 0, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fab := []*mds.Inventory{{Switch: "mds-a1", Fabric: "A", Collected: at,
				Ports:        []mds.Port{{Name: "fc1/1", VSAN: 1, State: "up", Mode: "TF"}, c.pc},
				PortChannels: []mds.PortChannel{{Name: "port-channel101", Members: []mds.PCMember{{Port: "fc1/1", State: "up"}}}},
				Logins:       []mds.Login{{Port: "port-channel101", VSAN: 10, WWPN: up1}}}}
			dom := &ucs.Inventory{Domain: "ucs-1",
				Uplinks: []ucs.Uplink{{FI: "A", Port: "1/1", State: "up", PortChannel: "10", Speed: 32}},
				VHBAs: []ucs.VHBA{{WWPN: up1, FI: "A", Name: "fc0", VSAN: 10, VSANFrom: "dcxVc vnet"},
					{WWPN: down, FI: "A", Name: "fc0", Profile: "esx9", VSAN: c.vsan, VSANFrom: "dcxVc vnet"}}}
			path := filepath.Join(t.TempDir(), "topology.db")
			if _, err := Build(context.Background(), path, ex, Inputs{Fabric: fab, UCS: []*ucs.Inventory{dom}}); err != nil {
				t.Fatal(err)
			}
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			var st string
			_ = s.db.QueryRow("SELECT status FROM vhba_vsan_trunk WHERE wwpn = ?", down).Scan(&st)
			if st != c.want {
				t.Errorf("status %q, want %q", st, c.want)
			}
			var n int
			_ = s.db.QueryRow("SELECT count(*) FROM vhba_vsan_trunk WHERE wwpn = ?", up1).Scan(&n)
			if n != 0 {
				t.Error("a logged-in vHBA was judged")
			}
			fs, err := s.Findings(context.Background(), "vhba_vsan_not_trunked")
			if err != nil {
				t.Fatal(err)
			}
			if (len(fs) == 1) != c.finding || len(fs) > 1 {
				t.Errorf("findings %+v", fs)
			}
		})
	}
}
