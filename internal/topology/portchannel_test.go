package topology

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

// A snapshot built before port-channel membership was read has no table:
// the switch page and impact still answer, with PortChannelsKnown false.
func TestPortChannelsOldSnapshot(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "topology.db")
	fab := []*mds.Inventory{{Switch: "mds-a1", Fabric: "A", Ports: []mds.Port{{Name: "port-channel1", State: "up", Mode: "TE"}, {Name: "fc2/1", State: "up", Mode: "TE"}},
		PortChannels: []mds.PortChannel{{Name: "port-channel1", Members: []mds.PCMember{{Port: "fc2/1"}}}}}}
	if _, err := Build(ctx, path, nil, Inputs{Fabric: fab}); err != nil {
		t.Fatal(err)
	}
	for _, old := range []bool{false, true} {
		if old {
			db, err := sql.Open("sqlite", "file:"+path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec("DROP TABLE port_channel_members"); err != nil {
				t.Fatal(err)
			}
			db.Close()
		}
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		pg, err := s.SwitchPage(ctx, "mds-a1")
		if err != nil || pg.PortChannelsKnown == old || len(pg.PortChannels) != map[bool]int{false: 1, true: 0}[old] {
			t.Errorf("old=%v: %+v %v", old, pg, err)
		}
		// Member state falls back to the switch port's state.
		if !old && pg.PortChannels[0].Members[0].State != "up" {
			t.Errorf("member state %+v", pg.PortChannels[0].Members)
		}
		if _, err := s.Impact(ctx, "switch", "mds-a1"); err != nil {
			t.Errorf("old=%v impact: %v", old, err)
		}
		s.Close()
	}
}
