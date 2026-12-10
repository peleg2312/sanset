package mds

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
)

// ClockCommand gives the switch's wall clock and zone. It is not in
// HealthCommands (NX-API takes 10 commands per call and that list is full):
// the collector asks it alone, at most every ClockEvery.
const ClockCommand = "show clock"

// ClockEvery: the zone changes only with DST or a config edit.
const ClockEvery = 6 * time.Hour

// "show clock" prints "12:34:56.789 IST Wed Dec 09 2026" (text; with
// | json, NX-OS puts the same string under simple_time). The zone token is
// optional (some releases print "UTC" only after "clock timezone").
// Format per Cisco NX-OS Fundamentals guide, "show clock"; the JSON key is
// not needed: any string in the body that has this shape is read.
var clockRe = regexp.MustCompile(`(\d{1,2}:\d{2}:\d{2})(?:\.\d+)?\s+(?:([A-Za-z]{1,6}|[+-]\d{1,2}(?::\d{2})?)\s+)?[A-Za-z]{3}\s+([A-Za-z]{3})\s+(\d{1,2})\s+(\d{4})`)

var (
	clockTimeOnly = regexp.MustCompile(`^\d{1,2}:\d{2}:\d{2}(\.\d+)?$`)
	clockUnixRe   = regexp.MustCompile(`(?:[A-Za-z]{3}\s+)?([A-Za-z]{3})\s+(\d{1,2})\s+(\d{1,2}:\d{2}:\d{2})(?:\.\d+)?\s+(?:([A-Za-z]{1,6})\s+)?(\d{4})`)
	clockISORe    = regexp.MustCompile(`(\d{4}-\d{2}-\d{2})[T ](\d{2}:\d{2}:\d{2})`)
)

// ClockZone works out the zone the switch prints its times in from one
// "show clock" answer read at now (UTC): the wall time minus now, to the
// nearest 15 minutes (the zone abbreviation, IST, is ambiguous and not used
// for the offset). If the process's own zone (TZ, Helm global.timeZone) has
// that offset now it is returned, so DST changes inside the 7-day windows are
// right; otherwise a fixed zone.
func ClockZone(body any, now time.Time) (*time.Location, bool) {
	var found []string
	var walkS func(v any)
	walkS = func(v any) {
		switch x := v.(type) {
		case string:
			found = append(found, x)
		case map[string]any:
			for _, k := range slices.Sorted(maps.Keys(x)) {
				walkS(x[k])
			}
		case []any:
			for _, e := range x {
				walkS(e)
			}
		}
	}
	walkS(body)
	// Other releases may split the answer over keys ({"time":..,"timezone":..,
	// "date":..}): the strings together are tried as one line too.
	if len(found) > 1 {
		var tm, other []string
		for _, f := range found {
			if clockTimeOnly.MatchString(strings.TrimSpace(f)) {
				tm = append(tm, strings.TrimSpace(f))
			} else {
				other = append(other, strings.TrimSpace(f))
			}
		}
		// time, then the zone token (short word), then the date
		slices.SortStableFunc(other, func(a, b string) int { return len(a) - len(b) })
		found = append(found, strings.Join(append(tm, other...), " "))
	}
	for _, s := range found {
		var wall time.Time
		var zone string
		if m := clockRe.FindStringSubmatch(s); m != nil {
			w, err := time.Parse("15:04:05 Jan 2 2006", fmt.Sprintf("%s %s %s %s", m[1], m[3], m[4], m[5]))
			if err != nil {
				continue
			}
			wall, zone = w, m[2]
		} else if m := clockUnixRe.FindStringSubmatch(s); m != nil { // "Wed Dec 09 12:34:56 UTC 2026"
			w, err := time.Parse("15:04:05 Jan 2 2006", fmt.Sprintf("%s %s %s %s", m[3], m[1], m[2], m[5]))
			if err != nil {
				continue
			}
			wall, zone = w, m[4]
		} else if m := clockISORe.FindStringSubmatch(s); m != nil { // "2026-12-09 12:34:56" / "2026-12-09T12:34:56.789"
			w, err := time.Parse("2006-01-02 15:04:05", m[1]+" "+m[2])
			if err != nil {
				continue
			}
			wall = w
		} else {
			continue
		}
		off := wall.Sub(now.UTC()).Round(15 * time.Minute)
		if off < -14*time.Hour || off > 14*time.Hour {
			continue
		}
		if _, lo := now.In(time.Local).Zone(); time.Duration(lo)*time.Second == off {
			return time.Local, true
		}
		return time.FixedZone(strings.ToUpper(zone), int(off/time.Second)), true
	}
	return nil, false
}
