package sim

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

// The sim answers the per-type statistics query, and with PFNoBulk only that,
// so the collector's fallback can be seen end to end.
func TestSimPowerFlexPerType(t *testing.T) {
	t.Setenv("SIM_PW", "x")
	for _, tc := range []struct {
		name   string
		noBulk bool
		want   string
	}{{"bulk", false, "bulk"}, {"no bulk", true, "per-type"}} {
		t.Run(tc.name, func(t *testing.T) {
			e := New(Small, 1)
			e.PFNoBulk = tc.noBulk
			srv := httptest.NewServer(e.PowerFlex(1))
			defer srv.Close()
			src := config.Source{Name: "pf", Type: config.TypePowerFlex, URL: srv.URL, Username: "ro", PasswordEnv: "SIM_PW"}
			src.Budget = config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}
			src.Interval.Duration = 5 * time.Minute
			c, err := powerflex.New(src, nil)
			if err != nil {
				t.Fatal(err)
			}
			r := c.Probe(context.Background(), time.Now())
			if r.Err != "" || r.Notes["statistics query"] != tc.want || r.Notes["samples"] == "0" {
				t.Fatalf("err %q notes %v", r.Err, r.Notes)
			}
		})
	}
}

// A 3.6 system (idx 0, 3, ...) has no 4.x login: the collector falls back
// to GET /api/login and reads it like the 4.6 ones.
func TestSimPowerFlex36Login(t *testing.T) {
	t.Setenv("SIM_PW", "x")
	e := New(Small, 1)
	for idx, want := range map[int]string{0: "3.x /api/login", 1: "4.x /rest/auth/login"} {
		srv := httptest.NewServer(e.PowerFlex(idx))
		src := config.Source{Name: "pf", Type: config.TypePowerFlex, URL: srv.URL, Username: "ro", PasswordEnv: "SIM_PW"}
		src.Budget = config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}
		src.Interval.Duration = 5 * time.Minute
		c, err := powerflex.New(src, nil)
		if err != nil {
			t.Fatal(err)
		}
		r := c.Probe(context.Background(), time.Now())
		srv.Close()
		if r.Err != "" || r.Notes["auth"] != want || r.Notes["samples"] == "0" {
			t.Fatalf("system %d: err %q notes %v", idx, r.Err, r.Notes)
		}
	}
}

// A 5.x system end to end: the collector finds Gen2, reads /dtapi only, and
// the probe's checks all pass on the sim (which answers in the assumed units).
func TestSimPowerFlexGen2(t *testing.T) {
	t.Setenv("SIM_PW", "x")
	e := New(Small, 1)
	e.PFGen2 = "all"
	e.Bad.On = true // system 2 rebuilds
	for _, idx := range []int{1, 2} {
		srv := httptest.NewServer(e.PowerFlex(idx))
		src := config.Source{Name: "pf", Type: config.TypePowerFlex, URL: srv.URL, Username: "ro", PasswordEnv: "SIM_PW"}
		src.Budget = config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}
		src.Interval.Duration = 5 * time.Minute
		c, err := powerflex.New(src, nil)
		if err != nil {
			t.Fatal(err)
		}
		r := c.Probe(context.Background(), time.Now())
		if r.Err != "" || r.Notes["statistics query"] != "5.x /dtapi metrics" || r.Notes["samples"] == "0" ||
			!strings.HasPrefix(r.Notes["5.x capacity unit"], "bytes") || !strings.HasPrefix(r.Notes["5.x volume metrics"], "all") {
			t.Fatalf("system %d: err %q notes %v", idx, r.Err, r.Notes)
		}
		inv, err := c.ReadInventory(context.Background(), time.Now())
		if err != nil || !inv.Gen2 || len(inv.SDSs) != 8 || len(inv.Devices) != 48 {
			t.Fatalf("system %d: inventory err %v %+v", idx, err, inv)
		}
		col := powerflex.NewCollector(c, "")
		res, err := col.Cycle(context.Background(), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		names := map[string]float64{}
		for _, s := range res.Samples {
			names[s.Name] = max(names[s.Name], s.Value)
		}
		for _, n := range []string{"sanset_powerflex_volume_read_latency_ms", "sanset_powerflex_pool_capacity_bytes", "sanset_powerflex_sds_disk_write_latency_ms", "sanset_powerflex_pool_rebuild_bytes_per_second"} {
			if _, ok := names[n]; !ok {
				t.Fatalf("system %d: no %s", idx, n)
			}
		}
		rebuilding := idx == 2
		if (names["sanset_powerflex_pool_rebuild_bytes_per_second"] > 0) != rebuilding || (inv.Pools[0].Health.DegradedBytes > 0) != rebuilding {
			t.Fatalf("system %d: rebuild %v degraded %d", idx, names["sanset_powerflex_pool_rebuild_bytes_per_second"], inv.Pools[0].Health.DegradedBytes)
		}
		if rebuilding && names["sanset_powerflex_volume_read_latency_ms"] < 3 {
			t.Fatalf("rebuilding system: volume latency %v ms", names["sanset_powerflex_volume_read_latency_ms"])
		}
		srv.Close()
	}
}

// A system upgraded from 4.6 to 5.x while SANset runs: the cycle after the
// upgrade sees the old call refused and reads the inventory again, so the
// cycle after that has 5.x numbers (not up to an hour later).
func TestSimPowerFlexUpgradeToGen2(t *testing.T) {
	t.Setenv("SIM_PW", "x")
	old, upg := New(Small, 1), New(Small, 1)
	upg.PFGen2 = "all"
	var h atomic.Value
	h.Store(old.PowerFlex(1))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.Load().(http.Handler).ServeHTTP(w, r) }))
	defer srv.Close()
	src := config.Source{Name: "pf", Type: config.TypePowerFlex, URL: srv.URL, Username: "ro", PasswordEnv: "SIM_PW"}
	src.Budget = config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}
	src.Interval.Duration = 5 * time.Minute
	c, err := powerflex.New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := powerflex.NewCollector(c, "")
	now := time.Now()
	if r, err := col.Cycle(context.Background(), now); err != nil || r.Inventory == nil || r.Inventory.Gen2 {
		t.Fatalf("before: %v %+v", err, r.Inventory)
	}
	h.Store(upg.PowerFlex(1))
	if _, err := col.Cycle(context.Background(), now.Add(5*time.Minute)); err == nil || !strings.Contains(err.Error(), "GenType EC") {
		t.Fatalf("upgrade cycle: %v", err)
	}
	r, err := col.Cycle(context.Background(), now.Add(10*time.Minute))
	if err != nil || r.Inventory == nil || !r.Inventory.Gen2 || len(r.Samples) == 0 {
		t.Fatalf("after: %v %+v samples %d", err, r.Inventory, len(r.Samples))
	}
}
