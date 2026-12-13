package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestDemoHeadroomAndPatterns: on the site-scale demo estate the headroom page
// has directors with rising trends and room for more hosts, the heatmap has
// pool, FE port and write-pending rows, the nightly backup groups show as a
// recurring pattern, and cached answers come back within the page budget.
func TestDemoHeadroomAndPatterns(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Full)
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	vm := httptest.NewServer(&demo.Metrics{E: e})
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()

	var hr headroomResp
	start := time.Now()
	if code := get(t, h, "/api/capacity/headroom", &hr); code != 200 {
		t.Fatalf("headroom: %d", code)
	}
	cold := time.Since(start)
	if len(hr.Errors) > 0 {
		t.Fatalf("errors %v", hr.Errors)
	}
	for _, k := range []string{"director", "port", "node", "aggr", "pool"} {
		if hr.Kinds[k] == 0 {
			t.Errorf("no %s rows (kinds %v, not read %v)", k, hr.Kinds, hr.NotRead)
		}
	}
	trend, hosts := 0, 0
	var dirs headroomResp
	get(t, h, "/api/capacity/headroom?kind=director&limit=500", &dirs)
	for _, r := range dirs.Rows {
		if r.GrowthPerMonth != nil && r.DaysLeft != nil {
			trend++
		}
		if r.MoreHosts != nil {
			hosts++
		}
	}
	if trend == 0 || hosts == 0 {
		t.Errorf("directors: %d with a trend and days, %d with room for hosts, of %d", trend, hosts, len(dirs.Rows))
	}
	if len(hr.Arrays) == 0 || len(hr.Text) == 0 {
		t.Errorf("no array summary: %+v %v", hr.Arrays, hr.Text)
	}
	start = time.Now()
	get(t, h, "/api/capacity/headroom?kind=port&sort=-busy&offset=50&limit=50", &hr)
	if warm := time.Since(start); warm > 300*time.Millisecond {
		t.Errorf("cached headroom page took %v (cold %v)", warm, cold)
	}

	var hm heatmapResp
	for _, k := range []string{"pool", "port"} {
		get(t, h, "/api/heatmap?range=24h&kind="+k, &hm)
		if hm.Total == 0 {
			t.Errorf("heatmap kind=%s: no rows (errors %v)", k, hm.Errors)
		}
	}
	get(t, h, "/api/heatmap?range=24h&mode=wp", &hm)
	if hm.Mode != "wp" || hm.Total == 0 {
		t.Errorf("write pending: %d rows, notes %v", hm.Total, hm.Notes)
	}

	var p heatPatternsResp
	start = time.Now()
	if code := get(t, h, "/api/heatmap/patterns?limit=200", &p); code != 200 {
		t.Fatalf("patterns: %d", code)
	}
	t.Logf("headroom cold %v; patterns cold %v, %d rows checked, %d patterns", cold, time.Since(start), p.Checked, p.Total)
	for _, x := range p.Patterns[:min(6, len(p.Patterns))] {
		t.Logf("%s %s %s %s: %s (%d weeks, %.1f vs %.1f ms) %s", x.Platform, x.Kind, x.Array, x.Name, x.When, x.Weeks, x.PeakMs, x.NormalMs, x.Note)
	}
	backup := false
	for _, x := range p.Patterns {
		backup = backup || strings.HasPrefix(x.Name, "SG_BACKUP") && strings.HasPrefix(x.When, "every day ") && x.Note != ""
	}
	if !backup {
		t.Errorf("no nightly backup window among %d patterns: %+v", p.Total, p.Patterns[:min(5, len(p.Patterns))])
	}
	start = time.Now()
	get(t, h, "/api/heatmap/patterns?platform=powermax", &p)
	if warm := time.Since(start); warm > 300*time.Millisecond {
		t.Errorf("cached patterns took %v", warm)
	}
}
