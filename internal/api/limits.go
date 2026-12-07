package api

import (
	"sync/atomic"

	"github.com/peleg2312/sanset/internal/config"
)

// Thresholds for "slow" and "busy" (api.thresholds, changeable on the
// Settings screen). A VM or storage group is slow when its write latency now
// is at least SlowMs AND at least SlowRatio times its 4-week median. Switch
// port limits follow Cisco's congestion guidance; array limits are Dell's
// usual planning figures (docs/diagnosis.md).
var limits atomic.Pointer[config.Thresholds]

func init() {
	t := config.DefaultThresholds
	limits.Store(&t)
}

func lim() *config.Thresholds { return limits.Load() }

// SetThresholds replaces the limits for every Server in this process. Cached
// answers age out within their TTL (one minute at most).
func SetThresholds(t config.Thresholds) { limits.Store(&t) }
