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

// The browser demo shows every new piece: triage, an expiring source
// certificate, protection gaps and a source answer change.
func TestDemoTriageExpiryDrift(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	dm := &demo.Metrics{E: e, Sources: []demo.Source{{Type: "unisphere", Name: "unis03"}, {Type: "ucs", Name: "ucs-central"}}}
	vm := httptest.NewServer(dm)
	t.Cleanup(vm.Close)
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	s := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}
	h := s.Handler()
	snap, _ := snaps.Get()
	fs, _ := snap.Findings(context.Background(), "")
	s.SetTriage(demo.Triage(e, fs, time.Now()))
	s.SetExpiries(demo.Expiries(time.Now()))

	var ex expiryResp
	if code := get(t, h, "/api/expiries", &ex); code != 200 {
		t.Fatalf("expiries %d", code)
	}
	var ucs, lic bool
	for _, it := range ex.Items {
		ucs = ucs || it.Name == "ucs-central" && it.DaysLeft == 20 && it.Level == "warn"
		lic = lic || it.Manual && it.Level == "crit"
	}
	if !ucs || !lic {
		t.Fatalf("expiries %+v", ex.Items)
	}
	var ck checksResp
	get(t, h, "/api/checks", &ck)
	var drift *checkRow
	for i := range ck.Checks {
		if ck.Checks[i].ID == driftCheckID {
			drift = &ck.Checks[i]
		}
	}
	if drift == nil || drift.Open != 1 {
		t.Fatalf("drift check %+v", drift)
	}
	if ck.Acked == 0 || ck.Muted == 0 {
		t.Errorf("demo triage: acked %d muted %d", ck.Acked, ck.Muted)
	}
	var df struct{ Rows []findingRow }
	get(t, h, "/api/checks/"+driftCheckID, &df)
	if len(df.Rows) != 1 || !strings.Contains(df.Rows[0].Detail, "dropped field metric_instances.metrics.PercentBusy used by SANset") {
		t.Fatalf("drift rows %+v", df.Rows)
	}
	var pr protResp
	if code := get(t, h, "/api/protection", &pr); code != 200 || pr.Total == 0 || len(pr.Owners) == 0 {
		t.Fatalf("protection %d: total %d owners %d not checked %v", code, pr.Total, len(pr.Owners), pr.NotChecked)
	}
	var tr triageResp
	get(t, h, "/api/triage", &tr)
	if len(tr.Windows) < 1 || tr.Windows[0].State != "active" || len(tr.Audit) < 3 {
		t.Fatalf("triage %+v", tr)
	}
	var b Brief
	if code := get(t, h, "/api/brief", &b); code != 200 || len(b.Expiring) == 0 {
		t.Fatalf("brief %d expiring %+v", code, b.Expiring)
	}
	t.Logf("protection: %v; brief: %s", pr.Counts, b.Headline)
}
