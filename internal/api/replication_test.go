package api

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestScheduleInterval(t *testing.T) {
	tests := []struct {
		in   string
		want float64
		ok   bool
	}{
		{"5min", 300, true}, {"10min", 600, true}, {"hourly", 3600, true}, {"8hour", 8 * 3600, true},
		{"daily", 86400, true}, {"weekly", 7 * 86400, true}, {"2day", 2 * 86400, true},
		{"", 0, false}, {"pg-nightly", 0, false},
	}
	for _, tc := range tests {
		if v, ok := scheduleInterval(tc.in); v != tc.want || ok != tc.ok {
			t.Errorf("%q: %v %v, want %v %v", tc.in, v, ok, tc.want, tc.ok)
		}
	}
}

func TestClassifyReplication(t *testing.T) {
	sg := func(sg, n, mode, state string) map[string]string {
		return map[string]string{"array": "000120000001", "sg": sg, "rdf_group": n, "remote_array": "000120000002", "mode": mode, "state": state}
	}
	sm := func(id, dst, sched, healthy, policy string) map[string]string {
		return map[string]string{"cluster": "ntap-dr", "relationship_id": id, "source_vserver": "svm1", "source_volume": dst + "_src",
			"destination_vserver": "svm_dr", "destination_volume": dst, "schedule": sched, "policy_type": policy, "healthy": healthy, "unhealthy_reason": ""}
	}
	d := replData{
		srdf: []map[string]string{
			sg("SG_ORA", "10", "Synchronous", "Synchronized"),
			sg("SG_APP", "20", "Asynchronous", "Suspended"),
			sg("SG_WEB", "21", "Asynchronous", "Consistent"),
			sg("SG_DEV", "22", "Asynchronous", "Consistent"),
			sg("SG_NEW", "10", "Synchronous", "SyncInProg"),
		},
		groups: []map[string]string{{"array": "000120000001", "rdf_group": "20", "label": "DR_ASYNC"}},
		tracks: map[string]float64{"000120000001/SG_APP/20": 81920},
		lag:    map[string]float64{"000120000001/20": 30, "000120000001/21": 200, "000120000001/22": 40},
		snaps:  map[string]float64{"000120000001/SG_ORA": 4, "000120000001/SG_SNAP": 250},
		smLabels: []map[string]string{
			sm("r1", "vol_ok", "hourly", "true", "async_mirror"),
			sm("r2", "vol_late", "hourly", "true", "async_mirror"),
			sm("r3", "vol_bad", "5min", "false", "async_mirror"),
			sm("r4", "vol_sync", "", "true", "sync_mirror"),
			sm("r5", "vol_vault", "", "true", "vault"),
		},
		smLag:      map[string]float64{"ntap-dr/r1": 3000, "ntap-dr/r2": 3 * 3600, "ntap-dr/r3": 400, "ntap-dr/r4": 9000, "ntap-dr/r5": 30 * 3600},
		volCount:   map[string]float64{"c/svm/v_many": 300, "c/svm/v_fine": 10, "c/svm/v_spill": 20, "c/svm/v_norsv": 5},
		volSnap:    map[string]float64{"c/svm/v_many": 1, "c/svm/v_fine": 10, "c/svm/v_spill": 30, "c/svm/v_norsv": 40},
		volReserve: map[string]float64{"c/svm/v_spill": 20, "c/svm/v_fine": 5},
		volSize:    map[string]float64{"c/svm/v_many": 1000, "c/svm/v_fine": 1000, "c/svm/v_spill": 100, "c/svm/v_norsv": 100},
	}
	out := classifyReplication(d, time.Now())
	got := map[string]string{}
	for _, it := range out.Items {
		got[it.Kind+" "+it.Object] = it.Severity + " " + it.Problem
	}
	want := map[string]string{
		"srdf SG_ORA":                 "ok ",
		"srdf SG_APP":                 "crit Suspended",
		"srdf SG_WEB":                 "warn Lag 3m",
		"srdf SG_DEV":                 "ok ",
		"srdf SG_NEW":                 "warn SyncInProg",
		"snapmirror svm_dr:vol_ok":    "ok ",
		"snapmirror svm_dr:vol_late":  "warn Lag 3h",
		"snapmirror svm_dr:vol_bad":   "crit Unhealthy",
		"snapmirror svm_dr:vol_sync":  "ok ",
		"snapmirror svm_dr:vol_vault": "ok ",
		"snapshots SG_SNAP":           "crit 250 snapshots",
		"snapshots svm:v_many":        "warn 300 snapshots",
		"snapshots svm:v_spill":       "warn Spills past reserve",
		"snapshots svm:v_norsv":       "warn Snapshots 40% of volume",
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s: %q, want %q", k, got[k], w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("items %v", got)
	}
	if out.SRDF != (ReplCount{5, 1, 2}) || out.SnapMirror != (ReplCount{5, 1, 1}) || out.Snapshots != (ReplCount{6, 1, 3}) {
		t.Errorf("counts %+v %+v %+v", out.SRDF, out.SnapMirror, out.Snapshots)
	}
	// Problems first: critical, SRDF before SnapMirror before snapshots.
	if a := out.Items[0]; a.Object != "SG_APP" || a.Group != "20 DR_ASYNC" || a.Tracks == nil || *a.Tracks != 81920 {
		t.Errorf("first %+v", a)
	}
	if out.Items[1].Object != "svm_dr:vol_bad" || out.Items[2].Object != "SG_SNAP" {
		t.Errorf("order: %s, %s", out.Items[1].Object, out.Items[2].Object)
	}
	for _, it := range out.Items {
		if it.Text == "" {
			t.Errorf("%s %s: no text", it.Kind, it.Object)
		}
	}
}

func TestFilterRepl(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	items := []ReplItem{
		{Kind: "srdf", Severity: "crit", System: "000120000002", Object: "SG_B", LagSec: f(900)},
		{Kind: "snapmirror", Severity: "warn", System: "ntap-01", Object: "svm1:vol_a", LagSec: f(7200)},
		{Kind: "srdf", Severity: "ok", System: "000120000001", Object: "SG_A", LagSec: f(5)},
		{Kind: "snapshots", Severity: "warn", System: "000120000001", Object: "SG_C"},
	}
	names := func(rows []ReplItem) string {
		var s []string
		for _, r := range rows {
			s = append(s, r.Object)
		}
		return strings.Join(s, ",")
	}
	for _, tc := range []struct {
		name, show, kind, text, array, sort string
		want                                string
		systems                             map[string]int
	}{
		{"problems first, as built", "", "", "", "", "", "SG_B,svm1:vol_a,SG_C", map[string]int{"000120000002": 1, "ntap-01": 1, "000120000001": 1}},
		{"all", "all", "", "", "", "", "SG_B,svm1:vol_a,SG_A,SG_C", map[string]int{"000120000002": 1, "ntap-01": 1, "000120000001": 2}},
		{"array keeps the other systems' counts", "all", "", "", "000120000001", "", "SG_A,SG_C", map[string]int{"000120000002": 1, "ntap-01": 1, "000120000001": 2}},
		{"kind and array", "all", "srdf", "", "000120000001", "", "SG_A", map[string]int{"000120000002": 1, "000120000001": 1}},
		{"text", "all", "", "VOL_A", "", "", "svm1:vol_a", map[string]int{"ntap-01": 1}},
		{"by system", "all", "", "", "", "system", "SG_A,SG_C,SG_B,svm1:vol_a", nil},
		{"by object, descending", "all", "", "", "", "-object", "svm1:vol_a,SG_C,SG_B,SG_A", nil},
		{"longest lag first, no lag last", "all", "", "", "", "-lag", "svm1:vol_a,SG_B,SG_A,SG_C", nil},
		{"unknown sort keeps the order", "", "", "", "", "nope", "SG_B,svm1:vol_a,SG_C", nil},
	} {
		rows, systems := filterRepl(items, tc.show, tc.kind, tc.text, tc.array, tc.sort)
		if got := names(rows); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
		if tc.systems != nil && fmt.Sprint(systems) != fmt.Sprint(tc.systems) {
			t.Errorf("%s: systems %v, want %v", tc.name, systems, tc.systems)
		}
	}
}
