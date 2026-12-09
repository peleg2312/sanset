package sim

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/mds"
)

// The collector reads zones, optics and every health check from switches
// that answer like NX-OS 8.4, 9.2 and 9.4 (sansim -mds-releases): where a
// release has no JSON, unknown keys, or breaks a joined call, it reads text.
func TestMDSReleases(t *testing.T) {
	pw := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(pw, []byte("x"), 0o600)
	cfg, err := config.Parse([]byte("sources:\n  - {name: sw, type: mds, url: https://sw.example, username: ro, password_file: " + pw + "}\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"8.4", "9.2", "9.4", "mixed"} {
		e := New(Small, 1)
		e.MDSReleases = rel
		// Switch 0 has a core file, switch 1 a zone change session open.
		want := map[int]map[string]string{0: {"cores": "fail", "locks": "pass"}, 1: {"cores": "pass", "locks": "fail"}, 2: {"cores": "pass", "locks": "pass"}}
		for i, w := range want {
			srv := httptest.NewServer(e.MDS(i))
			src := cfg.Sources[0]
			src.URL = srv.URL
			src.Budget.MaxCallsPerSecond = 1000
			c, err := mds.New(src, nil)
			if err != nil {
				t.Fatal(err)
			}
			col := mds.NewCollector(c, "")
			now := time.Now()
			r1, err := col.Cycle(context.Background(), now)
			if err != nil {
				t.Fatalf("%s switch %d: %v", rel, i, err)
			}
			r2, err := col.Cycle(context.Background(), now.Add(5*time.Minute))
			srv.Close()
			if err != nil {
				t.Fatalf("%s switch %d second cycle: %v", rel, i, err)
			}
			if r1.Inventory == nil || !r1.Inventory.ZonesRead || len(r1.Inventory.Zones) == 0 {
				t.Errorf("%s switch %d: zones not read", rel, i)
			} else if r1.Inventory.Zones[0].Name == "" || len(r1.Inventory.Zones[0].Members)+len(r1.Inventory.Zones[0].Refs) < 2 {
				t.Errorf("%s switch %d: zone %+v", rel, i, r1.Inventory.Zones[0])
			}
			optics := 0
			for _, s := range r2.State {
				if s.Name == "sanset_mds_sfp_rx_power_dbm" {
					optics++
				}
			}
			if optics == 0 {
				t.Errorf("%s switch %d: no optics", rel, i)
			}
			checks := map[string]float64{}
			for _, s := range append(append([]metrics.Sample{}, r1.State...), r2.State...) {
				if s.Name == "sanset_mds_health_check" {
					for _, l := range s.Labels {
						if l.Name == "check" {
							checks[l.Value] = s.Value
						}
					}
				}
			}
			if len(checks) == 0 {
				t.Fatalf("%s switch %d: no health read", rel, i)
			}
			for name, v := range checks {
				if v == mds.HealthState("unknown") {
					t.Errorf("%s switch %d: %s unknown", rel, i, name)
				}
				if x := w[name]; x != "" && v != mds.HealthState(x) {
					t.Errorf("%s switch %d: %s = %v, want %s", rel, i, name, v, x)
				}
			}
		}
	}
}
