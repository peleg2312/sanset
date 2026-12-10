package api

import (
	"strings"
	"testing"
)

// The datastore verdict must explain when the array and the VMs disagree
// (Gilad: "datastore shows 20 ms but every VM on it at 1 ms").
func TestDsVerdict(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	cases := []struct {
		name          string
		arr, med, max float64
		tone, has     string
	}{
		{"array slow, VMs fine", 20, 1, 1.5, "warn", "driven by a few VMs"},
		{"VMs slow, array fine", 1, 20, 25, "crit", "above the array"},
		{"both slow", 20, 18, 30, "crit", "array itself is slow"},
		{"agree", 0.7, 0.9, 1.7, "ok", "they agree"},
	}
	for _, c := range cases {
		p := &ObjPage{Metrics: []ObjMetric{
			{Key: "dev_w", Now: f(c.arr)}, {Key: "vm_w_med", Now: f(c.med)}, {Key: "vm_w_max", Now: f(c.max)},
		}}
		v := dsVerdict(p, 10)
		if len(v.Lines) == 0 || v.Lines[0].Tone != c.tone || !strings.Contains(v.Lines[0].Text, c.has) {
			t.Errorf("%s: got %+v", c.name, v.Lines)
		}
	}
}
