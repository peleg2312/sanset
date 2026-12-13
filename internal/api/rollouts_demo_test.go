package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/badchange"
	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// The demo plants two rollouts: NX-OS on 6 of the 8 switches on 9.3(9) (healthy; four stay on 8.4(2c)) and an
// ESXi build on cluster WEB-PROD with more path flaps (stop).
func TestDemoRollouts(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate with history")
	}
	sc := demo.Scale{VCenters: 3, Hosts: 400, VMs: 3000}
	db := filepath.Join(t.TempDir(), "topology.db")
	now := time.Now().Truncate(time.Minute)
	for _, p := range demo.Past(now) {
		past := demo.Build(sc)
		p.Shape(past)
		past.Inputs.At = p.At
		if _, err := topology.Build(context.Background(), db, past.Exports, past.Inputs); err != nil {
			t.Fatal(err)
		}
	}
	e := demo.Build(sc)
	e.Inputs.At = now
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
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}
	h := srv.Handler()
	var res rolloutsResp
	if code := get(t, h, "/api/rollouts", &res); code != 200 {
		t.Fatalf("rollouts: %d", code)
	}
	by := map[string]badchange.Rollout{}
	for _, r := range res.Rollouts {
		by[r.Component] = r
		t.Logf("%s %s -> %s: %d of %d, %s", r.Component, r.From, r.To, r.Upgraded, r.Total, r.Reason)
	}
	nx, esx := by["NX-OS"], by["ESXi"]
	if nx.Upgraded != 6 || nx.Total != 8 || nx.Verdict != badchange.Fine {
		t.Errorf("NX-OS rollout: %d of %d, %s", nx.Upgraded, nx.Total, nx.Reason)
	}
	if esx.Verdict != badchange.Stop || !strings.Contains(esx.Reason, "path flaps") || esx.From != "8.0U3b" || esx.To != "8.0U3c" {
		t.Errorf("ESXi rollout: %+v", esx.Reason)
	}
	if res.Stops != 1 || len(res.Errors) > 0 {
		t.Errorf("stops %d, errors %v", res.Stops, res.Errors)
	}
	var note map[string]string
	if code := post(t, h, "/api/rollouts/note", map[string]string{"ID": esx.ID}, &note); code != 200 || !strings.HasPrefix(note["Note"], "Stop the ESXi") {
		t.Errorf("note: %d %v", code, note)
	}
}
