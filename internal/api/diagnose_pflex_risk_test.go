package api

import (
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

// TestPFRiskVerdict: the PowerFlex settings and maintenance rules
// (diagnose_pflex_risk.go), what each needs and what it wins over.
func TestPFRiskVerdict(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	vol := func(state string) DiagHop {
		return DiagHop{Key: "pf-volume", Items: []DiagItem{{Name: "vol1", Checks: []Check{
			{Label: "Write latency", Unit: "ms", Now: f(6), Normal: f(0.5), State: state}, {Label: "Read latency", Unit: "ms", Now: f(5), Normal: f(0.5), State: state}}}}}
	}
	pool := func(rebuild, rebal string) DiagHop {
		return DiagHop{Key: "pf-pool", Items: []DiagItem{{Name: "p1", Checks: []Check{
			{Label: "Rebuild traffic", Unit: "MB/s", Now: f(220), State: rebuild}, {Label: "Rebalance traffic", Unit: "MB/s", Now: f(300), State: rebal}}}}}
	}
	limit := func(state string) DiagHop {
		return DiagHop{Key: "pf-limit", Items: []DiagItem{{Name: "vol1", Sub: "limit 1,000 IOPS for host esx01, PowerFlex pf1", Checks: []Check{
			{Label: "Share of its host limit", Unit: "%", Now: f(97), State: state, Note: "970 of 1,000 IOPS: the volume runs at the limit"}}}}}
	}
	state := func(maint, rebuildPol string) DiagHop {
		n := 0.0
		if maint == "bad" {
			n = 1
		}
		pol := Check{Label: "Rebuild I/O priority", Unit: "text", State: "ok", Note: rebuildPol}
		if rebuildPol == "unlimited" {
			pol.State = "warn"
		}
		return DiagHop{Key: "pf-state", Items: []DiagItem{{Name: "p1", Checks: []Check{
			{Label: "SDS in instant maintenance", Unit: "count", Now: &n, State: maint, Note: "sds-15: the data it holds in the pool has one copy, its peers serve it alone"}, pol}}}}
	}
	for _, c := range []struct {
		name, want string
		hops       []DiagHop
	}{
		{"at the cap", "pf-volume-limit", []DiagHop{vol("bad"), pool("ok", "ok"), limit("bad")}},
		{"near, several hosts: not named", "pf-volume", []DiagHop{vol("bad"), pool("ok", "ok"), limit("warn")}},
		{"at the cap, volume normal: not named", "", []DiagHop{vol("ok"), pool("ok", "ok"), limit("bad")}},
		{"rebuild with unlimited policy", "pf-rebuild-unthrottled", []DiagHop{vol("bad"), pool("bad", "ok"), state("ok", "unlimited")}},
		{"rebuild with the default policy", "pf-rebuild", []DiagHop{vol("bad"), pool("bad", "ok"), state("ok", "limitNumOfConcurrentIos")}},
		{"policy unlimited, no rebuild: the volume", "pf-volume", []DiagHop{vol("bad"), pool("ok", "ok"), state("ok", "unlimited")}},
		{"SDS in instant maintenance", "pf-sds-maintenance", []DiagHop{vol("bad"), pool("ok", "ok"), state("bad", "favorAppIos")}},
		{"SDS in maintenance, rebalance from it", "pf-sds-maintenance", []DiagHop{vol("bad"), pool("ok", "bad"), state("bad", "favorAppIos")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := &Diagnosis{VM: DiagVM{WriteNow: f(7), WriteNormal: f(1), Slow: true}, Hops: c.hops}
			v := diagVerdict(d)
			if c.want == "" {
				if strings.HasPrefix(v.Case, "pf-volume-limit") {
					t.Fatalf("got %s", v.Case)
				}
				return
			}
			if v.Case != c.want {
				t.Fatalf("got %s %q, want %s", v.Case, v.Title, c.want)
			}
			if v.Where == "" {
				t.Errorf("%s has no place in caseWhere", v.Case)
			}
		})
	}
}

// TestPFLimitCheck: one host (exact), several hosts (sum), MB/s, no limit.
func TestPFLimitCheck(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	i := func(v int64) *int64 { return &v }
	for _, c := range []struct {
		name       string
		l          topology.PFLimit
		iops, mbps *float64
		want       string
		ok         bool
	}{
		{"one host at 95%", topology.PFLimit{IOPS: i(1000), SDCs: 1}, f(950), nil, "bad", true},
		{"one host at 80%", topology.PFLimit{IOPS: i(1000), SDCs: 1}, f(800), nil, "ok", true},
		{"MB/s at the cap", topology.PFLimit{IOPS: i(0), MBps: i(100), SDCs: 1}, f(10), f(99), "bad", true},
		{"two hosts, total past one limit: maybe", topology.PFLimit{IOPS: i(1000), SDCs: 2}, f(1200), nil, "warn", true},
		{"two hosts, past both", topology.PFLimit{IOPS: i(1000), SDCs: 2}, f(1900), nil, "bad", true},
		{"unlimited", topology.PFLimit{IOPS: i(0), MBps: i(0), SDCs: 1}, f(5000), f(100), "nodata", false},
		{"no numbers", topology.PFLimit{IOPS: i(1000), SDCs: 1}, nil, nil, "nodata", false},
	} {
		got, ok := pfLimitCheck(c.l, c.iops, c.mbps)
		if ok != c.ok || got.State != c.want {
			t.Errorf("%s: %v %+v, want %v %s", c.name, ok, got, c.ok, c.want)
		}
	}
}
