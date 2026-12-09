package demo

import "time"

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
	return clockRef - (wallSec() - t)
}

// localAt is sample time t as a local time for the routine day and week.
func localAt(t float64) time.Time {
	tt := time.Unix(int64(st(t)), 0)
	if clockLoc != nil {
		return tt.In(clockLoc)
	}
	return tt
}
