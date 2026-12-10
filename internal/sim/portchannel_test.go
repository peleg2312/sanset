package sim

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/mds"
)

// The simulated switches list their port-channel members in the hourly
// inventory call, and the planted channel's first member carries the load.
func TestPortChannelMembers(t *testing.T) {
	e := New(Small, 1)
	pw := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(pw, []byte("x"), 0o600)
	cfg, err := config.Parse([]byte("sources:\n  - {name: sw, type: mds, url: https://sw.example, username: ro, password_file: " + pw + ", mds: {zones: false, optics: false, health: false}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	sw, pc, member := e.UnevenPortChannel()
	for i := 0; i < 2; i++ {
		srv := httptest.NewServer(e.MDS(i))
		src := cfg.Sources[0]
		src.URL = srv.URL
		resetMDSLogins(t) // one test's refused login must not hold the next one's
		c, err := mds.New(src, nil)
		if err != nil {
			t.Fatal(err)
		}
		r, err := mds.NewCollector(c, "").Cycle(context.Background(), time.Now())
		srv.Close()
		if err != nil || r.Inventory == nil {
			t.Fatalf("switch %d: %v", i, err)
		}
		pcs := r.Inventory.PortChannels
		if len(pcs) != islPortChannels || len(pcs[0].Members) != pcMembers || pcs[0].Name != "port-channel1" || pcs[0].Members[0].State != "up" {
			t.Fatalf("switch %d: port-channels %+v", i, pcs)
		}
		util := map[string]float64{}
		for _, s := range r.Samples {
			if s.Name == "sanset_mds_port_utilization_ratio" {
				for _, l := range s.Labels {
					if l.Name == "port" {
						util[l.Value] = s.Value
					}
				}
			}
		}
		hi, lo := util[member], util[pcMemberName(1, 1)]
		if uneven := hi > 0.5 && lo < 0.1; uneven != (i == sw) {
			t.Errorf("switch %d %s: member %s at %.2f, next at %.2f", i, pc, member, hi, lo)
		}
	}
}
