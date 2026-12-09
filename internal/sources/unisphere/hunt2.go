package unisphere

import (
	"encoding/json"
	"math"
	"strings"
	"time"
)

// Second real-site pass (2026-12-09): helpers for answers the tidy
// simulator never sent.

// clipText shortens s to n bytes for a problem line.
func clipText(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// sgsWithVolumes keeps the storage groups at least one device names. A
// group with no device (new, emptied, a parking group) has no performance
// numbers: Unisphere never reports it, so expecting it made every cycle
// re-fetch it by id and count it missing for ever. When no device names any
// group (the answer had no storage_groups attribute) the list is kept whole.
// empty is how many groups were left out.
func sgsWithVolumes(sgs []string, vols []Volume) (out []string, empty int) {
	used := map[string]bool{}
	for _, v := range vols {
		for _, g := range v.SGs {
			used[g] = true
		}
	}
	if len(used) == 0 {
		return sgs, 0
	}
	out = make([]string, 0, len(sgs))
	for _, g := range sgs {
		if used[g] {
			out = append(out, g)
		}
	}
	return out, len(sgs) - len(out)
}

// devKey is a device id as the inventory and a ranged answer can both be
// matched by: trimmed, upper case, hex ids padded to 5 digits ("abc" and
// "00ABC" are the same device).
func devKey(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	if s == "" || len(s) >= 5 {
		return s
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'A' && c <= 'F') {
			return s
		}
	}
	return strings.Repeat("0", 5-len(s)) + s
}

// anyTime reads a decoded timestamp leniently (perfTime: epoch ms or s, as
// a number or text, or RFC 3339).
func anyTime(v any) (time.Time, bool) {
	if v == nil {
		return time.Time{}, false
	}
	b, err := json.Marshal(v)
	if err != nil {
		return time.Time{}, false
	}
	return perfTime(b)
}

// anyPerf reads a decoded metric value as perfValue does: text numbers are
// read; NaN, "N/A" and negative "not available" values (-1) are not.
func anyPerf(v any) (float64, bool) {
	f, ok := numOf(v)
	if !ok || f < 0 || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

// rowDevice reads the device a ranged row names (a string or a number).
func rowDevice(r map[string]any) string {
	for _, f := range deviceIDFields {
		switch v := r[f].(type) {
		case string:
			if s := strings.TrimSpace(v); s != "" {
				return s
			}
		case float64:
			if v >= 0 && v == math.Trunc(v) {
				return devKey(formatInt(v)) // "00123" sent as 123
			}
		}
	}
	return ""
}

func formatInt(f float64) string {
	b, _ := json.Marshal(int64(f))
	return string(b)
}

// anyOf decodes one raw JSON value ("" and invalid give nil).
func anyOf(raw json.RawMessage) any {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	return v
}

// intOf reads a count sent as 12, 12.0 or "12" (0 when unreadable).
func intOf(raw json.RawMessage) int {
	if f, ok := numOf(anyOf(raw)); ok && f >= 0 && f < math.MaxInt32 {
		return int(f)
	}
	return 0
}

// boolOf reads true, "true", "yes", "Enabled" or 1.
func boolOf(raw json.RawMessage) bool {
	switch v := anyOf(raw).(type) {
	case bool:
		return v
	case float64:
		return v != 0
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true", "yes", "y", "1", "enabled", "on":
			return true
		}
	}
	return false
}

// remoteArray reads the SRDF partner array: a string, or a number given
// back its 12 digits; "N/A", "unknown" and "-" (partner not reachable or
// not known to this Unisphere) give "".
func remoteArray(o map[string]json.RawMessage, keys ...string) string {
	for _, k := range keys {
		raw, ok := o[k]
		if !ok {
			continue
		}
		if ids := arrayIDs([]json.RawMessage{raw}); len(ids) == 1 && !notAvail[strings.ToLower(ids[0])] {
			return ids[0]
		}
	}
	return ""
}
