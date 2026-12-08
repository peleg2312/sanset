// Package aiguard checks text a model wrote against the data it was given.
//
// Every number (with its unit: ms, %, GB/TiB, IOPS, MB/s, days, counts,
// dates and times) and every object name (VMs, hosts, storage groups, NAA
// ids, WWPNs, arrays, switches, ports) in the answer must appear in the
// evidence: the tool results and the question the model saw. Rounding and
// unit changes are allowed (12.34 ms reads as 12.3 ms; 1536 GiB as 1.5 TiB;
// 0.85 as 85 %), as are ratios and percentages of two evidence numbers
// (20 ms against 5 ms is "4x"). What is left is returned with its sentence,
// so the UI can mark it "not found in the data".
//
// The guard never changes or blocks an answer by itself; callers decide
// (Ask marks the words, incident titles fall back to SANset's own).
package aiguard

import (
	"encoding/json"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Unsupported is one number or name in the answer that the evidence does not hold.
type Unsupported struct {
	Kind     string // number | name | date
	Text     string // as written in the answer, e.g. "14.2 ms"
	Sentence string // the sentence it is in
	Why      string // "not found in the data", "not a known object"
}

// Result is the whole check.
type Result struct {
	Checked     int           // numbers, dates and names looked at
	Unsupported []Unsupported // what the evidence does not hold
}

// OK says the answer holds nothing unsupported.
func (r Result) OK() bool { return len(r.Unsupported) == 0 }

// Options tune a check.
type Options struct {
	// Known says whether a name is an object SANset knows (topology search).
	// A name-like word (digits with - _ / . :) that is in neither the
	// evidence nor Known is flagged "not a known object". nil: name-like
	// words not in the evidence are flagged "not found in the data".
	Known func(name string) bool
	// Loc is the time zone the answer may write times in (evidence
	// timestamps are RFC 3339). nil: UTC and local.
	Loc *time.Location
}

// Check is the plain form: what in report the evidence does not hold.
// It matches the investigation agent's local Check, so either can be swapped in.
func Check(report string, evidence []string) []Unsupported {
	return CheckWith(report, evidence, Options{}).Unsupported
}

// CheckWith checks answer against evidence.
func CheckWith(answer string, evidence []string, o Options) Result {
	ev := newEvidence(evidence, o.Loc)
	var res Result
	seen := map[string]bool{}
	add := func(kind, text, sentence, why string) {
		k := kind + "\x00" + strings.ToLower(text)
		if seen[k] {
			return
		}
		seen[k] = true
		res.Unsupported = append(res.Unsupported, Unsupported{Kind: kind, Text: text, Sentence: strings.TrimSpace(sentence), Why: why})
	}
	for _, sent := range sentences(answer) {
		masked := []byte(sent)
		mask := func(a, b int) {
			for i := a; i < b; i++ {
				masked[i] = ' '
			}
		}
		// Links and code fences: the target of a markdown link is SANset's own path.
		for _, m := range reLinkTarget.FindAllStringIndex(sent, -1) {
			mask(m[0], m[1])
		}
		// 1. Names (masked so their digits are not read as numbers).
		for _, m := range reName.FindAllStringIndex(string(masked), -1) {
			tok := strings.Trim(sent[m[0]:m[1]], ".:/-")
			if tok == "" || !nameLike(tok) {
				continue
			}
			mask(m[0], m[1])
			res.Checked++
			if ev.hasName(tok) {
				continue
			}
			switch {
			case o.Known == nil:
				add("name", tok, sent, "not found in the data")
			case o.Known(tok):
				add("name", tok, sent, "not found in the data")
			default:
				add("name", tok, sent, "not a known object")
			}
		}
		// 2. Dates and times.
		s := string(masked)
		for _, re := range []*regexp.Regexp{reISODate, reMonDate, reDayMon, reClock} {
			for _, m := range re.FindAllStringSubmatchIndex(s, -1) {
				text := s[m[0]:m[1]]
				res.Checked++
				if !ev.hasDate(re, s, m) {
					add("date", strings.TrimSpace(text), sent, "not found in the data")
				}
				mask(m[0], m[1])
				s = string(masked)
			}
		}
		// 3. Numbers with their units.
		var nums []float64
		for _, m := range reNumber.FindAllStringSubmatchIndex(s, -1) {
			raw := s[m[2]:m[3]]
			unit := ""
			if m[6] >= 0 {
				unit = s[m[6]:m[7]]
			}
			// "1." "2." at the start of a list line is numbering, not data.
			if m[2] == firstNonSpace(s) && m[6] < 0 && reListNum.MatchString(s[m[2]:]) {
				continue
			}
			v, dec, ok := parseNum(raw)
			if !ok {
				continue
			}
			if m[4] >= 0 && s[m[4]:m[5]] != "" { // 36k
				switch strings.ToLower(s[m[4]:m[5]]) {
				case "k":
					v *= 1e3
				case "m":
					v *= 1e6
				}
			}
			after := strings.ToLower(strings.TrimSpace(s[m[1]:min(len(s), m[1]+6)]))
			if strings.HasPrefix(after, "ago") {
				continue // relative to now: derived, not checked
			}
			nums = append(nums, v)
			res.Checked++
			if !ev.hasNumber(v, dec, unitOf(unit), nums) {
				add("number", strings.TrimSpace(s[m[0]:m[1]]), sent, "not found in the data")
			}
		}
	}
	return res
}

// ---- evidence ----

type evidence struct {
	text  string    // all of it, lower case, for names
	nums  []float64 // every number, sorted
	dates map[string]bool
	clock map[string]bool // "15:04" in every zone tried
}

func newEvidence(texts []string, loc *time.Location) *evidence {
	e := &evidence{dates: map[string]bool{}, clock: map[string]bool{}}
	var b strings.Builder
	locs := []*time.Location{time.UTC, time.Local}
	if loc != nil {
		locs = []*time.Location{loc, time.UTC}
	}
	addTime := func(t time.Time) {
		for _, l := range locs {
			lt := t.In(l)
			e.dates[lt.Format("2006-01-02")] = true
			e.clock[lt.Format("15:04")] = true
		}
	}
	for _, t := range texts {
		b.WriteString(strings.ToLower(t))
		b.WriteByte('\n')
		// Timestamps are dates, not numbers: their parts would support any small number.
		plain := reRFC3339.ReplaceAllString(t, " ")
		plain = reISODate.ReplaceAllString(plain, " ")
		for _, m := range reNumber.FindAllStringSubmatch(plain, -1) {
			if v, _, ok := parseNum(m[1]); ok {
				if m[2] != "" {
					switch strings.ToLower(m[2]) {
					case "k":
						v *= 1e3
					case "m":
						v *= 1e6
					}
				}
				e.nums = append(e.nums, v)
				if u := unitOf(m[3]); u.dim != "" && u.factor != 1 {
					e.nums = append(e.nums, v*u.factor) // "1.5 TiB" in a note: also as bytes
				}
			}
		}
		for _, m := range reRFC3339.FindAllString(t, -1) {
			if tt, err := time.Parse(time.RFC3339Nano, m); err == nil {
				addTime(tt)
			}
		}
		for _, m := range reISODate.FindAllString(t, -1) {
			e.dates[m[:10]] = true
		}
		for _, m := range reClock.FindAllString(t, -1) {
			e.clock[strings.TrimSpace(m)[:5]] = true
		}
		// Unix times in JSON (seconds or milliseconds) and array lengths.
		var v any
		if json.Unmarshal([]byte(t), &v) == nil {
			walk(v, func(x float64) {
				switch {
				case x > 1e9 && x < 4e9:
					addTime(time.Unix(int64(x), 0))
				case x > 1e12 && x < 4e12:
					addTime(time.UnixMilli(int64(x)))
				}
			}, func(n int) { e.nums = append(e.nums, float64(n)) })
		}
	}
	e.text = b.String()
	sort.Float64s(e.nums)
	e.nums = compact(e.nums)
	return e
}

func walk(v any, num func(float64), arr func(int)) {
	switch x := v.(type) {
	case float64:
		num(x)
	case []any:
		arr(len(x))
		for _, y := range x {
			walk(y, num, arr)
		}
	case map[string]any:
		for _, y := range x {
			walk(y, num, arr)
		}
	}
}

func compact(s []float64) []float64 {
	out := s[:0]
	for i, v := range s {
		if i == 0 || v != s[i-1] {
			out = append(out, v)
		}
	}
	return out
}

func (e *evidence) hasName(n string) bool {
	return strings.Contains(e.text, strings.ToLower(n))
}

var months = map[string]time.Month{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12}

func (e *evidence) hasDate(re *regexp.Regexp, s string, m []int) bool {
	g := func(i int) string {
		if m[2*i] < 0 {
			return ""
		}
		return s[m[2*i]:m[2*i+1]]
	}
	switch re {
	case reISODate:
		if !e.dates[g(0)[:10]] {
			return false
		}
		if c := g(1); c != "" {
			return e.hasClock(c)
		}
		return true
	case reMonDate, reDayMon:
		mon, day := g(1), g(2)
		if re == reDayMon {
			mon, day = g(2), g(1)
		}
		mo := months[strings.ToLower(mon)[:3]]
		d, _ := strconv.Atoi(day)
		for k := range e.dates {
			if t, err := time.Parse("2006-01-02", k); err == nil && t.Month() == mo && t.Day() == d {
				if c := g(3); c != "" {
					return e.hasClock(c)
				}
				return true
			}
		}
		return false
	case reClock:
		return e.hasClock(strings.TrimSpace(g(0)))
	}
	return true
}

// hasClock allows a minute either way (the model may round 14:05:40 up).
func (e *evidence) hasClock(c string) bool {
	t, err := time.Parse("15:04", strings.TrimSpace(c)[:min(5, len(strings.TrimSpace(c)))])
	if err != nil {
		return true
	}
	for _, d := range []time.Duration{0, -time.Minute, time.Minute} {
		if e.clock[t.Add(d).Format("15:04")] {
			return true
		}
	}
	return false
}

// unit is how a written unit relates to the numbers tools return.
type unit struct {
	dim    string    // "", time, size, rate, pct, ratio, dur
	factor float64   // to the base (ms, bytes, bytes/s, seconds)
	alts   []float64 // other scales the evidence may use for the same value
}

func unitOf(u string) unit {
	l := strings.ToLower(strings.TrimSpace(u))
	l = strings.TrimSuffix(l, ".")
	switch l {
	case "ms":
		return unit{dim: "time", factor: 1, alts: []float64{1, 1e-3, 1e3}} // ms, s, µs
	case "µs", "us":
		return unit{dim: "time", factor: 1e-3, alts: []float64{1, 1e-3, 1e-6}}
	case "s", "sec", "secs", "seconds", "second":
		return unit{dim: "dur", factor: 1, alts: []float64{1, 1e3, 1.0 / 60}}
	case "min", "mins", "minutes", "minute":
		return unit{dim: "dur", factor: 60, alts: []float64{1, 60, 60e3}}
	case "h", "hr", "hrs", "hours", "hour":
		return unit{dim: "dur", factor: 3600, alts: []float64{1, 60, 3600}}
	case "d", "day", "days":
		return unit{dim: "dur", factor: 86400, alts: []float64{1, 24, 86400}}
	case "%", "percent":
		return unit{dim: "pct", factor: 1, alts: []float64{1, 0.01}}
	case "x", "×", "times":
		return unit{dim: "ratio", factor: 1, alts: []float64{1}}
	case "iops", "io/s", "ops/s":
		return unit{dim: "rate", factor: 1, alts: []float64{1}}
	}
	sizes := map[string]float64{"b": 1, "kb": 1e3, "mb": 1e6, "gb": 1e9, "tb": 1e12, "pb": 1e15,
		"kib": 1 << 10, "mib": 1 << 20, "gib": 1 << 30, "tib": 1 << 40, "pib": 1 << 50}
	per := strings.HasSuffix(l, "/s")
	if f, ok := sizes[strings.TrimSuffix(l, "/s")]; ok {
		// Tools give bytes, KiB, MiB, GiB or TiB; GB in prose is often GiB.
		var alts []float64
		for _, b := range []float64{1, 1 << 10, 1 << 20, 1 << 30, 1 << 40, 1e3, 1e6, 1e9, 1e12} {
			alts = append(alts, f/b)
			if f >= 1e3 && l[1] == 'b' { // GB written for GiB
				bin := math.Pow(1024, math.Round(math.Log(f)/math.Log(1000)))
				alts = append(alts, bin/b)
			}
		}
		d := "size"
		if per {
			d = "rate"
		}
		return unit{dim: d, factor: f, alts: alts}
	}
	return unit{factor: 1, alts: []float64{1}}
}

// hasNumber: v as written (dec decimals) in unit u, against the evidence.
// same holds the numbers seen so far in this sentence (for ratios).
func (e *evidence) hasNumber(v float64, dec int, u unit, same []float64) bool {
	// Half a step of the last digit written, and 1% for prose rounding ("about 1.6 TiB").
	tol := 0.5*math.Pow(10, -float64(dec)) + 1e-9
	tol = math.Max(tol, math.Abs(v)*0.01)
	if u.dim == "" && dec == 0 && v >= 1000 {
		tol = math.Max(tol, math.Abs(v)*0.005) // "36,180" or "36k"
	}
	for _, a := range u.alts {
		if e.near(v*a, tol*a) {
			return true
		}
	}
	// A ratio or a percentage of two numbers: from the evidence, or two
	// numbers in the same sentence ("20 ms, 4x its normal 5 ms").
	if u.dim == "ratio" || u.dim == "pct" {
		r := v
		rt := tol
		if u.dim == "pct" {
			r, rt = v/100, tol/100
		}
		for _, a := range same {
			for _, b := range same {
				if b != 0 && a != b && math.Abs(a/b-r) <= rt {
					return true
				}
			}
		}
		if len(e.nums) <= 3000 { // bounded: 9M pairs at most
			for _, b := range e.nums {
				if b <= 0 {
					continue
				}
				if e.near(r*b, rt*b) {
					return true
				}
			}
		}
	}
	return false
}

// near: is any evidence number within tol of x?
func (e *evidence) near(x, tol float64) bool {
	i := sort.SearchFloat64s(e.nums, x-tol)
	return i < len(e.nums) && e.nums[i] <= x+tol
}

// ---- reading the answer ----

var (
	// a number, an optional k/M multiplier, and an optional unit
	reNumber  = regexp.MustCompile(`(?i)(?:^|[^\w.])(\d{1,3}(?:,\d{3})+(?:\.\d+)?|\d+(?:\.\d+)?)(?-i:(k|M)\b)?\s?(ms|µs|us|%|percent|×|x\b|times\b|iops\b|io/s|ops/s|[kmgtp]i?b/s|[kmgtp]i?b\b|b\b|seconds?\b|secs?\b|s\b|minutes?\b|mins?\b|min\b|hours?\b|hrs?\b|h\b|days?\b|d\b)?`)
	reListNum = regexp.MustCompile(`^\d{1,2}[.)]\s`)
	// object names: NAA ids, WWPNs, words with digits or _ - / . : inside
	reName       = regexp.MustCompile(`(?i)\bnaa\.[0-9a-f]{16,32}\b|\b[0-9a-f]{2}(?::[0-9a-f]{2}){7}\b|\b6[0-9a-f]{31}\b|[A-Za-z][A-Za-z0-9]*(?:[_\-/.:][A-Za-z0-9]+)+|[A-Za-z]+[0-9][A-Za-z0-9]*`)
	reISODate    = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}(?:[T ](\d{2}:\d{2})(?::\d{2})?(?:Z|[+-]\d{2}:?\d{2})?)?\b`)
	reMonDate    = regexp.MustCompile(`(?i)\b(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*\.?\s+(\d{1,2})\b(?:,?\s+(?:\d{4},?\s+)?(?:at\s+)?(\d{1,2}:\d{2}))?`)
	reDayMon     = regexp.MustCompile(`(?i)\b(\d{1,2})\s+(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*\b(?:,?\s+(?:\d{4},?\s+)?(?:at\s+)?(\d{1,2}:\d{2}))?`)
	reClock      = regexp.MustCompile(`\b([01]?\d|2[0-3]):[0-5]\d\b`)
	reRFC3339    = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`)
	reLinkTarget = regexp.MustCompile(`\]\([^)]*\)`)
	reHasDigit   = regexp.MustCompile(`\d`)
	reNumUnit    = regexp.MustCompile(`(?i)^\d+(?:\.\d+)?(?:ms|s|x|k|gb|tb|tib|gib|mb|kb|h|d|m|min)$`)
)

// words with digits that are not objects
var notNames = map[string]bool{"utf-8": true, "ipv4": true, "ipv6": true, "x86_64": true, "nx-os": true, "p99": true, "p95": true, "p50": true,
	"srdf/a": true, "srdf/s": true, "srdf/metro": true, "4k": true, "8k": true, "64k": true, "256k": true, "and/or": true, "i/o": true,
	"read/write": true, "x86": true, "x64": true, "tls1.2": true, "tls1.3": true, "v1": true, "v2": true, "nvme/fc": true, "fc-nvme": true, "e.g": true, "i.e": true, "n/a": true, "24x7": true, "mb/s": true, "gb/s": true, "kb/s": true, "io/s": true, "ops/s": true}

// nameLike: the word looks like an object name, not prose.
func nameLike(t string) bool {
	l := strings.ToLower(t)
	if notNames[l] || reNumUnit.MatchString(t) {
		return false
	}
	if strings.HasPrefix(l, "naa.") || strings.Count(l, ":") == 7 {
		return true
	}
	// Prose has hyphens and slashes ("read-only", "back-end"); names have digits or underscores.
	return reHasDigit.MatchString(t) || strings.Contains(t, "_")
}

// sentences splits on . ! ? followed by a space or line end, and on line breaks;
// decimal points and names with dots stay whole.
func sentences(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		end := c == '\n'
		if (c == '.' || c == '!' || c == '?') && (i+1 == len(s) || s[i+1] == ' ' || s[i+1] == '\n') {
			end = true
		}
		if end {
			if t := s[start : i+1]; strings.TrimSpace(t) != "" {
				out = append(out, t)
			}
			start = i + 1
		}
	}
	if t := s[start:]; strings.TrimSpace(t) != "" {
		out = append(out, t)
	}
	return out
}

func firstNonSpace(s string) int {
	for i, c := range s {
		if c != ' ' && c != '\t' && c != '-' && c != '*' && c != '>' {
			return i
		}
	}
	return -1
}

// parseNum reads "36,180" or "12.34": the value and its decimals.
func parseNum(raw string) (float64, int, bool) {
	r := strings.ReplaceAll(raw, ",", "")
	v, err := strconv.ParseFloat(r, 64)
	if err != nil {
		return 0, 0, false
	}
	dec := 0
	if i := strings.IndexByte(r, '.'); i >= 0 {
		dec = len(r) - i - 1
	}
	return v, dec, true
}
