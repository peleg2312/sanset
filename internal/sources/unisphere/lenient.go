package unisphere

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// Lenient reading of the numbers Unisphere sends. On a real Unisphere a
// metric or a capacity may come as a number, as a number in a string
// ("12.5", "1,024.00"), as "NaN" (Jackson writes a Java NaN as a string),
// "N/A", "-", null, or -1 for "not available". One such value must never
// cost the row, the instance or the array: it is left out and counted.

// notAvail are the strings that mean "no value" (lower case).
var notAvail = map[string]bool{"": true, "n/a": true, "na": true, "-": true, "--": true, "null": true, "none": true,
	"nan": true, "-nan": true, "infinity": true, "-infinity": true, "unknown": true, "not found": true, "not available": true}

var thousandsRe = regexp.MustCompile(`^-?\d{1,3}(,\d{3})+(\.\d+)?$`)

// lenientFloat reads a number written as text: "12.5", " 1,024.00 ", "45%".
func lenientFloat(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if notAvail[strings.ToLower(s)] {
		return 0, false
	}
	s = strings.TrimSpace(strings.TrimSuffix(s, "%"))
	if thousandsRe.MatchString(s) {
		s = strings.ReplaceAll(s, ",", "")
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

// numOf reads a number from a decoded JSON value: a number, a json.Number
// or a numeric string. ok is false for anything else (null, "N/A", NaN).
func numOf(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, !math.IsNaN(t) && !math.IsInf(t, 0)
	case json.Number:
		return lenientFloat(t.String())
	case string:
		return lenientFloat(t)
	}
	return 0, false
}

// unread says whether a decoded value was given but could not be read as a
// number (null and absent are "not given", not unreadable).
func unread(v any) bool {
	if v == nil {
		return false
	}
	_, ok := numOf(v)
	return !ok
}

// sizeOf reads a capacity given in unit (bytes per unit, e.g. GB for cap_gb):
// a number or numeric string is in that unit; a string with its own unit
// ("1.5 TB", "800GB") is read with that unit (kuparashit.ParseSize).
func sizeOf(v any, unit float64) (int64, bool) {
	if f, ok := numOf(v); ok {
		if f < 0 || f*unit > math.MaxInt64/2 {
			return 0, false
		}
		return int64(f * unit), true
	}
	s, isStr := v.(string)
	if !isStr || notAvail[strings.ToLower(strings.TrimSpace(s))] {
		return 0, false
	}
	b, _ := json.Marshal(s)
	n, err := kuparashit.ParseSize(b)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// perfValue reads one performance metric. ok is false when the value is
// absent or not a usable number; bad is true when a value was given but is
// unusable ("NaN", "N/A", a negative "not available" such as -1), so the
// caller can count it. null is neither ok nor bad.
func perfValue(raw json.RawMessage) (f float64, ok, bad bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return 0, false, false
	}
	switch raw[0] {
	case '"':
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return 0, false, true
		}
		f, ok = lenientFloat(s)
	case '{', '[', 't', 'f':
		return 0, false, false // not a metric (a nested object, a flag)
	default:
		ok = json.Unmarshal(raw, &f) == nil
	}
	if !ok || f < 0 || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false, true
	}
	return f, true, false
}

// perfTime reads an interval timestamp: epoch milliseconds (as Unisphere
// documents), also as a float (1.7650875e12) or a numeric string, epoch
// seconds (any value below 1e11), or an RFC 3339 time with its zone.
func perfTime(raw json.RawMessage) (time.Time, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return time.Time{}, false
	}
	var f float64
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return time.Time{}, false
		}
		s = strings.TrimSpace(s)
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.UTC(), true
		}
		var ok bool
		if f, ok = lenientFloat(s); !ok {
			return time.Time{}, false
		}
	} else if json.Unmarshal(raw, &f) != nil {
		return time.Time{}, false
	}
	if f <= 0 || math.IsNaN(f) || math.IsInf(f, 0) {
		return time.Time{}, false
	}
	if f < 1e11 { // seconds: 1e11 ms is 1973, 1e11 s is year 5138
		return time.Unix(int64(f), 0).UTC(), true
	}
	return time.UnixMilli(int64(f)).UTC(), true
}

// rowTime is the row's Timestamp (any case).
func rowTime(row map[string]json.RawMessage) (time.Time, bool) {
	if v, ok := row["Timestamp"]; ok {
		return perfTime(v)
	}
	for k, v := range row {
		if strings.EqualFold(k, "timestamp") {
			return perfTime(v)
		}
	}
	return time.Time{}, false
}

// badValues counts, in a category answer, the kept values SANset could not
// read and the rows without a readable timestamp, with one example of each,
// for the source's problems and the probe.
type badValues struct {
	Values, Rows int
	Example      string
}

// String is the plain line for the problems list and the probe.
func (b badValues) String() string {
	var parts []string
	if b.Values > 0 {
		parts = append(parts, fmt.Sprintf("%d values SANset cannot read", b.Values))
	}
	if b.Rows > 0 {
		parts = append(parts, fmt.Sprintf("%d rows without a readable timestamp", b.Rows))
	}
	return strings.Join(parts, ", ") + " (e.g. " + b.Example + "): left out"
}

func (b *badValues) add(o badValues) {
	b.Values += o.Values
	b.Rows += o.Rows
	if b.Example == "" {
		b.Example = o.Example
	}
}

func scanBad(category string, m CategoryMetrics) badValues {
	var b badValues
	for _, inst := range m.MetricInstances {
		for _, row := range inst.Metrics {
			if _, ok := rowTime(row); !ok {
				b.Rows++
				if b.Example == "" {
					b.Example = inst.ID + " timestamp " + clip(row["Timestamp"])
				}
				continue
			}
			for k, v := range row {
				if strings.EqualFold(k, "timestamp") || !keepField(category, k) {
					continue
				}
				if _, _, bad := perfValue(v); bad {
					b.Values++
					if b.Example == "" {
						b.Example = inst.ID + " " + k + " " + clip(v)
					}
				}
			}
		}
	}
	return b
}

func clip(raw json.RawMessage) string {
	s := string(raw)
	if s == "" {
		s = "(none)"
	}
	if len(s) > 24 {
		s = s[:24] + "..."
	}
	return s
}
