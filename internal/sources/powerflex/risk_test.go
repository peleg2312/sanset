package powerflex

import (
	"encoding/json"
	"testing"
)

// TestPoolSettings: the pool list's settings fields, as 4.x sends them, as
// strings (3.6), null and absent (5.x).
func TestPoolSettings(t *testing.T) {
	for _, c := range []struct {
		name, body                 string
		nilWant                    bool
		rebuild, rebal             string // "", "true", "false"
		pol                        string
		high, crit                 int
		unlimited, capBad, capHigh bool
	}{
		{name: "4.x", body: `{"id":"p1","rebuildEnabled":true,"rebalanceEnabled":false,"rebuildIoPriorityPolicy":"unlimited","rebalanceIoPriorityPolicy":"favorAppIos",
			"capacityAlertHighThreshold":80,"capacityAlertCriticalThreshold":90,"capacityUsageState":"Critical"}`, rebuild: "true", rebal: "false", pol: "unlimited", high: 80, crit: 90, unlimited: true, capBad: true},
		{name: "strings", body: `{"id":"p1","rebuildEnabled":"false","capacityAlertCriticalThreshold":"85","capacityUsageState":"High"}`, rebuild: "false", crit: 85, capHigh: true},
		{name: "nulls", body: `{"id":"p1","rebuildEnabled":null,"rebuildIoPriorityPolicy":null,"capacityAlertCriticalThreshold":null}`, nilWant: true},
		{name: "absent", body: `{"id":"p1","sparePercentage":10}`, nilWant: true},
		{name: "threshold out of range", body: `{"id":"p1","capacityAlertCriticalThreshold":250,"rebuildIoPriorityPolicy":"limitNumOfConcurrentIos"}`, pol: "limitNumOfConcurrentIos"},
	} {
		var p gen2Pool
		if err := json.Unmarshal([]byte(c.body), &p); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		s := p.settings()
		if c.nilWant {
			if s != nil {
				t.Errorf("%s: %+v, want nil", c.name, s)
			}
			continue
		}
		if s == nil {
			t.Fatalf("%s: nil", c.name)
		}
		b := func(v *bool) string {
			if v == nil {
				return ""
			}
			if *v {
				return "true"
			}
			return "false"
		}
		n := func(v *int) int {
			if v == nil {
				return 0
			}
			return *v
		}
		if b(s.RebuildEnabled) != c.rebuild || b(s.RebalanceEnabled) != c.rebal || s.RebuildPolicy != c.pol || n(s.CapHighPct) != c.high || n(s.CapCritPct) != c.crit ||
			PolicyUnlimited(s.RebuildPolicy) != c.unlimited || CapStateBad(s.CapState) != c.capBad || CapStateHigh(s.CapState) != c.capHigh {
			t.Errorf("%s: %+v", c.name, s)
		}
	}
}

func TestNetUsedPct(t *testing.T) {
	raw := func(s string) map[string]json.RawMessage {
		var m map[string]json.RawMessage
		json.Unmarshal([]byte(s), &m)
		return m
	}
	if v := netUsedPct(raw(`{"netCapacityInUseInKb":920,"netUnusedCapacityInKb":80}`)); v == nil || *v != 92 {
		t.Errorf("92: %v", v)
	}
	if v := netUsedPct(raw(`{"netCapacityInUseInKb":920}`)); v != nil {
		t.Errorf("half: %v", *v)
	}
	if v := netUsedPct(raw(`{"netCapacityInUseInKb":0,"netUnusedCapacityInKb":0}`)); v != nil {
		t.Errorf("empty: %v", *v)
	}
}

func TestSDSInstantMaintenance(t *testing.T) {
	for _, c := range []struct {
		state, typ string
		want       bool
	}{
		{"InMaintenance", "InstantMaintenance", true},
		{"SetMaintenanceInProgress", "InstantMaintenance", true},
		{"InMaintenance", "", true}, // 3.0-3.5: instant only
		{"InMaintenance", "ProtectedMaintenance", false},
		{"MaintenanceAbortedBySystem", "InstantMaintenance", false},
		{"NoMaintenance", "NoMaintenance", false},
		{"", "", false},
	} {
		if got := SDSInstantMaintenance(c.state, c.typ); got != c.want {
			t.Errorf("%s/%s: %v", c.state, c.typ, got)
		}
	}
}
