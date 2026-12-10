package collector

import (
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

// A source with an interval shorter than its slot keeps its slot inside the
// interval, so its pulls stay one interval apart.
func TestOffsetShortInterval(t *testing.T) {
	for _, tc := range []struct {
		typ string
		iv  time.Duration
	}{
		{config.TypePowerFlex, time.Minute},
		{config.TypeOCP, time.Minute},
		{config.TypeUCS, 30 * time.Second},
		{config.TypeKuparashit, time.Minute},
		{config.TypeAria, 30 * time.Second},
	} {
		src := config.Source{Name: "x-" + tc.typ, Type: tc.typ, Interval: config.Duration{Duration: tc.iv}}
		if got := offset(src, 0, 0); got < 0 || got >= tc.iv {
			t.Errorf("%s at %v: offset %v not inside the interval", tc.typ, tc.iv, got)
		}
	}
}
