package mds

import (
	"strconv"
	"strings"
	"testing"
)

func TestParseDIRL(t *testing.T) {
	for _, tc := range []struct {
		name string
		body any
		want string // "port pct" joined by ", "
		ok   bool
	}{
		{"cisco json", jsonOf(t, `{"TABLE_interface_ingress_rate":{"ROW_interface_ingress_rate":[
			{"interface":"fc1/1","ingress_rate_perc":"90.0000","ingress_type":"static","prev_action":"-","time":"Thu Feb 25 07:40:12 2021\n"},
			{"interface":"port-channel 12","ingress_rate_perc":"40.0000","ingress_type":"dynamic","prev_action":"reduction","time":"x"}]},
			"dirl_configuration":{"recovery_rate_perc":"5","reduction_rate_perc":"50"}}`), "fc1/1 90, port-channel12 40", true},
		{"single row object", jsonOf(t, `{"TABLE_interface_ingress_rate":{"ROW_interface_ingress_rate":{"interface":"fc2/3","ingress_rate_perc":12.5}}}`), "fc2/3 12.5", true},
		{"none limited", jsonOf(t, `{"dirl_configuration":{"recovery_rate_perc":"5","reduction_rate_perc":"50"}}`), "", true},
		{"empty body", "", "", true},
		{"text", "DIRL reduction rate: 50%\nDIRL recovery rate: 5%\nInterface    Ingress-rate(%)  Rate-limit-type  Previous action  Last update time\n" +
			"fc1/1        90.0000          static           -                Thu Feb 25 07:40:12 2021\nport-channel12 40.0000 dynamic reduction Thu Feb 25 07:40:07 2021\n", "fc1/1 90, port-channel12 40", true},
		{"unknown layout", jsonOf(t, `{"TABLE_foo":{"ROW_foo":{"bar":1}}}`), "", false},
	} {
		ps, ok := ParseDIRL(tc.body)
		var got []string
		for _, p := range ps {
			got = append(got, p.Port+" "+strconv.FormatFloat(p.Pct, 'f', -1, 64))
		}
		if strings.Join(got, ", ") != tc.want || ok != tc.ok {
			t.Errorf("%s: %q %v, want %q %v", tc.name, strings.Join(got, ", "), ok, tc.want, tc.ok)
		}
	}
}

func TestDIRLConfigured(t *testing.T) {
	base := SampleConfig(SampleSpec{Switch: "mds-a1", Fabric: "A", Ports: 8})
	for _, tc := range []struct {
		level string
		want  bool
	}{{"none", false}, {"fpin", false}, {"flap", false}, {"dirl", true}, {"dirl+fpin", true}} {
		if got := DIRLConfigured(SampleProtect(base, tc.level, false)); got != tc.want {
			t.Errorf("%s: %v", tc.level, got)
		}
	}
}
