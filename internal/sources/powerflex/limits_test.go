package powerflex

import (
	"encoding/json"
	"testing"
)

// mappedSdcInfo limitIops / limitBwInMbps: 0 = unlimited, absent or odd =
// not known (nil), never "unlimited".
func TestMappingLimits(t *testing.T) {
	i := func(v int64) *int64 { return &v }
	for _, tc := range []struct {
		name, raw  string
		sdcs       int
		iops, mbps *int64
		listed     bool // s1 has a Limits entry
	}{
		{"both set", `[{"sdcId":"s1","limitIops":5000,"limitBwInMbps":200}]`, 1, i(5000), i(200), true},
		{"unlimited", `[{"sdcId":"s1","limitIops":0,"limitBwInMbps":0}]`, 1, i(0), i(0), true},
		{"strings", `[{"sdcId":"s1","limitIops":"5,000","limitBwInMbps":"200"}]`, 1, i(5000), i(200), true},
		{"iops only", `[{"sdcId":"s1","limitIops":100}]`, 1, i(100), nil, true},
		{"absent (5.x)", `[{"sdcId":"s1","hostType":"SdcHost"}]`, 1, nil, nil, false},
		{"null and junk", `[{"sdcId":"s1","limitIops":null,"limitBwInMbps":"N/A"}]`, 1, nil, nil, false},
		{"negative", `[{"sdcId":"s1","limitIops":-1}]`, 1, nil, nil, false},
		{"blank sdc dropped", `[{"sdcId":" ","limitIops":5},{"sdcId":"s1"}]`, 1, nil, nil, false},
		{"null list", `null`, 0, nil, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var v wireVolume
			if err := json.Unmarshal([]byte(`{"id":"v1","mappedSdcInfo":`+tc.raw+`}`), &v); err != nil {
				t.Fatal(err)
			}
			sdcs, lim := v.mappings()
			if len(sdcs) != tc.sdcs {
				t.Fatalf("sdcs %q", sdcs)
			}
			l, ok := lim["s1"]
			if ok != tc.listed {
				t.Fatalf("listed %v, want %v (%+v)", ok, tc.listed, lim)
			}
			eq := func(a, b *int64) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }
			if !eq(l.IOPS, tc.iops) || !eq(l.MBps, tc.mbps) {
				t.Errorf("limit %+v", l)
			}
		})
	}
}
