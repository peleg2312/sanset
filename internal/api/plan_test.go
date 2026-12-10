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
	if len(out.Steps) != 7 || v(0) != "stop" || v(1) != "check" || v(2) != "check" || v(3) != "check" || v(4) != "stop" || v(5) != "unknown" || v(6) != "stop" {
		for _, c := range out.Steps {
			t.Logf("%d %s %s: %s", c.N, c.Text, c.Verdict, c.Finding)
		}
		t.Fatalf("verdicts wrong")
	}
	if out.Steps[0].VMsTotal == 0 || !strings.Contains(out.Steps[0].Finding, "vdi-a-") {
		t.Errorf("mds-a-03 cuts esx-r07-15 (fabric B HBA logged out): %+v", out.Steps[0])
	}
	// Every demo switch has ISLs and HBAs zoned across switches: lanes may pass through unseen.
	if !strings.Contains(out.Steps[1].Finding, "Transit:") || len(out.Caveats) == 0 || !strings.Contains(out.Caveats[0], "mds-a-01") {
		t.Errorf("mds-a-01 carries ISLs: %s / %q", out.Steps[1].Finding, out.Caveats)
	}
	if strings.Contains(out.Steps[1].Finding, "FSPF") {
		t.Errorf("the long transit note belongs in Caveats, once: %s", out.Steps[1].Finding)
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

func TestParsePlanArraySide(t *testing.T) {
	n := &topology.PlanNames{
		Switches: map[string]string{"mds-a01": "mds-a01"}, Fabric: map[string]string{"mds-a01": "A"},
		Arrays:     map[string]bool{"000120000001": true, "000120000002": true},
		ArrayPorts: map[string][]string{"FA-2D:4": {"000120000001", "000120000002"}, "FA-1D:4": {"000120000001", "000120000002"}, "FA-3D:4": {"000120000002"}},
		Targets:    map[string]bool{"20:01:00:a0:98:5a:00:40": true},
	}
	for _, tc := range []struct {
		line, kind, value, unknown string
	}{
		{"shut mds-a01 fc11/45", "port", "mds-a01/fc11/45", ""},
		{"shut mds-a01 port-channel1", "port", "mds-a01/port-channel1", ""},
		{"shut port-channel 2 on mds-a01", "port", "mds-a01/port-channel2", ""},
		{"disable port FA-2D:4 on array 000120000001", "arrayport", "000120000001/FA-2D:4", ""},
		{"disable port FA-3D:4", "arrayport", "000120000002/FA-3D:4", ""},
		{"disable port FA-2D:4", "", "", "FA-2D:4 (on which array? 2 have it)"},
		{"reboot director 1D on array 000120000001", "director", "000120000001/1D", ""},
		{"reboot director FA-1D on 000120000002", "director", "000120000002/FA-1D", ""},
		{"swap SFP of 20:01:00:a0:98:5a:00:40", "arrayport", "20:01:00:a0:98:5a:00:40", ""},
		{"move SG_SQL_PRD to FA-3D", "", "", ""},
		{"power off array 000120000001", "array", "000120000001", ""},
		{"shut down PowerMax 000120000002 for the move", "array", "000120000002", ""},
		{"upgrade code on 000120000001", "", "", ""},
		{"power off array 999999999999", "", "", ""},
		{"power off array 0001", "array", "000120000001", ""},
		{"power off array 20000002", "array", "000120000002", ""},
		{"power off array 0003", "", "", "array serial 0003 is short and no array SANset reads ends with it"},
	} {
		steps := parsePlan(tc.line, n)
		if len(steps) != 1 {
			t.Errorf("%q: %d steps", tc.line, len(steps))
			continue
		}
		st := steps[0]
		got := PlanTarget{}
		if len(st.Targets) > 0 {
			got = st.Targets[0]
		}
		if got != (PlanTarget{tc.kind, tc.value}) || len(st.Targets) > 1 || strings.Join(st.Unknown, ";") != tc.unknown {
			t.Errorf("%q: %+v unknown %q", tc.line, st.Targets, st.Unknown)
		}
	}
}

// Shutting a switch port that carries an array port is never "safe" when
// hosts are zoned to it, and a misspelled name is not found.
func TestCheckPlanArrayPort(t *testing.T) {
	s, h := aiDemo(t)
	ctx := context.Background()
	tt, _ := s.Snaps.Get()
	ports, err := tt.FabricPorts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var p topology.FabricPort
	for _, fp := range ports {
		if fp.Array != "" && fp.Zoned {
			p = fp
			break
		}
	}
	if p.Array == "" {
		t.Fatal("no zoned array port in the demo")
	}
	out, err := s.CheckPlan(ctx, "1. shut "+p.Switch+" "+p.Port+"\n2. reboot director "+strings.SplitN(p.ArrayPort, ":", 2)[0]+" on array "+p.Array+"\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range out.Steps {
		if c.Verdict == "safe" && strings.Contains(c.Finding, "No VM path") || c.OnePath+c.VMsTotal == 0 {
			t.Errorf("step %d %q: %s %s (%+v)", c.N, c.Text, c.Verdict, c.Finding, c.Targets)
		}
	}
	var im map[string]any
	if code := get(t, h, "/api/impact?kind=arrayport&value="+p.Array+"/"+p.ArrayPort, &im); code != 200 || im["LoseRedundancyCount"].(float64)+im["LoseAccessCount"].(float64) == 0 {
		t.Errorf("array port impact: %d %v", code, im["Target"])
	}
	for _, q := range []string{"kind=switch&value=mds-zz", "kind=host&value=vc-x/nohost", "kind=director&value=" + p.Array + "/9H"} {
		if code := get(t, h, "/api/impact?"+q, nil); code != 404 {
			t.Errorf("%s: %d, want 404", q, code)
		}
	}
	if code := get(t, h, "/api/impact?kind=director&value=1D", nil); code != 400 {
		t.Errorf("director without array: %d, want 400", code)
	}
	if code := get(t, h, "/api/flows/luns?switch="+p.Switch, nil); code != 400 {
		t.Errorf("flows/luns without port: %d, want 400", code)
	}
}

func TestParsePlanLooseNames(t *testing.T) {
	n := &topology.PlanNames{
		Switches: map[string]string{"mds-a01": "mds-a01", "mds-b01": "mds-b01", "mds_c01": "mds_c01", "mdsc01": "mdsc01"},
		Fabric:   map[string]string{"mds-a01": "A"},
		Hosts:    map[string][]string{"esx-r07-15": {"vc1/esx-r07-15"}, "esxr0716": {"vc1/esxr0716"}},
		Clusters: map[string][]string{"vdi-a": {"vc1/esx-r07-15"}},
	}
	for _, tc := range []struct{ line, kind, value, unknown string }{
		{"Reboot mds-a-01", "switch", "mds-a01", ""},
		{"Reboot MDS_A_01", "switch", "mds-a01", ""},
		{"Replace SFP on mds-a-01 fc1/12", "port", "mds-a01/fc1/12", ""},
		{"Reboot esx_r07_15", "host", "vc1/esx-r07-15", ""},
		{"Reboot esx-r07-16", "host", "vc1/esxr0716", ""},
		{"Reboot mds-c-01", "", "", "mds-c-01 (which one? mds_c01, mdsc01)"},
		{"Reboot mds-z-09", "", "", ""},
	} {
		steps := parsePlan(tc.line, n)
		if len(steps) != 1 {
			if tc.kind == "" && tc.unknown == "" && len(steps) == 0 {
				continue
			}
			t.Errorf("%q: %d steps", tc.line, len(steps))
			continue
		}
		got := PlanTarget{}
		if len(steps[0].Targets) > 0 {
			got = steps[0].Targets[0]
		}
		if got != (PlanTarget{tc.kind, tc.value}) || strings.Join(steps[0].Unknown, ";") != tc.unknown {
			t.Errorf("%q: %+v unknown %q", tc.line, steps[0].Targets, steps[0].Unknown)
		}
	}
}

func TestPlanTextThousands(t *testing.T) {
	vs := make([]topology.ImpactVM, 2331)
	if got := vmNames(vs, 4); !strings.Contains(got, "and 2,327 more") {
		t.Errorf("got %q", got)
	}
}
