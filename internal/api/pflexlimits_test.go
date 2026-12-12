package api

import (
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

// Near limit only on the host's own numbers (one SDC), at 90% of a real
// limit; unknown or unlimited limits and shared volumes never raise it.
func TestPFDiskLimit(t *testing.T) {
	i := func(v int64) *int64 { return &v }
	f := func(v float64) *float64 { return &v }
	for _, tc := range []struct {
		name       string
		iops, mbps *int64
		sdcs       int
		pi, pm     *float64
		near       bool
		note       string
	}{
		{"iops at 90%", i(5000), i(200), 1, f(4500), f(10), true, ""},
		{"mbps at 95%", i(5000), i(200), 1, f(100), f(190), true, ""},
		{"under", i(5000), i(200), 1, f(4400), f(150), false, ""},
		{"shared volume hot", i(5000), i(200), 4, f(4900), f(10), false, "share is not stored"},
		{"shared volume cool", i(5000), i(200), 4, f(100), f(10), false, "under 90%"},
		{"unlimited", i(0), i(0), 1, f(1e6), f(1e4), false, "no limit"},
		{"not known", nil, nil, 1, f(1e6), f(1e4), false, "not known"},
		{"no numbers", i(5000), nil, 1, nil, nil, false, "no volume numbers"},
		{"iops unlimited, mbps hot", i(0), i(100), 1, f(1e6), f(95), true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := pfDiskLimit(topology.PFLimit{IOPS: tc.iops, MBps: tc.mbps, SDCs: tc.sdcs}, tc.pi, tc.pm)
			if x.Near != tc.near || !strings.Contains(x.Note, tc.note) || x.Exact != (tc.sdcs == 1) {
				t.Errorf("got %+v", x)
			}
		})
	}
}

func TestPFLimitText(t *testing.T) {
	i := func(v int64) *int64 { return &v }
	for _, tc := range []struct {
		iops, mbps *int64
		want       string
	}{
		{i(5000), i(200), "5,000 IOPS / 200 MB/s"},
		{i(0), i(0), "unlimited"},
		{nil, nil, "not known"},
		{i(1234567), i(0), "1,234,567 IOPS / MB/s unlimited"},
		{i(100), nil, "100 IOPS / MB/s not known"},
	} {
		if got := pfLimitText(tc.iops, tc.mbps); got != tc.want {
			t.Errorf("%v %v: %q, want %q", tc.iops, tc.mbps, got, tc.want)
		}
	}
}
