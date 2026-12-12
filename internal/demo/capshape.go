package demo

import "math"

// capWave is the day's shape of a pool's used space on top of its trend: it
// climbs through the day as snapshots and logs grow and drops back at 02:00
// when the nightly snapshot rotation deletes the oldest (0.4% of the pool at
// its peak). Its daily high is the same every day, so the forecast's slope
// (daily highs) does not change; the capacity graphs at 1 day and 7 days
// show the saw tooth real pools have. 0 for the normal (t < 0).
func capWave(key string, t, total float64) float64 {
	if t < 0 {
		return 0
	}
	day := math.Mod(st(t)-2*3600, 86400) / 86400
	if day < 0 {
		day++
	}
	return total * (0.0025 + 0.0015*frac(key+"wave")) * day
}

// pfGrowPerDay: PowerFlex pools grow 0.03% to 0.08% of their usable space a
// day (they were flat), so the capacity graphs and top growers have them too.
func pfGrowPerDay(system, pool string, usable float64) float64 {
	return usable * (0.0003 + 0.0005*frac(system+pool+"grow"))
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}
