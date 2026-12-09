package mds

import (
	"fmt"
	"regexp"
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
			for _, e := range x {
				walkS(e)
			}
		case []any:
			for _, e := range x {
				walkS(e)
			}
		}
	}
	walkS(body)
	for _, s := range found {
		m := clockRe.FindStringSubmatch(s)
		if m == nil {
			continue
		}
		wall, err := time.Parse("15:04:05 Jan 2 2006", fmt.Sprintf("%s %s %s %s", m[1], m[3], m[4], m[5]))
		if err != nil {
			continue
		}
		off := wall.Sub(now.UTC()).Round(15 * time.Minute)
		if off < -14*time.Hour || off > 14*time.Hour {
			continue
		}
		if _, lo := now.In(time.Local).Zone(); time.Duration(lo)*time.Second == off {
			return time.Local, true
		}
		return time.FixedZone(strings.ToUpper(m[2]), int(off/time.Second)), true
	}
	return nil, false
}
