package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

func whatIfDemo(t *testing.T) (*Server, *demo.Estate) {
	t.Helper()
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 400, VMs: 3000})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	// The demo's hot spots (the RAC group's RMAN backup) start at Incident and
	// run until now. What if adds a group's load at each hour of the week, so
	// the move only overloads the target when the backup overlaps the target's
	// own working-day peak: start it at the last working day's 11:00 (local,
	// as the demo's week shape), not 50 minutes ago, or the verdict depends on
	// the hour the test runs (it failed every evening).
	vm := httptest.NewServer(&demo.Metrics{E: e, Incident: lastWorkday11(time.Now())})
	t.Cleanup(vm.Close)
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	return &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}, e
}

// lastWorkday11 is the latest Monday-Friday 11:00 local before now.
func lastWorkday11(now time.Time) time.Time {
	d := time.Date(now.Year(), now.Month(), now.Day(), 11, 0, 0, 0, time.Local)
	for !d.Before(now) || d.Weekday() == time.Saturday || d.Weekday() == time.Sunday {
		d = d.AddDate(0, 0, -1)
	}
	return d
}

func postWhatIf(t *testing.T, s *Server, req WhatIfReq) (int, *WhatIfResp, string) {
	t.Helper()
	b, _ := json.Marshal(req)
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, jsonReq("POST", "/api/whatif", bytes.NewReader(b)))
	var out WhatIfResp
	json.Unmarshal(rr.Body.Bytes(), &out)
	return rr.Code, &out, rr.Body.String()
}

func TestWhatIfDemo(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	s, e := whatIfDemo(t)
	ex := e.WhatIfExamples()
	req := func(i int) WhatIfReq {
		x := ex[i]
		return WhatIfReq{Objects: x.Objects, Action: x.Action, Target: x.Target, Cluster: x.Cluster, Factor: x.Factor, IOPS: x.IOPS, MBs: x.MBs, SizeGB: x.SizeGB}
	}

	// Move SG_ORA_RAC: the target's front end goes over, the source's gets lighter.
	code, r, body := postWhatIf(t, s, req(0))
	if code != 200 || r.Verdict != "over" || !strings.Contains(r.VerdictText, "FE ") {
		t.Fatalf("move: %d %s", code, body)
	}
	if !strings.Contains(r.VerdictText, "First zone the hosts to") { // the move's next step reads with the verdict
		t.Errorf("move verdict misses the zoning step: %s", r.VerdictText)
	}
	var tgtBad, srcDown, pools int
	for _, x := range r.Rows {
		switch {
		case x.Kind == "pool":
			pools++
		case x.Side == "target" && (x.Kind == "fedir" || x.Kind == "feport") && x.State == "bad":
			tgtBad++
		case x.Side == "source" && x.Kind == "fedir" && x.After != nil && *x.After < *x.Before:
			srcDown++
		}
	}
	if tgtBad == 0 || srcDown == 0 || pools != 2 || len(r.Arrays) != 2 || len(r.Objects) != 1 || r.Objects[0].PeakIOPS == nil {
		t.Errorf("move rows: target bad %d, source lighter %d, pools %d, arrays %d: %s", tgtBad, srcDown, pools, len(r.Arrays), body)
	}

	// Placement: the cluster's own (zoned) array comes first.
	code, r, body = postWhatIf(t, s, req(1))
	if code != 200 || len(r.Placement) < 5 || r.Placement[0].Fit != "both" || r.Placement[0].Platform != "powermax" || r.Verdict == "unknown" {
		t.Fatalf("placement: %d %s", code, body)
	}

	// Scale: capacity unchanged, busy up on the same array.
	code, r, body = postWhatIf(t, s, req(2))
	if code != 200 || len(r.Rows) == 0 {
		t.Fatalf("scale: %d %s", code, body)
	}
	for _, x := range r.Rows {
		if x.Kind == "fedir" && (x.Side != "same" || x.After == nil || *x.After <= *x.Before) {
			t.Errorf("scale row %+v", x)
		}
		if x.Kind == "pool" && *x.After != *x.Before {
			t.Errorf("scale changed capacity: %+v", x)
		}
	}

	// A VM resolves to its storage group.
	var rac string
	for _, v := range e.VMs {
		if v.Group == "SG_ORA_RAC" {
			rac = v.Name
			break
		}
	}
	code, r, body = postWhatIf(t, s, WhatIfReq{Objects: []string{"vm:" + rac}, Action: "scale", Factor: 1.2})
	if code != 200 || len(r.Resolved) == 0 || len(r.Objects) == 0 || !slices.ContainsFunc(r.Objects, func(o WIObjectLoad) bool { return o.Name == "SG_ORA_RAC" }) {
		t.Errorf("vm: %d %s", code, body)
	}

	for _, bad := range []WhatIfReq{
		{Objects: []string{"SG_ORA_RAC"}, Action: "explode"},
		{Objects: []string{"SG_ORA_RAC"}, Action: "scale", Factor: 5},
		{Objects: []string{"SG_ORA_RAC"}, Action: "move"},
		{Objects: []string{"SG_NOPE_NOPE"}, Action: "scale"},
		{Objects: []string{"SG_ORA_RAC"}, Action: "move", Target: "999999999999"},
		{Action: "new"},
	} {
		if code, _, body := postWhatIf(t, s, bad); code != 400 {
			t.Errorf("%+v: %d %s", bad, code, body)
		}
	}

	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest("GET", "/api/whatif/options?q=ORA_R", nil))
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), "SG_ORA_RAC") {
		t.Errorf("options: %d %s", rr.Code, rr.Body.String())
	}
}
