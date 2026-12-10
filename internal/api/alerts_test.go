package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestDraftPlain(t *testing.T) {
	for _, c := range []struct {
		sentence, query, op string
		value               float64
		forDur, severity    string
	}{
		{"Storage group write latency over 5 ms for 15 minutes on 000197900123",
			`max by (array, id) (avg_over_time(sanset_powermax_storage_group_write_response_time{array="000197900123"}[15m]))`, ">", 5, "15m", "warning"},
		{"critical: SG_ORA_PROD write response above 8ms for 1 hour",
			`max by (array, id) (avg_over_time(sanset_powermax_storage_group_write_response_time{id="SG_ORA_PROD"}[15m]))`, ">", 8, "1h", "critical"},
		{"VM read latency over 30 ms", `max by (vc, vm) (avg_over_time(sanset_vm_read_latency_ms[15m]))`, ">", 30, "15m", "warning"},
		{"switch port utilization above 80% for 30 min", `max by (instance, fabric, port) (avg_over_time(sanset_mds_port_utilization_ratio[15m])) * 100`, ">", 80, "30m", "warning"},
		{"FE port busy over 70%", `max by (array, id) (avg_over_time(sanset_powermax_fe_port_percent_busy[15m]))`, ">", 70, "15m", "warning"},
		{"pool full within 45 days", `min by (platform, array, pool) (last_over_time(sanset_capacity_days_left[30m]))`, "<", 45, "15m", "warning"},
		{"NetApp LUN latency over 3 ms", `max by (cluster, svm, volume) ((avg_over_time(lun_avg_write_latency[15m]) or avg_over_time(lun_average_write_latency[15m]))) / 1000`, ">", 3, "15m", "warning"},
		{"CRC errors on a port", `max by (instance, fabric, port) (increase(sanset_mds_port_crc_errors_total[15m]))`, ">", 5, "15m", "warning"},
	} {
		d, err := draftPlain(c.sentence)
		if err != nil {
			t.Errorf("%q: %v", c.sentence, err)
			continue
		}
		if d.Query != c.query || d.Op != c.op || d.Value != c.value || d.For != c.forDur || d.Severity != c.severity {
			t.Errorf("%q:\n got %+v", c.sentence, d)
		}
		if err := checkDraft(&d); err != nil {
			t.Errorf("%q: %v", c.sentence, err)
		}
	}
	if _, err := draftPlain("tell me when the coffee runs out"); err == nil {
		t.Error("no metric, no error")
	}
}

func TestCheckDraftAndYAML(t *testing.T) {
	bad := []AlertDraft{
		{Query: "node_load1", Op: ">", For: "5m"},
		{Query: "sanset_vm_write_latency_ms", Op: ">=", For: "5m"},
		{Query: "sanset_vm_write_latency_ms", Op: ">", For: "3d"},
	}
	for _, d := range bad {
		if err := checkDraft(&d); err == nil {
			t.Errorf("%+v accepted", d)
		}
	}
	d := AlertDraft{Name: "Sanset Draft: x!", Query: `max by (vc, vm) (avg_over_time(sanset_vm_write_latency_ms[15m]))`, Op: ">", Value: 20, For: "900s", Summary: "{{ $labels.vm }} slow", From: "VMs over 20 ms"}
	if err := checkDraft(&d); err != nil || d.Name != "SansetDraftx" || d.For != "15m" || d.Severity != "warning" {
		t.Fatalf("%+v %v", d, err)
	}
	prom, graf, err := ruleYAML(d)
	if err != nil {
		t.Fatal(err)
	}
	var p struct {
		Groups []struct {
			Name  string
			Rules []struct{ Alert, Expr, For string }
		}
	}
	if err := yaml.Unmarshal([]byte(prom), &p); err != nil || len(p.Groups) != 1 || p.Groups[0].Rules[0].Expr != d.Query+" > 20" || p.Groups[0].Rules[0].For != "15m" {
		t.Errorf("prom %v:\n%s", err, prom)
	}
	var g struct {
		APIVersion int `yaml:"apiVersion"`
		Groups     []struct {
			Folder string
			Rules  []struct {
				UID, Title, Condition string
			}
		}
	}
	if err := yaml.Unmarshal([]byte(graf), &g); err != nil || g.APIVersion != 1 || g.Groups[0].Folder != "SANset" || g.Groups[0].Rules[0].Title != "SansetDraftx" || g.Groups[0].Rules[0].Condition != "C" {
		t.Errorf("grafana %v:\n%s", err, graf)
	}
}

func TestAlertDraftDemo(t *testing.T) {
	s, h := aiDemo(t)
	var a draftResp
	if code := post(t, h, "/api/alerts/draft", draftReq{Sentence: "storage group write latency over 3 ms for 15 minutes"}, &a); code != 200 || a.Backtest == nil {
		t.Fatalf("draft: %d %+v", code, a)
	}
	bt := a.Backtest
	// The demo's hot spots are slow now: the rule fires at least once.
	if bt.Fired == 0 || len(bt.Firings) == 0 || bt.Days != 30 || bt.Step != "5m" || !strings.HasSuffix(bt.Expr, " > 3") {
		t.Fatalf("backtest: %+v", bt)
	}
	for _, f := range bt.Firings {
		if f.End < f.Start || f.Peak <= 3 || !strings.HasPrefix(f.Link, "/o/pmax-sg?array=") {
			t.Errorf("firing %+v", f)
		}
	}
	if !strings.Contains(a.Prom, "alert: SansetDraft") || !strings.Contains(a.Grafana, "datasourceUid: sanset-vm") {
		t.Errorf("yaml:\n%s\n%s", a.Prom, a.Grafana)
	}
	// The form.
	if code := post(t, h, "/api/alerts/draft", draftReq{Template: "pool_days", Value: 3650, Match: map[string]string{"platform": "powermax"}}, &a); code != 200 ||
		!strings.Contains(a.Draft.Query, `platform="powermax"`) || a.Draft.Op != "<" {
		t.Fatalf("form: %d %+v", code, a.Draft)
	}
	if code := post(t, h, "/api/alerts/draft", draftReq{Template: "pool_days", Match: map[string]string{"vm": "x"}}, nil); code != 400 {
		t.Errorf("bad label: %d", code)
	}
	// A model's draft outside the catalogue falls back to SANset's own.
	s.AI = NewAssistant(&draftModel{})
	if code := post(t, h, "/api/alerts/draft", draftReq{Sentence: "VM write latency over 25 ms"}, &a); code != 200 || a.By != "sanset" || !strings.Contains(a.Note, "not usable") ||
		!strings.Contains(a.Draft.Query, "sanset_vm_write_latency_ms") {
		t.Errorf("fallback: %d %+v", code, a)
	}
	s.AI = nil

	// Noise review of the pack.
	var st noiseState
	post(t, h, "/api/alerts/noise", nil, &st)
	deadline := time.Now().Add(2 * time.Minute)
	for st.Running || st.At == nil {
		if time.Now().After(deadline) {
			t.Fatalf("noise review still running: %+v", st)
		}
		time.Sleep(200 * time.Millisecond)
		get(t, h, "/api/alerts/noise", &st)
	}
	if st.Done != st.Total || len(st.Rules) != st.Total || st.Total < 20 {
		t.Fatalf("noise: %+v", st)
	}
	verdicts := map[string]int{}
	for _, r := range st.Rules {
		verdicts[r.Verdict]++
	}
	if verdicts["never"] == 0 || verdicts["error"] == len(st.Rules) {
		t.Errorf("verdicts %v", verdicts)
	}
}

type draftModel struct{ fakeModel }

func (d *draftModel) Extract(ctx context.Context, system, prompt string, tool Tool) (map[string]any, error) {
	return map[string]any{"query": "node_load1", "op": ">", "value": 1.0}, nil
}

// A short array serial in an alert sentence is never padded or dropped
// quietly: with no array to match it says so.
func TestFullSerialsUnresolved(t *testing.T) {
	s := &Server{Snaps: &Snapshots{}}
	if out, err := s.fullSerials(context.Background(), "alert when array 0001 FE port busy over 80%"); err == nil || !strings.Contains(err.Error(), "array serial 0001 is short") {
		t.Errorf("%q %v", out, err)
	}
	if out, err := s.fullSerials(context.Background(), "alert when VM latency is over 20 ms for 5 minutes"); err != nil || out == "" {
		t.Errorf("%q %v", out, err)
	}
}
