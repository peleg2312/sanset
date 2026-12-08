package api

import "testing"

func TestSRDFSyncCheck(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	sync := map[string]float64{"A/SG1/10": 1, "": 1}
	tests := []struct {
		name       string
		sg         string
		now, norm  map[string]float64
		groupWrite *float64
		ok         bool
		state      string
	}{
		{"not in SRDF/S", "SG2", nil, nil, f(6), false, ""},
		{"no RDFS numbers", "SG1", nil, nil, f(6), true, "nodata"},
		{"normal", "SG1", map[string]float64{"A/10": 0.5}, map[string]float64{"A/10": 0.4}, f(1), true, "ok"},
		{"off its normal", "SG1", map[string]float64{"A/10": 4}, map[string]float64{"A/10": 0.5}, f(6), true, "bad"},
		{"half of a slow group's writes", "SG1", map[string]float64{"A/10": 3.2}, map[string]float64{"A/10": 2.5}, f(6), true, "bad"},
		{"half, group not slow", "SG1", map[string]float64{"A/10": 1.5}, map[string]float64{"A/10": 1.2}, f(2), true, "ok"},
	}
	for _, tc := range tests {
		c, ok := srdfSyncCheck("A", tc.sg, sync, tc.now, tc.norm, nil, tc.groupWrite)
		if ok != tc.ok || ok && c.State != tc.state {
			t.Errorf("%s: %v %q, want %v %q", tc.name, ok, c.State, tc.ok, tc.state)
		}
	}
}

func TestWritePendingCheck(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	for _, tc := range []struct {
		now   *float64
		state string
	}{{nil, "nodata"}, {f(20), "ok"}, {f(55), "warn"}, {f(82), "bad"}} {
		if c := writePendingCheck(tc.now, nil); c.State != tc.state {
			t.Errorf("%v: %s, want %s", tc.now, c.State, tc.state)
		}
	}
}
