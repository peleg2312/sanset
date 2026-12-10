package vast

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// obj is one VMS object as read: field names moved between releases
// (sw_version / build, tenant_name / tenant), so every reader asks a list of
// candidate names and takes the first that is set.
type obj map[string]json.RawMessage

// str gives the first candidate that is a non-empty string or number; a
// nested object gives its "name" ("tenant": {"id": 3, "name": "t1"}).
func (o obj) str(keys ...string) string {
	for _, k := range keys {
		raw, ok := lookup(o, k)
		if !ok {
			continue
		}
		var s string
		if json.Unmarshal(raw, &s) == nil {
			if s = strings.TrimSpace(s); s != "" {
				return s
			}
			continue
		}
		var n json.Number
		if json.Unmarshal(raw, &n) == nil && n != "" {
			return n.String()
		}
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) == nil {
			if v := obj(m).str("name", "id"); v != "" {
				return v
			}
		}
	}
	return ""
}

// num gives the first candidate that reads as a number ("12", 12, 1.2e1).
func (o obj) num(keys ...string) (float64, bool) {
	for _, k := range keys {
		raw, ok := lookup(o, k)
		if !ok {
			continue
		}
		if f, ok := toNum(raw); ok {
			return f, true
		}
	}
	return 0, false
}

func toNum(raw json.RawMessage) (float64, bool) {
	var f float64
	if json.Unmarshal(raw, &f) == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
		return f, true
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "%"))
		if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f, true
		}
	}
	return 0, false
}

// bytes gives a capacity in bytes: the byte fields first, then the same
// figure in TB, GB or MB (VMS shows usable_capacity_tb and the like; decimal
// units, as the VAST UI). keys are base names: "physical_space" also tries
// physical_space_bytes, physical_space_tb, physical_space_gb ...
func (o obj) bytes(keys ...string) (int64, bool) {
	for _, k := range keys {
		for _, s := range []struct {
			suffix string
			mul    float64
		}{{"", 1}, {"_bytes", 1}, {"_b", 1}, {"_tb", 1e12}, {"_tib", 1 << 40}, {"_gb", 1e9}, {"_gib", 1 << 30}, {"_mb", 1e6}} {
			if f, ok := o.num(k + s.suffix); ok && f >= 0 {
				return int64(f * s.mul), true
			}
		}
	}
	return 0, false
}

// list gives a field that is a list of strings, a comma-separated string,
// or a list of objects (their names).
func (o obj) list(keys ...string) []string {
	for _, k := range keys {
		raw, ok := lookup(o, k)
		if !ok {
			continue
		}
		var ss []string
		if json.Unmarshal(raw, &ss) == nil && len(ss) > 0 {
			return ss
		}
		var s string
		if json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s) != "" {
			var out []string
			for _, p := range strings.Split(s, ",") {
				if p = strings.TrimSpace(p); p != "" {
					out = append(out, p)
				}
			}
			return out
		}
		var objs []map[string]json.RawMessage
		if json.Unmarshal(raw, &objs) == nil && len(objs) > 0 {
			var out []string
			for _, m := range objs {
				if v := obj(m).str("name", "id"); v != "" {
					out = append(out, v)
				}
			}
			return out
		}
		var nums []json.Number
		if json.Unmarshal(raw, &nums) == nil && len(nums) > 0 {
			out := make([]string, len(nums))
			for i, n := range nums {
				out[i] = n.String()
			}
			return out
		}
	}
	return nil
}

// lookup reads key, or a dotted path into nested objects ("capacity.used").
func lookup(o obj, key string) (json.RawMessage, bool) {
	raw, ok := o[key]
	if ok && len(raw) > 0 && string(raw) != "null" {
		return raw, true
	}
	head, rest, dotted := strings.Cut(key, ".")
	if !dotted {
		return nil, false
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(o[head], &m) != nil {
		return nil, false
	}
	return lookup(obj(m), rest)
}
