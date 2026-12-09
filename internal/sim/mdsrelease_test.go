package sim

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
	for _, rel := range []string{"8.2", "8.4", "9.2", "9.4", "mixed"} {
		e := New(Small, 1)
		e.MDSReleases = rel
		// Switch 0 has a core file, switch 1 a zone change session open.
		want := map[int]map[string]string{0: {"cores": "fail", "locks": "pass"}, 1: {"cores": "pass", "locks": "fail"}, 2: {"cores": "pass", "locks": "pass"}, 3: {}}
		for i, w := range want {
			srv := httptest.NewServer(e.MDS(i))
			src := cfg.Sources[0]
			src.URL = srv.URL
			src.Budget.MaxCallsPerSecond = 1000
			resetMDSLogins(t) // one test's refused login must not hold the next one's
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
			// Health has a cycle of its own after the inventory and the optics.
			r3, err3 := col.Cycle(context.Background(), now.Add(10*time.Minute))
			err = errors.Join(err, err3)
			srv.Close()
			if err != nil {
				t.Fatalf("%s switch %d second cycle: %v", rel, i, err)
			}
			if r1.Inventory == nil || len(r1.Inventory.Logins) == 0 {
				t.Fatalf("%s switch %d: no FLOGI logins", rel, i)
			}
			// Each switch reports its own release (8.x as sys_ver_str), as the Sources page shows it.
			if wantVer := releaseVersions[e.mdsRelease(i)]; r1.Inventory.Version != wantVer {
				t.Errorf("%s switch %d: version %q, want %q", rel, i, r1.Inventory.Version, wantVer)
			}
			if strings.Contains(r1.Inventory.AnalyticsNote, "not understood") || len(r1.Inventory.AnalyticsPorts) == 0 && i < 3 {
				t.Errorf("%s switch %d: analytics %q", rel, i, r1.Inventory.AnalyticsNote)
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
			for _, s := range append(append(append([]metrics.Sample{}, r1.State...), r2.State...), r3.State...) {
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

// A slow switch times out on a joined call: the collector splits it, one
// command per call, and still reads counters, inventory and health.
func TestMDSSlowSwitch(t *testing.T) {
	old := mdsSlowJoined
	mdsSlowJoined = 2 * time.Second
	defer func() { mdsSlowJoined = old }()
	pw := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(pw, []byte("x"), 0o600)
	cfg, err := config.Parse([]byte("sources:\n  - {name: sw, type: mds, url: https://sw.example, username: ro, password_file: " + pw + ", mds: {answer_timeout: 500ms}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"8.4", "9.4"} {
		e := New(Small, 1)
		e.MDSReleases, e.MDSSlow = rel, "all"
		srv := httptest.NewServer(e.MDS(1))
		src := cfg.Sources[0]
		src.URL = srv.URL
		src.Budget.MaxCallsPerSecond = 1000
		resetMDSLogins(t) // one test's refused login must not hold the next one's
		c, _ := mds.New(src, nil)
		col := mds.NewCollector(c, "")
		now := time.Now()
		r, err := col.Cycle(context.Background(), now)
		if err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		if r.Inventory == nil || len(r.Inventory.Logins) == 0 || len(r.Inventory.Zones) == 0 || len(r.Samples) == 0 {
			t.Fatalf("%s: inventory %v samples %d", rel, r.Inventory != nil, len(r.Samples))
		}
		// Next cycle goes straight to one command per call: no timeout wait.
		t0 := time.Now()
		if _, err := col.Cycle(context.Background(), now.Add(5*time.Minute)); err != nil || time.Since(t0) > 1500*time.Millisecond {
			t.Errorf("%s second cycle: %v in %v", rel, err, time.Since(t0))
		}
		// Health has a cycle of its own after the inventory and the optics.
		r, err = col.Cycle(context.Background(), now.Add(10*time.Minute))
		if err != nil {
			t.Errorf("%s third cycle: %v", rel, err)
		}
		health := false
		for _, s := range r.State {
			if s.Name == "sanset_mds_health_check" && s.Value == mds.HealthState("unknown") {
				t.Errorf("%s: health check unknown %v", rel, s.Labels)
			}
			health = health || s.Name == "sanset_mds_health_check"
		}
		if !health {
			t.Errorf("%s: no health read", rel)
		}
		srv.Close()
	}
}
