package api

import (
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestIgnoredBy(t *testing.T) {
	rules := []config.CheckIgnore{
		{Check: "host_single_hba", Object: "vc-a/esx-lab-*", Reason: "lab hosts"},
		{Check: "zone_no_target", Object: "A/z_old", Reason: "kept for the move"},
		{Check: "*", Object: "vc-b/esx-01", Reason: "being retired"},
	}
	for _, tc := range []struct {
		check, object string
		want          bool
	}{
		{"host_single_hba", "vc-a/esx-lab-03", true},
		{"host_single_hba", "vc-a/esx-prod-03", false},
		{"host_one_fabric", "vc-a/esx-lab-03", false}, // other check
		{"zone_no_target", "A/z_old", true},
		{"zone_no_target", "B/z_old", false},
		{"hba_speed_mismatch", "vc-b/esx-01", true}, // any check
	} {
		got := ignoredBy(rules, topology.Finding{Check: tc.check, Object: tc.object}) != nil
		if got != tc.want {
			t.Errorf("%s %s: ignored %v, want %v", tc.check, tc.object, got, tc.want)
		}
	}
}

// The checks summary is built once per snapshot and ignore rules: a rule
// change is seen at once, an unchanged one is served from the cache.
func TestChecksCached(t *testing.T) {
	snaps := &Snapshots{}
	if err := snaps.LoadFile(fixtureDB(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	srv := &Server{Snaps: snaps}
	h := srv.Handler()
	var a checksResp
	if code := get(t, h, "/api/checks", &a); code != 200 {
		t.Fatalf("checks: %d", code)
	}
	if a.Open == 0 {
		t.Fatal("fixture has no findings to ignore")
	}
	var first *topology.Finding
	for _, c := range a.Checks {
		if c.Open > 0 {
			var fs struct{ Rows []topology.Finding }
			get(t, h, "/api/checks/"+c.ID, &fs)
			first = &fs.Rows[0]
			break
		}
	}
	srv.checksCache.mu.Lock()
	cached := len(srv.checksCache.val)
	srv.checksCache.mu.Unlock()
	if cached == 0 {
		t.Fatal("summary not cached")
	}
	var again checksResp
	get(t, h, "/api/checks", &again)
	if again.Open != a.Open {
		t.Fatalf("cached answer differs: %d open, was %d", again.Open, a.Open)
	}

	srv.SetCheckIgnores([]config.CheckIgnore{{Check: first.Check, Object: first.Object, Reason: "test"}})
	var b checksResp
	get(t, h, "/api/checks", &b)
	if b.Ignored != a.Ignored+1 || b.Open != a.Open-1 {
		t.Fatalf("after ignoring one: open %d ignored %d, was %d %d", b.Open, b.Ignored, a.Open, a.Ignored)
	}
	var ign struct{ Total int }
	get(t, h, "/api/checks/"+first.Check+"?ignored=1", &ign)
	if ign.Total != 1 {
		t.Errorf("ignored findings of %s: %d, want 1", first.Check, ign.Total)
	}
}
