package collector

import (
	"fmt"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

// 14 vCenters each get their own 5-second slot from 45 s on.
func TestVCenterOffsets(t *testing.T) {
	var srcs []config.Source
	for i := 0; i < 14; i++ {
		srcs = append(srcs, config.Source{Name: fmt.Sprintf("vc%02d", i+1), Type: config.TypeVCenter, Interval: config.Duration{Duration: 5 * time.Minute}})
	}
	offs := sourceOffsets(srcs)
	seen := map[time.Duration]bool{}
	for i, s := range srcs {
		o := offs[s.Name]
		if want := 45*time.Second + time.Duration(i)*5*time.Second; o != want {
			t.Errorf("%s: offset %v, want %v", s.Name, o, want)
		}
		if seen[o.Truncate(time.Second)] {
			t.Errorf("%s: two vCenters in the same second %v", s.Name, o)
		}
		seen[o.Truncate(time.Second)] = true
	}
}
