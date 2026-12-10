package mds

import (
	"strconv"
	"testing"
	"time"
)

func withLocal(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Skip("no tzdata: ", err)
	}
	old := time.Local
	time.Local = loc
	t.Cleanup(func() { time.Local = old })
	return loc
}

func TestClockZone(t *testing.T) {
	jer := withLocal(t, "Asia/Jerusalem")
	cases := []struct {
		name    string
		body    any
		now     time.Time
		wantOff int
		local   bool
		ok      bool
	}{
		{"text winter IST", "12:34:56.789 IST Wed Dec 09 2026\nTime source is NTP\n", time.Date(2026, 12, 9, 10, 34, 58, 0, time.UTC), 7200, true, true},
		{"json summer IDT", map[string]any{"simple_time": "12:34:56.789 IDT Wed Jul 08 2026"}, time.Date(2026, 7, 8, 9, 34, 57, 0, time.UTC), 10800, true, true},
		{"switch in UTC while site is Israel", map[string]any{"simple_time": "10:34:56.789 UTC Wed Dec 09 2026"}, time.Date(2026, 12, 9, 10, 34, 57, 0, time.UTC), 0, false, true},
		{"no zone token, nested", map[string]any{"TABLE": map[string]any{"ROW": []any{"10:34:56 Wed Dec 09 2026"}}}, time.Date(2026, 12, 9, 8, 34, 57, 0, time.UTC), 7200, true, true},
		{"split over keys", map[string]any{"time": "12:34:56.789", "timezone": "IST", "date": "Wed Dec 09 2026"}, time.Date(2026, 12, 9, 10, 34, 58, 0, time.UTC), 7200, true, true},
		{"unix date order", "Wed Dec 09 12:34:56 IST 2026", time.Date(2026, 12, 9, 10, 34, 58, 0, time.UTC), 7200, true, true},
		{"iso", map[string]any{"current_time": "2026-12-09T12:34:56.789"}, time.Date(2026, 12, 9, 10, 34, 58, 0, time.UTC), 7200, true, true},
		{"garbage", "% Invalid command", time.Now(), 0, false, false},
		{"absurd skew", "12:00:00.000 UTC Wed Dec 09 2026", time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC), 0, false, false},
	}
	for _, c := range cases {
		loc, ok := ClockZone(c.body, c.now)
		if ok != c.ok {
			t.Fatalf("%s: ok=%v", c.name, ok)
		}
		if !ok {
			continue
		}
		if _, off := c.now.In(loc).Zone(); off != c.wantOff {
			t.Errorf("%s: offset %d, want %d", c.name, off, c.wantOff)
		}
		if (loc == jer) != c.local {
			t.Errorf("%s: process zone used = %v, want %v", c.name, loc == jer, c.local)
		}
	}
}

// Events printed in Israel time: 7-day window edges and DST (clocks went back
// on 2026-10-25), read as UTC they were 2-3 h off.
func TestSwitchTimeZone(t *testing.T) {
	jer := withLocal(t, "Asia/Jerusalem")
	for _, c := range []struct {
		s    string
		want time.Time
	}{
		{"Thu Dec 3 10:11:12 2026", time.Date(2026, 12, 3, 8, 11, 12, 0, time.UTC)},
		{"Sat Oct 24 10:00:00 2026", time.Date(2026, 10, 24, 7, 0, 0, 0, time.UTC)}, // still DST (+3)
		{"Sun Oct 25 10:00:00 2026", time.Date(2026, 10, 25, 8, 0, 0, 0, time.UTC)}, // back to +2
	} {
		got, ok := parseSwitchTimeIn(c.s, jer)
		if !ok || !got.Equal(c.want) {
			t.Errorf("%s: %v %v, want %v", c.s, got, ok, c.want)
		}
	}
	// A creditmon event 6 h 59 min before the 7-day edge by switch clock:
	// counted in Israel time (it is 6 h 59 min...), and one just beyond is not.
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC) // 12:00 on the switch
	body := "Interface: fc1/1\n1. Wed Dec  2 12:30:00 2026\n2. Wed Dec  2 11:30:00 2026\n"
	for _, c := range []struct {
		loc  *time.Location
		want float64
	}{{jer, 1}, {time.UTC, 2}} {
		h := &Health{Values: map[string]float64{}, Details: map[string]string{}}
		parseCreditLossText(body, h, &keySet{loc: c.loc}, now)
		if h.Values["credit_loss_7d"] != c.want {
			t.Errorf("loc %v: credit_loss_7d %v, want %v", c.loc, h.Values["credit_loss_7d"], c.want)
		}
	}
}

// Both ends of an FI uplink use the FC rule: 32 Gbps carries 3.2 GB/s, so
// 1.6 GB/s is 50% on the UCS side exactly as on the MDS side.
func TestFCLineRateSameBothEnds(t *testing.T) {
	for _, g := range []float64{8, 16, 32, 64} {
		p := Port{Name: "fc1/1", Speed: strconv.Itoa(int(g)) + " Gbps"}
		if got, want := FCLineRateBytes(g), p.LineRateBytes(); got != want || got != g*100e6 {
			t.Errorf("%vG: UCS side %v, MDS side %v", g, got, want)
		}
	}
	if u := 1.6e9 / FCLineRateBytes(32); u != 0.5 {
		t.Errorf("util %v", u)
	}
}
