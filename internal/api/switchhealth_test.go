package api

import (
	"strings"
	"testing"
)

func TestJudgeSwitches(t *testing.T) {
	fabric := map[string]string{"mds-a01": "A", "mds-a02": "A", "mds-b01": "B", "mds-b02": "B"}
	clean := func() map[string]float64 {
		return map[string]float64{"read_at": 1.7e9, "cpu_used_pct": 10, "mem_used_pct": 50, "bootflash_free_pct": 50,
			"cores": 0, "cfs_locks": 0, "zone_locks": 0, "fcns_local": 10, "flogi": 10, "module_versions": 1,
			"credit_loss_7d": 0, "uptime_seconds": 100 * 86400}
	}
	v := map[string]map[string]float64{"mds-a01": clean(), "mds-a02": clean(), "mds-b01": clean()}
	v["mds-a01"]["cores"], v["mds-a01"]["cores_7d"] = 1, 1
	v["mds-b01"]["bootflash_free_pct"] = 20
	delete(v["mds-a02"], "cpu_used_pct") // refused: unknown, but the switch is still "pass"
	d := map[string]map[string]string{"mds-a01": {"cores": "fcdomain 2026-12-05"}}
	r := judgeSwitches(fabric, v, d)
	order := []string{}
	for _, s := range r.Switches {
		order = append(order, s.Switch+":"+s.State)
	}
	want := []string{"mds-a01:fail", "mds-b01:warn", "mds-b02:unknown", "mds-a02:pass"}
	for i := range want {
		if i >= len(order) || order[i] != want[i] {
			t.Fatalf("order %v, want %v", order, want)
		}
	}
	if r.Fail != 1 || r.Warn != 1 || r.Pass != 1 || r.Unread != 1 || r.FailChecks != 1 || r.WarnChecks != 1 {
		t.Errorf("counts %+v", r)
	}
	if c := r.Switches[0].Checks[3]; c.Name != "cores" || c.Reason == "" || !strings.Contains(c.Reason, "fcdomain") {
		t.Errorf("cores check %+v", c)
	}
}

// A switch with no health read shows the newest reason; a read switch none.
func TestHealthWhy(t *testing.T) {
	out := judgeSwitches(map[string]string{"a": "A", "b": "B"}, map[string]map[string]float64{"b": {"read_at": 100}}, nil)
	healthWhy(out, map[string]float64{"a\x00old reason": 1, "a\x00health read continues next cycle: 3 of 10 commands read": 2, "b\x00x": 3})
	for _, s := range out.Switches {
		if s.Switch == "a" && s.Why != "health read continues next cycle: 3 of 10 commands read" || s.Switch == "b" && s.Why != "" {
			t.Errorf("%s: %q", s.Switch, s.Why)
		}
	}
}
