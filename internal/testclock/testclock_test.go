package testclock

import (
	"testing"
	"time"
)

func TestZone(t *testing.T) {
	at := func(s string) time.Time { x, _ := time.Parse("2006-01-02 15:04", s); return x }
	cases := []struct {
		spec, now, want string // want: local "Mon 15:04"
	}{
		{"11:00", "2026-12-08 22:07", "Tue 11:00"}, // Tuesday evening UTC: today
		{"23:55", "2026-12-08 22:07", "Tue 23:55"}, // later today
		{"00:05", "2026-12-08 22:07", "Wed 00:05"}, // just after midnight, tomorrow
		{"11:00", "2026-12-12 09:00", "Fri 11:00"}, // Saturday morning: back to Friday
		{"11:00", "2026-12-12 15:00", "Sat 11:00"}, // no working day within a day: nearest
		{"11:00", "2026-12-13 15:00", "Mon 11:00"}, // Sunday: on to Monday
		{"11:00", "2026-12-13 05:00", "Sun 11:00"}, // no working day within a day: nearest
		{"sat 01:00", "2026-12-12 15:00", "Sat 01:00"},
		{"sun 01:00", "2026-12-12 15:00", "Sun 01:00"},
		{"Monday 11:00", "2026-12-13 15:00", "Mon 11:00"},
	}
	for _, c := range cases {
		loc, got, err := Zone(c.spec, at(c.now))
		if err != nil {
			t.Fatal(err)
		}
		if g := got.Format("Mon 15:04"); g != c.want {
			t.Errorf("%q at %s UTC: %s, want %s", c.spec, c.now, g, c.want)
		}
		if _, off := got.Zone(); off <= -86400 || off >= 86400 || loc == nil {
			t.Errorf("%q: offset %d", c.spec, off)
		}
		if b, err := got.MarshalJSON(); err != nil {
			t.Errorf("%q: JSON %v %s", c.spec, err, b)
		}
	}
	for _, bad := range []string{"25:00", "noon", "xyz 11:00"} {
		if _, _, err := Zone(bad, time.Now()); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}
