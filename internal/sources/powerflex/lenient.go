package powerflex

// Lenient decoding. Gateways on site do not all send what the API reference
// says: numbers come as numeric strings ("104857600", "1,024"), as floats
// (13.0, 1.048576e+08), or as null, "" and "N/A" when a value is not known.
// One such value must never fail a whole list (every volume of a system) or a
// whole statistics answer: it is read when it can be, else left out, counted
// and reported (Inventory.Problems, the probe).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// num reads a number sent as a JSON number or a numeric string (spaces,
// thousands commas and a trailing "KB" unit allowed). null, "", "N/A", "-",
// NaN and Inf are not numbers: false.
func num(raw json.RawMessage) (float64, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return 0, false
	}
	var f float64
	if json.Unmarshal(raw, &f) == nil {
		return f, true
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return 0, false
	}
	s = strings.TrimSpace(strings.ReplaceAll(s, ",", ""))
	if u := strings.ToUpper(s); strings.HasSuffix(u, "KB") {
		s = strings.TrimSpace(s[:len(s)-2])
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

// lnum is a struct field that never fails to decode: OK says whether the
// value was a number; Raw keeps what was sent when it was not (for reports).
type lnum struct {
	V   float64
	OK  bool
	Raw string
}

func (n *lnum) UnmarshalJSON(b []byte) error {
	n.V, n.OK = num(b)
	if !n.OK {
		n.Raw = string(bytes.TrimSpace(b))
	}
	return nil
}

// Int is the value as an int64, clamped (a float past int64 does not wrap
// to a negative size); 0 when not a number.
func (n lnum) Int() int64 {
	switch {
	case !n.OK:
		return 0
	case n.V >= math.MaxInt64:
		return math.MaxInt64
	case n.V <= math.MinInt64:
		return math.MinInt64
	}
	return int64(n.V)
}

// sent says whether the field had a value that was not a number (absent and
// null are not "sent").
func (n lnum) sent() bool { return !n.OK && n.Raw != "" && n.Raw != "null" }

// UnmarshalJSON reads a BWC window whose numbers may be strings; null gives
// the zero window (Rate says not ok). numOccurred, as some builds spell it,
// is read too.
func (b *BWC) UnmarshalJSON(data []byte) error {
	var m map[string]lnum
	if err := json.Unmarshal(data, &m); err != nil {
		return err
	}
	occ := m["numOccured"]
	if !occ.OK {
		occ = m["numOccurred"]
	}
	*b = BWC{NumOccured: occ.V, NumSeconds: m["numSeconds"].V, TotalWeightInKb: m["totalWeightInKb"].V}
	sec := m["numSeconds"]
	b.Idle = sec.OK && sec.V == 0 && occ.OK && occ.V == 0 && m["totalWeightInKb"].OK && m["totalWeightInKb"].V == 0
	return nil
}

// getEach GETs a list and decodes each item on its own: an item that does not
// decode is left out and counted, with its id when it has one, instead of
// failing the whole list. A single object where a list was expected is read
// as a list of one.
func getEach[T any](ctx context.Context, c *Client, path string) (out []T, bad []string, err error) {
	var body json.RawMessage
	if err := c.get(ctx, path, &body); err != nil {
		return nil, nil, err
	}
	var items []json.RawMessage
	body = bytes.TrimSpace(body)
	switch {
	case len(body) == 0 || bytes.Equal(body, []byte("null")):
		return nil, nil, nil
	case body[0] == '{':
		items = []json.RawMessage{body}
	default:
		if err := json.Unmarshal(body, &items); err != nil {
			return nil, nil, fmt.Errorf("powerflex %s: %w", path, err)
		}
	}
	out = make([]T, 0, len(items))
	for _, it := range items {
		var x T
		if json.Unmarshal(it, &x) != nil {
			var id struct {
				ID any `json:"id"`
			}
			json.Unmarshal(it, &id)
			bad = append(bad, fmt.Sprint(id.ID))
			continue
		}
		out = append(out, x)
	}
	return out, bad, nil
}

// preview lists up to 5 items, then "and N more".
func preview(list []string) string {
	if len(list) <= 5 {
		return strings.Join(list, ", ")
	}
	return strings.Join(list[:5], ", ") + fmt.Sprintf(" and %d more", len(list)-5)
}

// parseTime reads a /dtapi timestamp: RFC 3339 (with or without fraction or
// zone; no zone is read as UTC), or epoch seconds or milliseconds, as a
// number or a string. Zero when unreadable.
func parseTime(raw json.RawMessage) time.Time {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		s = strings.TrimSpace(s)
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05"} {
			if t, err := time.Parse(layout, s); err == nil {
				return t.UTC()
			}
		}
	}
	f, ok := num(raw)
	if !ok || f <= 0 {
		return time.Time{}
	}
	if f > 1e12 { // milliseconds
		return time.UnixMilli(int64(f)).UTC()
	}
	return time.Unix(int64(f), 0).UTC()
}
