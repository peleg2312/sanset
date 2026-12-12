package demo

import (
	"sync/atomic"
	"time"
)

// The made-up curves (wobble, the routine day and week, hourly noise) read
// the sample time. A test can pin them with PinClock so every run sees the
// same values, whatever the wall clock: sample times stay real (the API asks
// "now" as usual), only the curves read them as ref - (now - t). So a
// question about the last hour reads the same hour before ref whenever it is
// asked, even late in a long test run.
// Nothing outside tests calls it; the live and browser demos follow the clock.
var (
	clockRef float64
	clockLoc *time.Location
)

// PinClock makes the curves read now as ref, in ref's zone. Call it once,
// before any test starts (TestMain). The 5-minute noise changes at ref's
// whole 5 minutes, so ref is moved 150 s into its 5 minutes: a question asked
// a second later still reads the same noise.
func PinClock(ref time.Time) {
	r := ref.Unix()
	clockRef = float64(r - r%300 + 150)
	clockLoc = ref.Location()
}

// st is the time the curves read for sample time t (t < 0 is "the normal").
func st(t float64) float64 {
	if t < 0 || clockRef == 0 {
		return t
	}
	return clockRef - (wall() - t)
}

// heldWall is the wall clock the curves read while HoldClock holds it (0: the real one).
var heldWall atomic.Int64

// wall is the wall clock the curves and "now" read: the real one, or the
// second HoldClock held.
func wall() float64 {
	if h := heldWall.Load(); h != 0 {
		return float64(h)
	}
	return wallSec()
}

// HoldClock makes the curves read the wall clock as it is now until release
// is called, so a test can compare two reads of the same window made seconds
// apart: with the clock moving, a sample can cross into the next 5 minutes'
// noise between them (PinClock keeps the curves on one moment of the week,
// but they still follow the wall clock). Sample times stay real. Tests only;
// not with tests that run beside it (t.Parallel).
func HoldClock() (release func()) {
	heldWall.Store(time.Now().Unix())
	return func() { heldWall.Store(0) }
}

// localAt is sample time t as a local time for the routine day and week.
func localAt(t float64) time.Time {
	tt := time.Unix(int64(st(t)), 0)
	if clockLoc != nil {
		return tt.In(clockLoc)
	}
	return tt
}
