package api

import (
	"context"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

func TestParsePlan(t *testing.T) {
	n := &topology.PlanNames{
		Hosts:    map[string][]string{"esx-r07-15": {"vc1/esx-r07-15"}, "esx-r07-16": {"vc1/esx-r07-16"}},
		Clusters: map[string][]string{"vdi-a": {"vc1/esx-r07-15", "vc1/esx-r07-16"}},
		Switches: map[string]string{"mds-a-03": "mds-a-03"}, Fabric: map[string]string{"mds-a-03": "A"},
		Fabrics: map[string]string{"a": "A", "b": "B"}, Domains: map[string]string{"ucs-dc1": "ucs-dc1"},
	}
	naa := "60000970000197901234533030303031"
	steps := parsePlan("CHG-48213, Tue 22:00\n1. Replace SFP on MDS-A-03 fc1/12\n2) Reboot esx-r07-15/16 for BIOS\n"+
		"- Remove the old LUNs:\nnaa."+naa+"\n6000097000019790123453303030303A\n4. Move SG_SQL_PRD to FA-3D\n5. Upgrade ucs-dc1 FI-B\n"+
		"6. Patch all hosts in cluster VDI-A\n7. NX-OS on fabric B\nfc2/1 reseat\n", n)
	want := []struct {
		action string
		kinds  string
		n      int
	}{{"down", "port", 1}, {"down", "host", 2}, {"remove", "lun", 2}, {"other", "", 0}, {"down", "fi", 1}, {"down", "cluster", 1}, {"down", "fabric", 1}, {"down", "", 0}}
	if len(steps) != len(want) {
		t.Fatalf("got %d steps: %+v", len(steps), steps)
	}
	for i, w := range want {
		st := steps[i]
		if st.Action != w.action || len(st.Targets) != w.n || (w.n > 0 && st.Targets[0].Kind != w.kinds) || st.N != i+1 {
			t.Errorf("step %d: %+v, want %+v", i+1, st, w)
		}
	}
	if steps[0].Targets[0].Value != "mds-a-03/fc1/12" || steps[4].Targets[0].Value != "ucs-dc1/B" || steps[2].Targets[0].Value != naa {
		t.Errorf("values: %+v %+v %+v", steps[0].Targets, steps[4].Targets, steps[2].Targets)
	}
	if len(steps[7].Unknown) != 1 {
		t.Errorf("port without a switch: %+v", steps[7])
	}
}

func TestCheckPlan(t *testing.T) {
	s, h := aiDemo(t)
	ctx := context.Background()
	tt, _ := s.Snaps.Get()
	var lunNAA string
	rows, _, _ := tt.ListLUNs(ctx, topology.LUNFilter{Kind: "datastore"}, topology.Page{Limit: 1})
	if len(rows) > 0 {
		lunNAA = rows[0].NAA
	}
	out, err := s.CheckPlan(ctx, "1. Firmware on mds-a-03\n2. Firmware on mds-a-01\n3. Firmware on mds-b-01\n"+
		"4. Reboot esx-r07-15 and esx-r07-16\n5. Remove LUN "+lunNAA+"\n6. Move SG_SQL_PRD to FA-3D\n7. Reboot all hosts in cluster vdi-a at once\n")
	if err != nil {
		t.Fatal(err)
	}
	v := func(i int) string { return out.Steps[i].Verdict }
	if len(out.Steps) != 7 || v(0) != "stop" || v(1) != "safe" || v(2) != "safe" || v(3) != "check" || v(4) != "stop" || v(5) != "unknown" || v(6) != "stop" {
		for _, c := range out.Steps {
			t.Logf("%d %s %s: %s", c.N, c.Text, c.Verdict, c.Finding)
		}
		t.Fatalf("verdicts wrong")
	}
	if out.Steps[0].VMsTotal == 0 || !strings.Contains(out.Steps[0].Finding, "vdi-a-") {
		t.Errorf("mds-a-03 cuts esx-r07-15 (fabric B HBA logged out): %+v", out.Steps[0])
	}
	if !strings.Contains(out.Steps[3].Finding, "esx-r07-15") {
		t.Errorf("host step should name the host missing a path: %s", out.Steps[3].Finding)
	}
	if out.Together == nil || out.Together.Verdict != "stop" || out.Together.VMsTotal == 0 {
		t.Errorf("mds-a-01 and mds-b-01 together: %+v", out.Together)
	}
	if len(out.Summary) < 3 || out.ParsedBy != "sanset" {
		t.Errorf("summary: %q by %s", out.Summary, out.ParsedBy)
	}
	var resp PlanResp
	if code := post(t, h, "/api/plan/check", map[string]string{"Text": "reboot esx-r07-16"}, &resp); code != 200 || len(resp.Steps) != 1 {
		t.Errorf("POST: %d %+v", code, resp)
	}
	if code := post(t, h, "/api/plan/check", map[string]string{"Text": " "}, nil); code != 400 {
		t.Errorf("empty plan: %d", code)
	}
	// With a model, its steps are resolved against the estate.
	s.AI = NewAssistant(&fakeModel{})
	out, err = s.CheckPlan(ctx, "whatever")
	if err != nil || out.ParsedBy != "fake" || len(out.Steps) != 1 || len(out.Steps[0].Targets) != 1 || len(out.Steps[0].Unknown) != 1 || out.Steps[0].Verdict != "check" {
		t.Fatalf("model plan: %+v %v", out, err)
	}
}
