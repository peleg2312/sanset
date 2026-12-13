package api

import (
	"context"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestOCPPVDiagnose(t *testing.T) {
	arr := func(v float64) *float64 { return &v }
	ok := ocpNodeLUN{node: "w1", naa: "naa.1", paths: 4, expected: 4, mpath: true}
	cases := []struct {
		name string
		d    ocpPVData
		want string
	}{
		{"all fine", ocpPVData{luns: []ocpNodeLUN{ok}, pathsOn: true, mpathOn: true, lat: map[string]float64{"w1": 1}, iops: map[string]float64{"w1": 300}, arrayMs: arr(0.6)}, ""},
		{"node slow, array fine", ocpPVData{luns: []ocpNodeLUN{ok}, pathsOn: true, mpathOn: true, lat: map[string]float64{"w1": 18}, iops: map[string]float64{"w1": 300}, arrayMs: arr(0.6)}, "ocp-node-over-device"},
		{"node slow, array as slow", ocpPVData{luns: []ocpNodeLUN{ok}, pathsOn: true, lat: map[string]float64{"w1": 18}, iops: map[string]float64{"w1": 300}, arrayMs: arr(9)}, ""},
		{"node slow, array unknown", ocpPVData{luns: []ocpNodeLUN{ok}, pathsOn: true, lat: map[string]float64{"w1": 18}, iops: map[string]float64{"w1": 300}}, ""},
		{"node slow, idle", ocpPVData{luns: []ocpNodeLUN{ok}, pathsOn: true, lat: map[string]float64{"w1": 18}, iops: map[string]float64{"w1": 5}, arrayMs: arr(0.6)}, ""},
		{"paths lost", ocpPVData{luns: []ocpNodeLUN{{node: "w1", naa: "naa.1", paths: 2, expected: 4, mpath: true, missing: "fc 0x5"}}, pathsOn: true, mpathOn: true}, "ocp-path-lost"},
		{"paths lost explains slow", ocpPVData{luns: []ocpNodeLUN{{node: "w1", naa: "naa.1", paths: 2, expected: 4, mpath: true}}, pathsOn: true, mpathOn: true,
			lat: map[string]float64{"w1": 18}, iops: map[string]float64{"w1": 300}, arrayMs: arr(0.6)}, "ocp-path-lost"},
		{"no multipath", ocpPVData{luns: []ocpNodeLUN{{node: "w1", naa: "naa.1", paths: 4, expected: 4}}, pathsOn: true, mpathOn: true}, "ocp-no-multipath"},
		{"no multipath anywhere: not judged", ocpPVData{luns: []ocpNodeLUN{{node: "w1", naa: "naa.1", paths: 4, expected: 4}}, pathsOn: true}, ""},
		{"single path, no multipath", ocpPVData{luns: []ocpNodeLUN{{node: "w1", naa: "naa.1", paths: 1, expected: 1}}, pathsOn: true, mpathOn: true}, ""},
		{"fenced", ocpPVData{luns: []ocpNodeLUN{ok}, pathsOn: true, mpathOn: true, fenced: map[string]string{"w1": "node.kubernetes.io/out-of-service"}}, "ocp-node-fenced"},
		{"stale attach", ocpPVData{luns: []ocpNodeLUN{ok}, pathsOn: true, mpathOn: true, stale: map[string]string{"w2": "2026-12-12T10:00:00Z"}}, "ocp-attach-stale"},
		{"fenced before stale", ocpPVData{fenced: map[string]string{"w1": "podmon"}, stale: map[string]string{"w2": "x"}}, "ocp-node-fenced"},
	}
	for _, c := range cases {
		v, lines := ocpPVDiagnose("pvc-x", c.d)
		got := ""
		if v != nil {
			got = v.Case
			if _, ok := caseWhere[got]; !ok || ocpWhereText[got] == "" || len(v.Evidence) == 0 || v.Fix == "" {
				t.Errorf("%s: %s has no place, where text, evidence or fix", c.name, got)
			}
			if len(lines) == 0 {
				t.Errorf("%s: no problem line", c.name)
			}
		}
		if got != c.want {
			t.Errorf("%s: got %q, want %q (%+v)", c.name, got, c.want, v)
		}
	}
}

// Each demo OpenShift PV case: its page names the cause, and the checks find
// the risk ones.
func TestDemoPVDiagnosis(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 300, VMs: 4000})
	if len(e.PVScenarios) != 5 {
		t.Fatalf("PV scenarios: %+v", e.PVScenarios)
	}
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
	for _, sc := range e.PVScenarios {
		var p ObjPage
		if code := get(t, h, "/api/obj/ocp-pvc?cluster="+url.QueryEscape(sc.Cluster)+"&pv="+url.QueryEscape(sc.PV), &p); code != 200 {
			t.Fatalf("%s: %d", sc.PV, code)
		}
		if p.Verdict.Case != sc.Cause {
			t.Errorf("%s (%s): verdict %q %q, want %s; problems %+v", sc.PV, sc.Story, p.Verdict.Case, p.Verdict.Title, sc.Cause, p.Problems)
		}
		t.Logf("%s: %s", sc.Cause, p.Verdict.Title)
		var why PVDiagnosis
		if code := get(t, h, "/api/ocp/pvs/why?cluster="+url.QueryEscape(sc.Cluster)+"&pv="+url.QueryEscape(sc.PV), &why); code != 200 || why.Verdict.Case != sc.Cause ||
			why.Verdict.Where == "" || len(why.Verdict.Evidence) == 0 || len(why.Hops) == 0 || why.Hops[len(why.Hops)-1].Status != "cause" {
			t.Errorf("%s why: %d %+v", sc.PV, code, why.Verdict)
		}
	}
	// A PV with no case: no OpenShift node cause.
	var p ObjPage
	for _, inv := range e.Inputs.OpenShift {
		for _, pv := range inv.PVs {
			if inv.Cluster == "ocp-prod-02" && len(pv.Nodes) > 0 {
				get(t, h, "/api/obj/ocp-pvc?cluster="+inv.Cluster+"&pv="+pv.Name, &p)
				if strings.HasPrefix(p.Verdict.Case, "ocp-") {
					t.Errorf("%s: clean PV named %s", pv.Name, p.Verdict.Case)
				}
				var why PVDiagnosis
				if get(t, h, "/api/ocp/pvs/why?cluster="+inv.Cluster+"&pv="+pv.Name, &why); why.Verdict.State == "cause" {
					t.Errorf("%s why: clean PV named %s", pv.Name, why.Verdict.Case)
				}
				goto checks
			}
		}
	}
checks:
	var cr checksResp
	get(t, h, "/api/checks", &cr)
	found := map[string]int{}
	for _, c := range cr.Checks {
		found[c.ID] = c.Findings
	}
	for id, want := range map[string]int{"ocp_path_lost": 1, "ocp_no_multipath": 1, "ocp_attach_stale": 1, "ocp_node_fenced": 1} {
		if found[id] != want {
			t.Errorf("check %s: %d findings, want %d", id, found[id], want)
		}
	}
}
