package topology

import (
	"context"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

// The limit each mapping sets on an SDC reaches the host's VM disks: kept,
// unlimited (0) kept as 0, absent as not known (nil).
func TestPFLimitsOnHost(t *testing.T) {
	const dev = "eui.7b2f7c3a3fa1e00f4a1b3c2d00000006"
	i := func(v int64) *int64 { return &v }
	for _, tc := range []struct {
		name       string
		lim        map[string]powerflex.SDCLimit
		host       string
		n          int
		iops, mbps *int64
	}{
		{"set", map[string]powerflex.SDCLimit{"s1": {IOPS: i(5000), MBps: i(200)}}, "esx1", 1, i(5000), i(200)},
		{"unlimited", map[string]powerflex.SDCLimit{"s1": {IOPS: i(0), MBps: i(0)}}, "esx1", 1, i(0), i(0)},
		{"not known", nil, "esx1", 1, nil, nil},
		{"other host", map[string]powerflex.SDCLimit{"s1": {IOPS: i(5)}}, "esx9", 0, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := pfImpactEstate(t, func(p *powerflex.Inventory) { p.Volumes[0].Limits = tc.lim })
			got, err := s.PFLimitsOnHost(context.Background(), "vc-x", tc.host, []string{dev, "naa.nothere"})
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != tc.n {
				t.Fatalf("got %+v", got)
			}
			if tc.n == 0 {
				return
			}
			g := got[0]
			eq := func(a, b *int64) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }
			if g.NAA != dev || g.System != "pflex-01" || g.Volume != "v6" || g.SDCs != 1 || !eq(g.IOPS, tc.iops) || !eq(g.MBps, tc.mbps) {
				t.Errorf("got %+v iops %v mbps %v", g, g.IOPS, g.MBps)
			}
		})
	}
}
