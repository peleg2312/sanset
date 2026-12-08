package investigate

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Window limits.
const (
	DefaultWindow = 3 * time.Hour
	MaxBack       = 30 * 24 * time.Hour // metrics and change history kept at least this long
	minWindow     = 30 * time.Minute
)

var (
	reLast      = regexp.MustCompile(`\b(?:last|past|previous)\s+(\d{1,3})\s*(minutes?|mins?|m|hours?|hrs?|h|days?|d|weeks?|w)\b`)
	reLastOne   = regexp.MustCompile(`\b(?:last|past|previous)\s+(hour|day|week)\b`)
	reSinceDay  = regexp.MustCompile(`\bsince\s+(?:last\s+)?(monday|tuesday|wednesday|thursday|friday|saturday|sunday|mon|tue|tues|wed|thu|thur|thurs|fri|sat|sun)\b`)
	reOnDay     = regexp.MustCompile(`\bon\s+(?:last\s+)?(monday|tuesday|wednesday|thursday|friday|saturday|sunday)\b`)
	reDate      = regexp.MustCompile(`\b(20\d\d)-(\d\d)-(\d\d)(?:[ t](\d{1,2}):(\d\d))?\b`)
	reBetween   = regexp.MustCompile(`\b(?:between|from)\s+` + clock + `\s*(?:and|to|-|until|till)\s*` + clock)
	reSinceTime = regexp.MustCompile(`\bsince\s+` + clock)
	reAt        = regexp.MustCompile(`\b(?:at|around|about|near|~)\s*` + clock)
	reBareTime  = regexp.MustCompile(`\b(\d{1,2}):(\d\d)\b`)
	reAmPm      = regexp.MustCompile(`\b(\d{1,2})(?::(\d\d))?\s*(am|pm)\b`)
)

// clock matches 02:00, 2:30, 2am, 14h (three groups: hour, minute, am/pm).
const clock = `(\d{1,2})(?::(\d\d))?\s*(am|pm|h)?\b`

var weekdays = map[string]time.Weekday{
	"sunday": time.Sunday, "sun": time.Sunday, "monday": time.Monday, "mon": time.Monday,
	"tuesday": time.Tuesday, "tue": time.Tuesday, "tues": time.Tuesday, "wednesday": time.Wednesday, "wed": time.Wednesday,
	"thursday": time.Thursday, "thu": time.Thursday, "thur": time.Thursday, "thurs": time.Thursday,
	"friday": time.Friday, "fri": time.Friday, "saturday": time.Saturday, "sat": time.Saturday,
}

func day(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
}

// lastWeekday is the most recent start of weekday wd at or before now (today counts).
func lastWeekday(now time.Time, wd time.Weekday) time.Time {
	back := (int(now.Weekday()) - int(wd) + 7) % 7
	return day(now).AddDate(0, 0, -back)
}

func hm(h, m, ampm string) (int, int, bool) {
	hh, err := strconv.Atoi(h)
	if err != nil {
		return 0, 0, false
	}
	mm := 0
	if m != "" {
		mm, _ = strconv.Atoi(m)
	}
	switch ampm {
	case "am":
		if hh == 12 {
			hh = 0
		}
	case "pm":
		if hh < 12 {
			hh += 12
		}
	case "h":
	case "":
		if m == "" { // a bare number is not a time ("at 3 hosts")
			return 0, 0, false
		}
	}
	if hh > 23 || mm > 59 {
		return 0, 0, false
	}
	return hh, mm, true
}

// clockAt is the most recent hh:mm at or before limit.
func clockAt(limit time.Time, hh, mm int) time.Time {
	t := day(limit).Add(time.Duration(hh)*time.Hour + time.Duration(mm)*time.Minute)
	if t.After(limit) {
		t = t.AddDate(0, 0, -1)
	}
	return t
}

// ParseWindow reads the time window from a ticket or complaint, in loc
// (the site's time zone), relative to now. Plain rules, no model: "since
// Tuesday", "yesterday", "last night", "this morning", "last 6 hours",
// "between 01:00 and 03:00", "on 2026-12-05", and a worst moment ("worst at
// 02:00", "around 2am"). No time in the text: the last 3 hours, Guessed.
// The window never starts more than 30 days back nor ends after now.
func ParseWindow(text string, now time.Time, loc *time.Location) Window {
	if loc == nil {
		loc = time.Local
	}
	now = now.In(loc)
	s := strings.ToLower(text)
	var w Window
	var said []string
	set := func(from, to time.Time, words string) {
		if w.From.IsZero() {
			w.From, w.To = from, to
			said = append(said, strings.TrimSpace(words))
		}
	}
	if m := reBetween.FindStringSubmatch(s); m != nil {
		h1, m1, ok1 := hm(m[1], m[2], m[3])
		h2, m2, ok2 := hm(m[4], m[5], m[6])
		if !ok1 && ok2 && m[3] == "" && m[2] == "" && m[6] != "h" && m[6] != "" {
			h1, m1, ok1 = hm(m[1], "", m[6]) // "between 1 and 3am"
		}
		if ok1 && ok2 {
			end := clockAt(now, h2, m2)
			start := clockAt(end, h1, m1)
			set(start, end, m[0])
		}
	}
	if m := reDate.FindStringSubmatch(s); m != nil {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		start := time.Date(y, time.Month(mo), d, 0, 0, 0, 0, loc)
		if m[4] != "" {
			h, _ := strconv.Atoi(m[4])
			mi, _ := strconv.Atoi(m[5])
			f := start.Add(time.Duration(h)*time.Hour + time.Duration(mi)*time.Minute)
			w.Focus = &f
		}
		set(start, start.AddDate(0, 0, 1), m[0])
	}
	if m := reLast.FindStringSubmatch(s); m != nil {
		n, _ := strconv.Atoi(m[1])
		var unit time.Duration
		switch m[2][0] {
		case 'm':
			unit = time.Minute
		case 'h':
			unit = time.Hour
		case 'd':
			unit = 24 * time.Hour
		case 'w':
			unit = 7 * 24 * time.Hour
		}
		set(now.Add(-time.Duration(n)*unit), now, m[0])
	}
	if m := reLastOne.FindStringSubmatch(s); m != nil {
		d := map[string]time.Duration{"hour": time.Hour, "day": 24 * time.Hour, "week": 7 * 24 * time.Hour}[m[1]]
		set(now.Add(-d), now, m[0])
	}
	if m := reSinceDay.FindStringSubmatch(s); m != nil {
		set(lastWeekday(now, weekdays[m[1]]), now, m[0])
	}
	if m := reOnDay.FindStringSubmatch(s); m != nil {
		d := lastWeekday(now, weekdays[m[1]])
		if d.Equal(day(now)) {
			d = d.AddDate(0, 0, -7)
		}
		set(d, d.AddDate(0, 0, 1), m[0])
	}
	if m := reSinceTime.FindStringSubmatch(s); m != nil {
		if h, mi, ok := hm(m[1], m[2], m[3]); ok {
			set(clockAt(now, h, mi), now, m[0])
		}
	}
	switch {
	case strings.Contains(s, "since yesterday"):
		set(day(now).AddDate(0, 0, -1), now, "since yesterday")
	case strings.Contains(s, "last night") || strings.Contains(s, "overnight") || strings.Contains(s, "tonight"):
		y := day(now).AddDate(0, 0, -1)
		set(y.Add(20*time.Hour), day(now).Add(8*time.Hour), "last night")
	case strings.Contains(s, "yesterday"):
		set(day(now).AddDate(0, 0, -1), day(now), "yesterday")
	case strings.Contains(s, "this morning"):
		set(day(now).Add(6*time.Hour), day(now).Add(12*time.Hour), "this morning")
	case strings.Contains(s, "this afternoon"):
		set(day(now).Add(12*time.Hour), day(now).Add(18*time.Hour), "this afternoon")
	case strings.Contains(s, "today"):
		set(day(now), now, "today")
	case strings.Contains(s, "this week"):
		set(lastWeekday(now, time.Sunday), now, "this week")
	}
	// The worst moment: "at 02:00", "around 2am", or a bare 02:00, outside
	// the words already read as the range.
	for _, x := range said {
		s = strings.Replace(s, x, " ", 1)
	}
	if w.Focus == nil {
		var h, mi int
		ok := false
		words := ""
		if m := reAt.FindStringSubmatch(s); m != nil {
			h, mi, ok = hm(m[1], m[2], m[3])
			words = m[0]
		}
		if !ok {
			if m := reAmPm.FindStringSubmatch(s); m != nil {
				h, mi, ok = hm(m[1], m[2], m[3])
				words = m[0]
			}
		}
		if !ok && w.From.IsZero() {
			if m := reBareTime.FindStringSubmatch(s); m != nil {
				h, mi, ok = hm(m[1], m[2], "")
				words = m[0]
			}
		}
		if ok {
			limit := now
			if !w.From.IsZero() && w.To.Before(now) {
				limit = w.To
			}
			f := clockAt(limit, h, mi)
			if !w.From.IsZero() && f.Before(w.From) {
				f = clockAt(now, h, mi) // outside the range: the latest one
			}
			w.Focus = &f
			said = append(said, strings.TrimSpace(words))
			if w.From.IsZero() {
				w.From, w.To = f.Add(-time.Hour), f.Add(time.Hour)
			}
		}
	}
	if w.From.IsZero() {
		w.From, w.To, w.Guessed = now.Add(-DefaultWindow), now, true
	}
	w = Clamp(w, now)
	w.Said = strings.Join(said, ", ")
	return w
}

// Clamp keeps a window inside the last 30 days, ending no later than now
// and at least 30 minutes long.
func Clamp(w Window, now time.Time) Window {
	if w.To.After(now) || w.To.IsZero() {
		w.To = now
	}
	if w.From.Before(now.Add(-MaxBack)) {
		w.From = now.Add(-MaxBack)
	}
	if w.To.Sub(w.From) < minWindow {
		w.From = w.To.Add(-minWindow)
	}
	if w.Focus != nil && (w.Focus.Before(w.From) || w.Focus.After(w.To)) {
		w.Focus = nil
	}
	return w
}
