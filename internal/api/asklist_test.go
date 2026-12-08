package api

import (
	"context"
	"strings"
	"testing"
)

func TestCheckQuery(t *testing.T) {
	for _, c := range []struct {
		q, err string
	}{
		{`max by (array, id) (sanset_powermax_storage_group_write_response_time{array="000197900123",id="SG_X"})`, ""},
		{`avg_over_time(sanset_vm_write_latency_ms{vm=~"ora-.*"}[15m])`, ""},
		{`max by (cluster, svm, volume) (lun_avg_write_latency{cluster="c1"}) / 1000`, ""},
		{`sum by (vc, vm) (sanset_vm_write_iops{vm="a"} or sanset_vm_read_iops{vm="a"})`, ""},
		{`max_over_time(sanset_vm_write_latency_ms[1d:5m]) offset 1h`, ""},
		{`rate(sanset_mds_port_crc_errors_total{port="fc1/1"}[15m]) > 0`, ""},
		{`node_cpu_seconds_total`, "not in SANset's catalogue"},
		{`{__name__=~"sanset_.*"}`, "reads no metric"},
		{`sanset_vm_write_latency_ms{array="x"}`, "label array"},
		{`absent_over_time(sanset_vm_write_latency_ms[5m])`, "function absent_over_time"},
		{`sanset_vm_write_latency_ms @ 123`, "not allowed"},
		{`max(sanset_vm_write_latency_ms`, "unbalanced"},
		{`sanset_vm_write_latency_ms[5m; drop]`, "bad range"},
		{strings.Repeat("a", 1200), "characters"},
	} {
		_, err := checkQuery(c.q)
		switch {
		case c.err == "" && err != nil:
			t.Errorf("%s: %v", c.q, err)
		case c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)):
			t.Errorf("%s: want %q, got %v", c.q, c.err, err)
		}
	}
}

func TestPlanList(t *testing.T) {
	for _, c := range []struct {
		q, list string
		want    map[string]any
	}{
		{"VMs on array 000197900123 slower than 10 ms", "vms", map[string]any{"array": "000197900123", "minlat": "10"}},
		{"orphan LUNs over 1 TB on ONTAP cluster na-c01", "luns", map[string]any{"array": "na-c01", "kind": "orphan", "mingb": 1024.0, "sort": "-size"}},
		{"PVCs in namespace etl", "pvs", map[string]any{"ns": "etl"}},
		{"show VMs with RDMs in vcenter vc-02", "vms", map[string]any{"rdm": true, "vc": "vc-02"}},
		{"list stale RDM LUNs", "luns", map[string]any{"kind": "stale_rdm"}},
		{"Why is ora-prod-db71 slow?", "", nil},
		{"Can I remove LUNs nobody uses?", "", nil},
		{"What breaks if I reboot fabric B?", "", nil},
		{"What is slow right now?", "", nil},
	} {
		l, p := planList(c.q)
		if l != c.list {
			t.Errorf("%q: list %q, want %q", c.q, l, c.list)
			continue
		}
		for k, v := range c.want {
			if p[k] != v {
				t.Errorf("%q: %s = %v, want %v (%v)", c.q, k, p[k], v, p)
			}
		}
		if len(p) != len(c.want) {
			t.Errorf("%q: params %v, want %v", c.q, p, c.want)
		}
	}
}

func TestCheckParams(t *testing.T) {
	sp := specOf("luns")
	ps, err := checkParams(sp, map[string]any{"kind": "orphan", "mingb": 1024.0, "slow": false})
	if err != nil || ps["kind"] != "orphan" || ps["mingb"] != "1024" || ps["slow"] != "" {
		t.Fatalf("%v %v", ps, err)
	}
	for _, bad := range []map[string]any{{"ns": "etl"}, {"kind": "everything"}, {"mingb": "-3"}, {"slow": "maybe"}, {"q": strings.Repeat("x", 300)}} {
		if _, err := checkParams(sp, bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

func TestAskTablesDemo(t *testing.T) {
	s, h := aiDemo(t)
	ctx := context.Background()
	// An array and a storage group of the demo estate.
	g, err := s.get(ctx, "/api/groups", nil)
	if err != nil {
		t.Fatal(err)
	}
	g0 := g.([]any)[0].(map[string]any)
	array := g0["Array"].(string)
	// A storage group with numbers: the worst one off normal.
	in, err := s.get(ctx, "/api/insights", nil)
	if err != nil {
		t.Fatal(err)
	}
	group := ""
	for _, o := range in.(map[string]any)["OffNormal"].([]any) {
		if om := o.(map[string]any); om["Kind"] == "sg" && group == "" {
			group = om["ID"].(string)
		}
	}
	for _, c := range []struct {
		q, list, open string
	}{
		{"VMs on array " + array + " slower than 1 ms", "vms", "/vms?array=" + array + "&minlat=1"},
		{"List orphan LUNs over 10 GB", "luns", "/luns?kind=orphan&mingb=10&sort=-size"},
		{"Show VMs with RDMs", "vms", "/vms?rdm=1"},
	} {
		var a askResp
		if code := post(t, h, "/api/ai/ask", askReq{Question: c.q}, &a); code != 200 || a.Table == nil {
			t.Errorf("%q: %d %+v", c.q, code, a)
			continue
		}
		if a.Table.List != c.list || a.Table.Open != c.open || a.Table.Total == 0 || !strings.HasPrefix(a.Answer, commas(float64(a.Table.Total))) {
			t.Errorf("%q: %+v %q", c.q, a.Table, a.Answer)
		}
		// The table's API answers with the same total.
		v, err := s.get(ctx, strings.SplitN(a.Table.API, "?", 2)[0], urlValues(a.Table.Params))
		if err != nil || int(v.(map[string]any)["Total"].(float64)) != a.Table.Total {
			t.Errorf("%q: list API %v %v", c.q, err, v)
		}
	}
	// Time series: one storage group, 7 days.
	var a askResp
	if code := post(t, h, "/api/ai/ask", askReq{Question: "write latency of " + group + " last 7 days"}, &a); code != 200 || a.Chart == nil ||
		len(a.Chart.Series) == 0 || !strings.Contains(a.Chart.Query, group) || !strings.Contains(a.Answer, "peak") {
		t.Fatalf("chart: %d %+v", code, a)
	}
	if a.Chart.End-a.Chart.Start != 7*86400 {
		t.Errorf("range %d", a.Chart.End-a.Chart.Start)
	}
	// The reclaim answer carries the reclaim table.
	if post(t, h, "/api/ai/ask", askReq{Question: "Can I remove LUNs nobody uses?"}, &a); a.Table == nil || a.Table.List != "reclaim" {
		t.Errorf("reclaim: %+v", a)
	}
}

// compileModel compiles every question to one answer.
type compileModel struct {
	fakeModel
	out map[string]any
}

func (c *compileModel) Extract(ctx context.Context, system, prompt string, tool Tool) (map[string]any, error) {
	if tool.Name != "compile_question" || !strings.Contains(prompt, "sanset_vm_write_latency_ms") {
		return nil, context.Canceled
	}
	return c.out, nil
}

func TestAskCompiledByModel(t *testing.T) {
	s, h := aiDemo(t)
	for _, c := range []struct {
		q     string
		out   map[string]any
		table bool
		chart bool
		agent bool
	}{
		{"list VMs with RDMs", map[string]any{"kind": "table", "list": "vms", "filters": map[string]any{"rdm": true}}, true, false, false},
		// A filter the list does not have, or a bad value: the agent answers.
		{"list VMs in namespace etl", map[string]any{"kind": "table", "list": "vms", "filters": map[string]any{"ns": "etl"}}, false, false, true},
		{"list LUNs of every kind", map[string]any{"kind": "table", "list": "luns", "filters": map[string]any{"kind": "bogus-kind"}}, false, false, true},
		{"VM latency last 2 days", map[string]any{"kind": "chart", "query": `max(sanset_vm_write_latency_ms{vm="ora-prod-db71"})`, "range": "2d", "title": "Worst VM"}, false, true, false},
		// A query outside the catalogue is refused, never run.
		{"node cpu last 2 days", map[string]any{"kind": "chart", "query": `node_cpu_seconds_total`, "range": "2d"}, false, false, false},
	} {
		fm := &compileModel{out: c.out}
		s.AI = NewAssistant(fm)
		var a askResp
		if code := post(t, h, "/api/ai/ask", askReq{Question: c.q}, &a); code != 200 {
			t.Fatalf("%q: %d", c.q, code)
		}
		if (a.Table != nil) != c.table || (a.Chart != nil) != c.chart || (len(fm.asked) > 0) != c.agent {
			t.Errorf("%q: %+v asked %v", c.q, a, fm.asked)
		}
		if !c.table && !c.chart && !c.agent && !strings.Contains(a.Answer, "not in SANset's catalogue") {
			t.Errorf("%q: %q", c.q, a.Answer)
		}
	}
}

// Ask "IOPS of <vm> last 24 h": reads plus writes. The query was
// "write or read", and "or" matches on labels without the metric name, so
// the chart showed writes only (checked on VictoriaMetrics).
func TestVMChartQuery(t *testing.T) {
	for what, want := range map[string]string{
		"IOPS":          `max by (vc, vm) (sanset_vm_write_iops{vc="vc01",vm="db 01"}) + max by (vc, vm) (sanset_vm_read_iops{vc="vc01",vm="db 01"})`,
		"write latency": `max by (vc, vm) (sanset_vm_write_latency_ms{vc="vc01",vm="db 01"})`,
	} {
		q := vmChartQuery("vc01", "db 01", what)
		if q != want {
			t.Errorf("%s: %s", what, q)
		}
		if _, err := checkQuery(q); err != nil {
			t.Errorf("%s: refused: %v", what, err)
		}
	}
}
