package unisphere

import (
	"strings"
	"testing"
	"time"
)

func TestNormFEPort(t *testing.T) {
	pre := map[string]string{"1D": "FA-1D"}
	for _, tc := range []struct{ in, want string }{
		{"FA-1D:4", "FA-1D:4"}, {"fa-1d:4", "FA-1D:4"}, {"FA-1D:04", "FA-1D:4"}, {" FA-1D : 4", "FA-1D:4"},
		{"1D:4", "FA-1D:4"}, {"FA-1D", "FA-1D"}, {"1D", "FA-1D"}, {"2D:4", "2D:4"}, {"OR-1C:0", "OR-1C:0"}, {"FA-1D:00", "FA-1D:0"},
	} {
		if got := NormFEPort(tc.in, pre); got != tc.want {
			t.Errorf("NormFEPort(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// FEPort metric ids come out in one form whatever Unisphere answered.
func TestFEPortMetricIDsNormalised(t *testing.T) {
	ports := []Port{{ID: "FA-1D:4", WWPN: "50:00:09:73:00:a0:10:04"}}
	for _, id := range []string{"FA-1D:4", "1D:4", "fa-1d:04"} {
		body := `{"id":"FEPort","metric_instances":[{"id":"` + id + `","metrics":[{"Timestamp":1765087500000,"PercentBusy":12.5}]}]}`
		m := CategoryMetrics{keep: keepDecode("FEPort")}
		if err := m.DecodeStream(strings.NewReader(body)); err != nil {
			t.Fatal(err)
		}
		normFEIDs("FEPort", &m, ports)
		s, _ := toSamples("u1", "000120000001", "FEPort", m, time.Time{})
		var got string
		for _, x := range s {
			for _, l := range x.Labels {
				if l.Name == "id" {
					got = l.Value
				}
			}
		}
		if got != "FA-1D:4" {
			t.Errorf("id %q -> %q, want FA-1D:4", id, got)
		}
	}
}
