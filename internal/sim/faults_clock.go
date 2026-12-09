package sim

import "time"

// mdsClockBody is the answer of "show clock": the wall clock in the sim's own
// zone (TZ), as NX-OS prints it, under simple_time.
func mdsClockBody(now time.Time) map[string]any {
	return map[string]any{"simple_time": now.Format("15:04:05.000 MST Mon Jan 02 2006")}
}
