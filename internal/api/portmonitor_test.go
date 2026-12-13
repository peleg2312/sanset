package api

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/topology"
)

// The demo estate's switch configs carry Cisco's sample policies with a few
// gaps per fabric (mds.samplePortMonitor): the audit finds them, the health
// check lists them, and the MCP tool answers.
func TestDemoPortMonitorAudit(t *testing.T) {
	e := demo.Build(demo.Scale{VCenters: 2, Hosts: 64, VMs: 300})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	srv := &Server{Snaps: snaps}
	h := srv.Handler()

	var all pmonResp
	if code := get(t, h, "/api/fabric/portmonitor", &all); code != 200 || !all.Available || len(all.Switches) != 12 || len(all.Reference) < 15 {
		t.Fatalf("audit %d: available %v switches %d ref %d note %q", code, all.Available, len(all.Switches), len(all.Reference), all.Note)
	}
	by := map[string]map[string]bool{} // switch -> kinds
	for _, f := range all.Findings {
		if by[f.Switch] == nil {
			by[f.Switch] = map[string]bool{}
		}
		by[f.Switch][f.Kind] = true
		if f.Kind != mds.PMonMajority && f.Kind != mds.PMonTwin && f.Kind != mds.PMonImplicit && len(f.Fix) == 0 && f.Kind != mds.PMonEdgeCore && f.Kind != mds.PMonUnknown {
			t.Errorf("%s %s has no fix lines", f.Switch, f.Kind)
		}
	}
	for sw, kind := range map[string]string{
		"mds-a-02": mds.PMonNoPolicy,      // core policy not activated
		"mds-a-05": mds.PMonSlowportOff,   // slowport-monitor off on core
		"mds-b-03": mds.PMonPortguardDown, // errordisable on core credit-loss-reco (and the drift)
		"mds-b-06": mds.PMonMissing,       // txwait not monitored on edge
	} {
		if !by[sw][kind] {
			t.Errorf("%s: no %s finding (%v)", sw, kind, by[sw])
		}
	}
	if !by["mds-b-03"][mds.PMonLooser] {
		t.Errorf("mds-b-03 drift: no looser finding (%v)", by["mds-b-03"])
	}
	if by["mds-a-03"][mds.PMonNoPolicy] || by["mds-a-03"][mds.PMonPortguardDown] || by["mds-a-03"][mds.PMonSlowportOff] {
		t.Errorf("mds-a-03 should be clean of the deliberate gaps: %v", by["mds-a-03"])
	}
	if all.Counts["crit"] < 2 {
		t.Errorf("counts %v", all.Counts)
	}

	var one pmonResp
	get(t, h, "/api/fabric/portmonitor?switch=mds-b-03&severity=crit", &one)
	if len(one.Switches) != 1 || one.Detail == nil || one.Detail.Config == nil || len(one.Detail.Config.Policies) != 2 {
		t.Fatalf("one switch: %+v", one.Switches)
	}
	for _, f := range one.Findings {
		if f.Severity != "crit" || f.Switch != "mds-b-03" {
			t.Errorf("filter leaked %+v", f)
		}
	}
	if len(one.Findings) == 0 || !strings.Contains(strings.Join(one.Findings[0].Fix, "\n"), "counter credit-loss-reco") {
		t.Errorf("crit finding with fix: %+v", one.Findings)
	}
	var fb pmonResp
	get(t, h, "/api/fabric/portmonitor?fabric=b", &fb)
	if len(fb.Switches) != 6 {
		t.Errorf("fabric B: %d switches", len(fb.Switches))
	}

	// Health check entry.
	ctx := context.Background()
	ref, err := snaps.Acquire()
	if err != nil {
		t.Fatal(err)
	}
	defer ref.Release()
	res, err := ref.Snap.CheckResults(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range res {
		if c.ID == "mds_port_monitor" {
			found = c.Ran && c.Findings >= 4
			if !found {
				t.Errorf("check: ran %v findings %d note %q", c.Ran, c.Findings, c.Note)
			}
		}
	}
	if !found {
		t.Error("no mds_port_monitor check")
	}

	// MCP tool.
	out, isErr, err := srv.RunTool(ctx, "port_monitor_audit", map[string]any{"switch": "mds-a-02"})
	if err != nil || isErr {
		t.Fatalf("tool: %v %v", err, isErr)
	}
	if !strings.Contains(out, mds.PMonNoPolicy) {
		t.Errorf("tool answer lacks the finding: %.300s", out)
	}
}
