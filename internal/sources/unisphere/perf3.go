package unisphere

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources"
)

// Round 3: performance answers as the vendor's own clients read them
// (docs/vendor/powermax-performance.md).

// flattenVolumeRows turns the classic Volume/metrics answer into one row per
// device and interval. Dell's own clients (gopowermax v2 types/v100
// VolumeResult, csm-metrics-powermax) read it nested:
//
//	{"resultList":{"result":[{"volumeId":"002C8","storageGroups":"SG1,",
//	  "volumeResult":[{"timestamp":1671091500000,"IoRate":5.0,...}]}]}}
//
// Rows that are already flat (one row per interval, the device named in the
// row) are kept as they are. The device of a nested row is its parent's.
func flattenVolumeRows(rows []map[string]any) []map[string]any {
	nested := false
	for _, r := range rows {
		if _, ok := volumeResultOf(r); ok {
			nested = true
			break
		}
	}
	if !nested {
		return rows
	}
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		inner, ok := volumeResultOf(r)
		if !ok {
			out = append(out, r)
			continue
		}
		dev := rowDevice(r)
		for _, x := range inner {
			m, ok := x.(map[string]any)
			if !ok {
				continue
			}
			if dev != "" && rowDevice(m) == "" {
				c := make(map[string]any, len(m)+1)
				for k, v := range m {
					c[k] = v
				}
				c["volumeId"] = dev
				m = c
			}
			out = append(out, m)
		}
	}
	return out
}

// volumeResultOf is the nested per-interval list of a Volume/metrics result
// item ("volumeResult", any case); a single object is read as a list of one.
func volumeResultOf(r map[string]any) ([]any, bool) {
	for k, v := range r {
		if !strings.EqualFold(k, "volumeResult") {
			continue
		}
		switch t := v.(type) {
		case []any:
			return t, true
		case map[string]any:
			return []any{t}, true
		case nil:
			return nil, true
		}
	}
	return nil, false
}

// perfAlias maps, per category, a metric name the real Unisphere sends to
// the name SANset stores it under, so one series name holds across
// categories and releases.
var perfAlias = map[string]map[string]string{
	"FEPort": {"ios": "HostIOs", "mbs": "HostMBs"},
}

// perfName is the name a category field is stored under.
func perfName(category, field string) string {
	if n, ok := perfAlias[category][strings.ToLower(field)]; ok {
		return n
	}
	return field
}

// Performance registration. Unisphere keeps 5-minute (diagnostic) numbers
// only for arrays registered for performance on that Unisphere. An array that
// is not answers its categories with an error or with no instances, which
// alone does not say why. PyU4V 10.2 performance.py reads the registration:
//
//	GET /univmax/restapi/performance/Array/registration/{id}         {"isRegistered": true}
//	GET /univmax/restapi/performance/Array/registrationdetails/{id}  {"registrationDetailsInfo":
//	    [{"symmetrixId": "...", "realtime": false, "diagnostic": true, ...}]}
//
// SANset only reads it (registering is a change, done by the storage team).

// PerfRegistration says whether the array is registered for diagnostic
// (5-minute) performance data. known is false when Unisphere did not say.
func (c *Client) PerfRegistration(ctx context.Context, array string) (registered, known bool, err error) {
	var d map[string]any
	if err := c.http.GetJSON(ctx, "/univmax/restapi/performance/Array/registrationdetails/"+url.PathEscape(array), &d); err == nil {
		if reg, ok := regFlag(d, "diagnostic"); ok {
			return reg, true, nil
		}
	}
	d = nil
	if err := c.http.GetJSON(ctx, "/univmax/restapi/performance/Array/registration/"+url.PathEscape(array), &d); err != nil {
		return false, false, err
	}
	reg, ok := regFlag(d, "isRegistered")
	return reg, ok, nil
}

// regFlag finds key (any case) at the top of d or in its first list item
// (registrationDetailsInfo), as a bool or "true"/"false".
func regFlag(d map[string]any, key string) (bool, bool) {
	look := func(m map[string]any) (bool, bool) {
		for k, v := range m {
			if !strings.EqualFold(k, key) {
				continue
			}
			switch t := v.(type) {
			case bool:
				return t, true
			case string:
				if b, err := strconv.ParseBool(strings.TrimSpace(t)); err == nil {
					return b, true
				}
			}
		}
		return false, false
	}
	if b, ok := look(d); ok {
		return b, true
	}
	for _, v := range d {
		if l, ok := v.([]any); ok && len(l) > 0 {
			if m, ok := l[0].(map[string]any); ok {
				if b, ok := look(m); ok {
					return b, true
				}
			}
		}
	}
	return false, false
}

// notRegisteredLine is the plain "why" for an array not registered.
func notRegisteredLine(array string) string {
	return "array " + array + " is not registered for performance (diagnostic) data on this Unisphere, so Unisphere keeps no numbers for it: " +
		"ask the storage team to register it (Unisphere > Performance > Settings > System Registrations); SANset only reads"
}

// regEvery: the collector asks an array's registration at most this often,
// and only after its StorageGroup numbers were refused or empty.
const regEvery = time.Hour

// checkRegistration asks, at most once per regEvery per array, whether an
// array whose numbers were refused or empty is registered for performance,
// and reports it plainly when it is not. Best effort: one small call. The
// plain line is returned when the array is not registered ("" otherwise),
// for the cycle's error: the source is then half working and says so.
func (col *Collector) checkRegistration(ctx context.Context, a string, now time.Time) string {
	if col.regAt == nil {
		col.regAt = map[string]time.Time{}
	}
	if at, ok := col.regAt[a]; ok && now.Sub(at) < regEvery {
		if col.notReg[a] {
			return notRegisteredLine(a)
		}
		return ""
	}
	col.regAt[a] = now
	if col.notReg == nil {
		col.notReg = map[string]bool{}
	}
	reg, known, err := col.c.PerfRegistration(ctx, a)
	col.notReg[a] = err == nil && known && !reg
	if !col.notReg[a] {
		return ""
	}
	msg := notRegisteredLine(a)
	slog.Warn("unisphere: array not registered for performance", "source", col.c.src.Name, "array", a)
	sources.Problem(config.TypeUnisphere, col.c.src.Name, "array_not_registered", msg)
	return msg
}

// flexID reads an instance id sent as text or as a number (an RDF group
// "10" or 10): one numeric id must not lose the whole category answer.
func flexID(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	return ""
}

// UnmarshalJSON reads an instance with a text or numeric id.
func (in *metricInstance) UnmarshalJSON(b []byte) error {
	var x struct {
		ID      json.RawMessage              `json:"id"`
		Metrics []map[string]json.RawMessage `json:"metrics"`
	}
	if err := json.Unmarshal(b, &x); err != nil {
		return err
	}
	in.ID, in.Metrics = flexID(x.ID), x.Metrics
	return nil
}
