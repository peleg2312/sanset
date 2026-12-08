package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/topology"
)

// A cause that spans sites (one fabric cause for the slow drain at both
// sites) counts and lists only the picked site's VMs, and each site's
// SlowTotal holds all its slow VMs (also one with no cause named), so the
// sites add up to "all sites".
func TestEstateAtSplitsCauses(t *testing.T) {
	ctx := context.Background()
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Sites: []config.Site{{Name: "maof", Match: []string{"vc-a"}}, {Name: "fn", Match: []string{"vc-b"}}}}
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(ctx, db, ex, topology.Inputs{Sites: cfg.SiteRules()}); err != nil {
		t.Fatal(err)
	}
	snap, err := topology.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	e := &Estate{
		Causes: []Cause{
			{Key: "fabric:slow-drain", Kind: "fabric", VMs: []string{"vc-a/x", "vc-b/y", "vc-b/z"}, Count: 3, byVC: map[string]int{"vc-a": 1, "vc-b": 2}},
			{Key: "host:vc-b/h1", Kind: "host", VMs: []string{"vc-b/w"}, Count: 1, byVC: map[string]int{"vc-b": 1}},
		},
		SlowTotal: 5,
		slowByVC:  map[string]int{"vc-a": 1, "vc-b": 4}, // one vc-b VM has no cause named
	}
	sum := 0
	for _, tc := range []struct {
		site         string
		causes, slow int
		fabric       int
	}{{"maof", 1, 1, 1}, {"fn", 2, 4, 2}} {
		got := estateAt(ctx, snap, e, tc.site)
		sum += got.SlowTotal
		if len(got.Causes) != tc.causes || got.SlowTotal != tc.slow {
			t.Errorf("%s: %d causes, %d slow; want %d, %d", tc.site, len(got.Causes), got.SlowTotal, tc.causes, tc.slow)
			continue
		}
		f := got.Causes[0]
		if f.Count != tc.fabric || len(f.VMs) != tc.fabric {
			t.Errorf("%s: fabric cause %d VMs %v, want %d of the site's", tc.site, f.Count, f.VMs, tc.fabric)
		}
	}
	if sum != e.SlowTotal {
		t.Errorf("sites add up to %d slow VMs, all sites %d", sum, e.SlowTotal)
	}
	if e.Causes[0].Count != 3 || len(e.Causes[0].VMs) != 3 {
		t.Errorf("the cached estate changed: %+v", e.Causes[0])
	}
}

// /api/problems and /api/health/scores with a site keep the hosts of its
// vCenters (and its systems); an unknown site is an error.
func TestHealthAt(t *testing.T) {
	ctx := context.Background()
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Sites: []config.Site{{Name: "maof", Match: []string{"vc-a"}}, {Name: "fn", Match: []string{"vc-b"}}}}
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(ctx, db, ex, topology.Inputs{Sites: cfg.SiteRules()}); err != nil {
		t.Fatal(err)
	}
	snap, err := topology.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	set := &healthSet{all: []*HealthScore{
		{Kind: hkHost, Name: "vc-a/esx1"}, {Kind: hkHost, Name: "vc-b/esx1"}, {Kind: hkPowerMax, Name: "000199999999"},
	}}
	for site, want := range map[string]int{"": 3, "maof": 1, "fn": 1} {
		got, err := healthAt(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/problems?site="+site, nil), snap, set)
		if err != nil || len(got.all) != want {
			t.Errorf("site %q: %d objects, %v; want %d", site, len(got.all), err, want)
		}
	}
	if _, err := healthAt(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/problems?site=nowhere", nil), snap, set); err == nil {
		t.Error("unknown site: no error")
	}
}
