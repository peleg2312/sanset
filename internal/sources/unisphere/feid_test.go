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

// A release that lists front-end ports without the director type ("1D:4"):
// every port with a WWPN is Fibre Channel, so the lists spell it "FA-1D:4"
// and match the metrics' ids.
func TestFCDirectors(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"1D:4", "FA-1D:4"}, {"2d:5", "FA-2D:5"}, {"FA-3D:4", "FA-3D:4"}, {"fa-2d:5", "fa-2d:5"}, {"SE-1E:0", "SE-1E:0"}, {"1D", "1D"},
	} {
		if got := fcDirectors([]Port{{ID: c.in, WWPN: "50:00:09:73:00:00:00:00"}})[0].ID; got != c.want {
			t.Errorf("%q -> %q, want %q", c.in, got, c.want)
		}
	}
}

// The Array category's instance id is the 12-digit serial, however printed.
func TestArrayCategoryIDPadded(t *testing.T) {
	for _, c := range []struct{ cat, in, want string }{
		{"Array", "120000002", "000120000002"}, {"Array", "000120000003", "000120000003"}, {"Array", "FA-1D", "FA-1D"},
		{"FEPort", "1234", "1234"},
	} {
		body := `{"id":"` + c.cat + `","metric_instances":[{"id":"` + c.in + `","metrics":[{"Timestamp":1765087500000,"PercentBusy":1}]}]}`
		m := CategoryMetrics{keep: keepDecode(c.cat)}
		if err := m.DecodeStream(strings.NewReader(body)); err != nil {
			t.Fatal(err)
		}
		normArrayIDs(c.cat, &m)
		if len(m.MetricInstances) != 1 || m.MetricInstances[0].ID != c.want {
			t.Errorf("%s %q: %+v, want %q", c.cat, c.in, m.MetricInstances, c.want)
		}
	}
}
