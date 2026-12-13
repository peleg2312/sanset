package gameday

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/gamelab/spec"
	"github.com/peleg2312/sanset/internal/metrics"
)

// Vars SANset fills from its own reads (api/gameday.go gameVarLabels).
var known = []string{"vm", "vc", "vc_host", "host", "cluster", "datastore", "naa", "na_cluster", "na_svm", "na_volume", "na_lun", "na_path", "na_node", "na_aggr",
	"lif_owner_a", "lif_owner_b", "switch", "port", "vsan", "zone", "hba_wwpn", "target_wwpn", "array_switch", "array_port", "fabric", "fi", "pc_member", "pc_switch", "pc_channel", "target_fe", "target_array",
	"other_switch", "other_port", "pmax_array", "pmax_sg", "pf_system", "pf_pool", "pf_volume", "na_igroup", "pmax_ig"}

func TestCatalogue(t *testing.T) {
	doc, err := os.ReadFile("../../docs/diagnosis.md")
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, s := range All() {
		if ids[s.ID] {
			t.Errorf("%s twice", s.ID)
		}
		ids[s.ID] = true
		// The player sees a case id ("case-07"), never the real id; both start a game.
		cid := CaseID(s.ID)
		if cid == s.ID || !strings.HasPrefix(cid, "case-") || strings.Replace(Codename(s.ID), "Case ", "case-", 1) != cid {
			t.Errorf("%s: case id %q (codename %q)", s.ID, cid, Codename(s.ID))
		}
		if g, ok := Get(cid); !ok || g.ID != s.ID {
			t.Errorf("%s: Get(%q) = %q, %v", s.ID, cid, g.ID, ok)
		}
		if !slices.ContainsFunc(Causes, func(c Choice) bool { return c.Value == s.Cause }) {
			t.Errorf("%s: cause %s not in Causes", s.ID, s.Cause)
		}
		for _, c := range s.Accept { // a close answer the player can pick, in words
			if i := slices.IndexFunc(Causes, func(x Choice) bool { return x.Value == c }); i < 0 || Causes[i].Label == "" || Causes[i].Label == c {
				t.Errorf("%s: accepted cause %s not in Causes with a label", s.ID, c)
			}
		}
		for _, c := range append([]string{s.Cause}, s.Accept...) {
			if !strings.Contains(string(doc), "`"+c+"`") {
				t.Errorf("%s: %s is not a diagnosis code", s.ID, c)
			}
		}
		if !slices.ContainsFunc(Layers, func(c Choice) bool { return c.Value == s.Where }) {
			t.Errorf("%s: where %s", s.ID, s.Where)
		}
		if s.Fix == "" || s.Explain == "" || s.Story == "" || s.Minutes == 0 {
			t.Errorf("%s: needs fix, explain, story, minutes", s.ID)
		}
		if len(s.Clues) < 3 || s.Clues[0].Page == "" {
			t.Errorf("%s: needs at least 3 clues, the first with a page to open", s.ID)
		}
		for i, c := range s.Clues {
			if c.Do == "" || c.Look == "" || c.Means == "" {
				t.Errorf("%s clue %d: needs do, look and means", s.ID, i+1)
			}
			for _, k := range VarNames(c.Page + " " + c.Do + " " + c.Look + " " + c.Means) {
				if base, ok := strings.CutSuffix(k, "_q"); ok {
					k = base
				}
				if k == "fi_page" {
					k = "fi"
				}
				if !slices.Contains(known, k) {
					t.Errorf("%s clue %d: {{%s}} is not read by SANset", s.ID, i+1, k)
				}
			}
		}
		if !s.HasSim && s.Lab == nil {
			t.Errorf("%s: neither simulated nor lab", s.ID)
		}
		if s.Lab == nil {
			continue
		}
		asks := map[string]bool{}
		for _, a := range s.Lab.Asks {
			asks[a.Key] = true
		}
		for _, st := range slices.Concat(s.Lab.Before, s.Lab.Do, s.Lab.Undo) {
			if strings.Contains(st.Cmd, "esxcli") || strings.Contains(st.Where, "ESXi shell") {
				t.Errorf("%s: host changes go through vCenter only: %q", s.ID, st.Cmd)
			}
			for _, k := range VarNames(st.Cmd + " " + st.Say) {
				if !slices.Contains(known, k) && !asks[k] {
					t.Errorf("%s: {{%s}} is neither read by SANset nor asked", s.ID, k)
				}
			}
			if st.Cmd == "" && st.Where != "By hand" {
				t.Errorf("%s: step without a command: %q", s.ID, st.Say)
			}
		}
		if len(s.Lab.Undo) == 0 || len(s.Lab.Safety) == 0 || s.Lab.Wait == "" {
			t.Errorf("%s: lab needs undo, safety and wait", s.ID)
		}
	}
}

// A simulated problem starts gameday.SimLead (one hour) before the game: a
// ticket that says "since this morning" or "since the weekend" sends the
// player looking for a change the data does not have.
func TestSimStoryTime(t *testing.T) {
	if SimLead != time.Hour {
		t.Fatalf("SimLead is %s: check the stories' \"about an hour\"", SimLead)
	}
	bad := []string{"this morning", "in the morning", "yesterday", "last night", "at night", "tonight", "weekend", "sunday", "saturday", "monday",
		"since about ten", "at ten", "lunch", "all day", "o'clock", "every weekday", "night shift", "today", "evening", "afternoon", "last week", "since peak"}
	for _, s := range All() {
		if !s.HasSim {
			continue // lab only: the person makes it whenever they like
		}
		l := strings.ToLower(s.Story)
		for _, b := range bad {
			if strings.Contains(l, b) {
				t.Errorf("%s: the story says %q, but the simulated problem began %s before the game: %s", s.ID, b, SimLead, s.Story)
			}
		}
	}
	for _, id := range []string{"case-00", "case-1", "case-999", "case-x"} {
		if _, ok := Get(id); ok {
			t.Errorf("Get(%q) found a scenario", id)
		}
	}
}

func TestFillClues(t *testing.T) {
	cs := FillClues([]Clue{{Page: "/vms/{{vc_q}}/{{vm_q}}?tab=why", Do: "Open {{vm}}"}, {Page: "/fabric/fi/{{fi_page}}"}, {Page: "/fabric/{{switch}}?port={{port_q}}"}},
		map[string]string{"vc": "vc 1", "vm": "a/b", "fi": "ucs-dc1 B", "port": "fc1/5"})
	if cs[0].Page != "/vms/vc%201/a%2Fb?tab=why" || cs[0].Do != "Open a/b" || cs[1].Page != "/fabric/fi/ucs-dc1/B" || cs[2].Page != "" {
		t.Fatalf("%+v", cs)
	}
}

func TestFill(t *testing.T) {
	got, miss := Fill("lun modify -vserver {{na_svm}} -path {{na_path}}", map[string]string{"na_svm": "svm_test"})
	if got != "lun modify -vserver svm_test -path <na_path>" || len(miss) != 1 || miss[0] != "na_path" {
		t.Fatalf("%q %v", got, miss)
	}
}

func TestOverlay(t *testing.T) {
	start := time.Unix(1_000_000, 0)
	o := &Overlay{Start: start, Rules: FillRules([]Rule{
		{Metric: "sanset_vm_write_latency_ms", Query: []string{`vm="{{vm}}"`}, Value: 20},
		{Metric: "qos_detail", Labels: map[string]string{"cluster": "{{c}}", "volume": "v1", "resource": "throttle"}, Value: 9, Add: true},
		{Metric: "x", Labels: map[string]string{"a": "{{missing}}"}, Value: 1},
	}, map[string]string{"vm": "test-vm", "c": "c1"})}
	if len(o.Rules) != 2 {
		t.Fatalf("a rule with a missing value must drop: %d", len(o.Rules))
	}
	base := []metrics.Series{{Points: [][2]float64{{float64(start.Unix() - 60), 2}, {float64(start.Unix() + 60), 2}}}}
	got := o.Apply(`max(avg_over_time(sanset_vm_write_latency_ms{vm="test-vm"}[15m]))`, base, start, start, time.Minute)
	if got[0].Points[0][1] != 2 || got[0].Points[1][1] != 20 || base[0].Points[1][1] != 2 {
		t.Fatalf("before start untouched, after set, base unchanged: %v %v", got, base)
	}
	if n := o.Apply(`(max(quantile_over_time(0.5, sanset_vm_write_latency_ms{vm="test-vm"}[28d])))`, base, start, start, time.Minute); n[0].Points[1][1] != 2 {
		t.Fatal("the normal must stay")
	}
	if n := o.Apply(`max(avg_over_time(sanset_vm_write_latency_ms{vm="other"}[15m]))`, base, start, start, time.Minute); n[0].Points[1][1] != 2 {
		t.Fatal("other VMs untouched")
	}
	at := start.Add(time.Minute)
	add := o.Apply(`max by (cluster, svm, volume, resource) (avg_over_time({__name__=~"qos_detail_resource_latency",cluster=~"c1",volume=~"v1"}[15m]))`, nil, at, at, time.Minute)
	if len(add) != 1 || add[0].Labels["resource"] != "throttle" {
		t.Fatalf("added series: %v", add)
	}
	if add := o.Apply(`max by (cluster, svm, volume, resource) (avg_over_time({__name__=~"qos_detail_resource_latency",cluster=~"c1",volume=~"v2"}[15m]))`, nil, at, at, time.Minute); len(add) != 0 {
		t.Fatal("no series for a volume not asked")
	}
}

func TestTestNames(t *testing.T) {
	if !TestNames("esx-lab-01") || TestNames("ora-prod-db71", "esx-r07-15") {
		t.Fatal("test names")
	}
}

// Every lab step with an Act names an allow-listed kind with exactly its
// params, and a system var of the kind's type.
func TestLabActs(t *testing.T) {
	sysVar := map[string][]string{"ontap": {"{{na_cluster}}"}, "mds": {"{{switch}}", "{{pc_switch}}", "{{array_switch}}"}, "vcenter": {"{{vc}}"}}
	n := 0
	for _, sc := range All() {
		if sc.Lab == nil {
			continue
		}
		for _, st := range append(append([]Step{}, sc.Lab.Before...), sc.Lab.Undo...) {
			if st.Act != nil {
				t.Errorf("%s: only Do steps carry an Act (%q)", sc.ID, st.Say)
			}
		}
		for _, st := range sc.Lab.Do {
			if st.Act == nil {
				continue
			}
			n++
			k, ok := spec.Kinds[st.Act.Kind]
			if !ok {
				t.Errorf("%s: kind %q is not allow-listed", sc.ID, st.Act.Kind)
				continue
			}
			if !slices.Contains(sysVar[k.Type], st.Act.System) {
				t.Errorf("%s: %s on system %q", sc.ID, st.Act.Kind, st.Act.System)
			}
			if len(st.Act.Params) != len(k.Params) {
				t.Errorf("%s: %s params %v, want %v", sc.ID, st.Act.Kind, st.Act.Params, k.Params)
			}
			filled := map[string]string{}
			for p, v := range st.Act.Params {
				filled[p] = varRE.ReplaceAllString(v, "x")
			}
			if err := spec.Check(spec.Action{Kind: st.Act.Kind, Params: filled}, k.Type); err != nil {
				t.Errorf("%s: %v", sc.ID, err)
			}
		}
	}
	if n < 8 {
		t.Errorf("only %d lab steps can be applied", n)
	}
}
