package api

import (
	"time"
	// The image is FROM scratch: no /usr/share/zoneinfo. Embedded zone data
	// (~450 KB) lets TZ=Asia/Jerusalem (Helm global.timeZone) and the
	// browser's ?tz= work, so server-written times match the browser's.
	_ "time/tzdata"
)

// reportZone is the time zone a ?date= is a calendar day in: the browser's
// (?tz=, an IANA name such as Asia/Jerusalem) when it is valid, else the
// server's own (TZ, UTC in the pods). Without it a past day ran midnight to
// midnight UTC (02:00 to 02:00 in Israel), and the browser's "today" after
// local midnight was a day in the future for the server.
func reportZone(tz string) *time.Location {
	if tz == "" || len(tz) > 64 {
		return time.Local
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.Local
	}
	return loc
}

// siteStamp shows a stored RFC 3339 time (the topology's built_at is UTC
// text) in the site's time with its zone, like the other times in exports
// and reports. Text that is not a time is returned as it is.
func siteStamp(s string) string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return s
	}
	return t.In(time.Local).Format("2006-01-02 15:04:05 MST")
}
