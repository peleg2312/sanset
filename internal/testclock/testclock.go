// Package testclock pins the local clock of a test binary, so tests whose
// answers follow the hour of day (the demo estate's routine day and week,
// what-if hour-of-week loads, quiet windows, "today" in reports) give the
// same result whenever CI runs them: evening, midnight, the backup window.
//
// Go reads the wall clock without libc, so faketime-like tools do not work;
// instead Pin sets time.Local to a fixed zone whose offset makes the local
// time now the hour asked for. time.Now() is unchanged (absolute time), and
// everything that reads local hours follows the one zone consistently.
//
// Only test mains import it (TestMain in internal/api and internal/demo).
package testclock

import (
	"fmt"
	"strings"
	"time"
)

// Env names the variable that moves the pinned clock, for sweeps:
// SANSET_TEST_CLOCK=23:55, =Sat 01:00, or =off for the machine's own zone.
const Env = "SANSET_TEST_CLOCK"

var weekdays = map[string]time.Weekday{"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday,
	"wed": time.Wednesday, "thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday}

// Zone is the fixed zone in which now reads as spec ("HH:MM" or "Mon HH:MM").
// The offset stays within a day (JSON and RFC 3339 refuse larger ones), so
// the day is today, yesterday or tomorrow (UTC): the asked weekday when one
// of them is, else a working day (Monday to Friday) when one of them is;
// the nearest of equals. got is the local time chosen.
func Zone(spec string, now time.Time) (loc *time.Location, got time.Time, err error) {
	spec = strings.ToLower(strings.TrimSpace(spec))
	want := time.Weekday(-1)
	if f := strings.Fields(spec); len(f) == 2 {
		wd, ok := weekdays[f[0][:min(3, len(f[0]))]]
		if !ok {
			return nil, time.Time{}, fmt.Errorf("%s: weekday %q", Env, f[0])
		}
		want, spec = wd, f[1]
	}
	hm, err := time.Parse("15:04", spec)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("%s: want HH:MM or Mon HH:MM, got %q", Env, spec)
	}
	now = now.UTC().Truncate(time.Minute)
	y, m, d := now.Date()
	best, bestScore := time.Duration(0), -1
	for _, dd := range []int{0, -1, 1} {
		t := time.Date(y, m, d+dd, hm.Hour(), hm.Minute(), 0, 0, time.UTC)
		off := t.Sub(now)
		if off <= -24*time.Hour || off >= 24*time.Hour {
			continue
		}
		score := 1 // the weekday asked, else a working day, else any; the nearest of equals
		if wd := t.Weekday(); want >= 0 && wd == want {
			score = 3
		} else if want < 0 && wd != time.Saturday && wd != time.Sunday {
			score = 2
		}
		if score > bestScore || score == bestScore && off.Abs() < best.Abs() {
			best, bestScore = off, score
		}
	}
	loc = time.FixedZone("pinned", int(best.Seconds()))
	return loc, now.In(loc), nil
}

// Pin sets time.Local from spec (Env's value; "" = def, "off" = leave the
// machine's zone). Call it first in TestMain, before any goroutine starts.
// It returns a line for the test log.
func Pin(spec, def string) string {
	if spec == "" {
		spec = def
	}
	if strings.EqualFold(spec, "off") {
		return "testclock: local time not pinned (" + time.Local.String() + ")"
	}
	loc, got, err := Zone(spec, time.Now())
	if err != nil {
		panic(err)
	}
	time.Local = loc
	pinned = got
	return "testclock: local time pinned to " + got.Format("Mon 2006-01-02 15:04 -0700") + " (" + Env + "=" + spec + ")"
}

var pinned time.Time

// Pinned is the local time Pin chose when it ran (zero when not pinned).
func Pinned() time.Time { return pinned }

// Ref is a fixed instant with the pinned clock's weekday, hour and minute
// (in the week of Monday 2026-12-07, Israel winter time), for code that must
// read the same moment on every run: the demo estate's curves (demo.PinClock).
// ok is false when the clock is not pinned.
func Ref() (ref time.Time, ok bool) {
	if pinned.IsZero() {
		return time.Time{}, false
	}
	day := 7 + (int(pinned.Weekday())+6)%7 // Monday 7 .. Sunday 13
	return time.Date(2026, 12, day, pinned.Hour(), pinned.Minute(), 0, 0, time.FixedZone("IST", 2*3600)), true
}
