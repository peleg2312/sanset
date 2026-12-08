package sim

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/ocp"
)

// TestSimThanos reads PVC fullness from the simulated cluster's Thanos
// querier through the real OpenShift collector: every bound claim reports
// used and capacity, some nearly full, some 1 TiB and barely used.
func TestSimThanos(t *testing.T) {
	e := New(Small, 1)
	t.Setenv("SIM_PW", "x")
	srv := httptest.NewServer(e.OpenShift(0))
	defer srv.Close()
	c, err := ocp.New(config.Source{Name: "ocp-1", Type: config.TypeOCP, URL: srv.URL, PasswordEnv: "SIM_PW",
		Budget: config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}, OCP: config.OCPOptions{ThanosURL: srv.URL}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := ocp.NewCollector(c, t.TempDir()).Cycle(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	used, capa := map[string]float64{}, map[string]float64{}
	for _, s := range r.Perf {
		k := ""
		for _, l := range s.Labels {
			k += l.Value + "/"
		}
		if s.Name == "sanset_pvc_used_bytes" {
			used[k] = s.Value
		} else {
			capa[k] = s.Value
		}
	}
	bound := 0
	for p := 0; p < e.Scale.PVsPerOCP; p++ {
		if p%50 != 0 {
			bound++
		}
	}
	if len(used) != bound || len(capa) != bound {
		t.Fatalf("%d used, %d capacity, want %d bound claims", len(used), len(capa), bound)
	}
	var full, empty int
	for k, u := range used {
		switch f := u / capa[k]; {
		case f >= 0.9:
			full++
		case f < 0.05 && capa[k] >= 1<<40:
			empty++
		}
	}
	if full == 0 || empty == 0 {
		t.Errorf("%d nearly full, %d big and barely used: want some of each", full, empty)
	}
}
