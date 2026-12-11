package unisphere

import (
	"context"
	"encoding/json"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// Host I/O limits of storage groups: the value set on the group (IOPS and
// MB/s), so the storage group page can say "at its limit of 5,000 IOPS"
// next to Unisphere's HostIOLimitPercentTimeExceeded. One extra call per
// array per hour: the enhanced storage-group list with only these fields.
//
// Field names are NOT verified against a live Unisphere 10.1/10.2: the
// classic API's storage group detail has hostIOLimit {host_io_limit_io_sec,
// host_io_limit_mb_sec, dynamicDistribution}; the enhanced list is assumed to
// take the same names flat. The parser takes flat, nested and camelCase
// forms; a server that refuses or never sends them is learned for an hour
// (no repeat calls) and the page then says the limit value is not read.
// "NOLIMIT" or an empty value means no limit.
var ioLimitFields = []string{"host_io_limit_io_sec", "host_io_limit_mb_sec"}

// SGIOLimit is one storage group's host I/O limit (0 = none on that axis).
type SGIOLimit struct {
	SG        string
	IOPS, MBs float64
}

// sgDetailFields: the host I/O limit fields plus the service level, all in
// the same hourly select (one call per array per hour for both).
var sgDetailFields = append(append([]string{}, ioLimitFields...), sloFields...)

// SGDetail is what the hourly storage-group select gives beyond the ids.
type SGDetail struct {
	Limits []SGIOLimit
	Levels []SGLevel
}

// SGIOLimits reads the host I/O limits of an array's storage groups.
func (c *Client) SGIOLimits(ctx context.Context, array string) ([]SGIOLimit, error) {
	d, err := c.SGDetails(ctx, array)
	return d.Limits, err
}

// SGDetails reads the host I/O limits and service levels of an array's
// storage groups in one call.
func (c *Client) SGDetails(ctx context.Context, array string) (SGDetail, error) {
	none := c.src.Name + "|" + array + "|sg-iolimit-none"
	if c.learn.has(none) {
		return SGDetail{}, nil
	}
	base := "/univmax/rest/v1/systems/" + url.PathEscape(array) + "/storage-groups"
	var raw json.RawMessage
	dropped, err := c.selectList(ctx, base, c.src.Name+"|"+array+"|sg-iolimit", []string{"id"}, sgDetailFields, &raw)
	if err != nil {
		if _, bad := isBadRequest(err); bad || isMissingPath(err) {
			c.learn.set(none, nil)
			return SGDetail{}, nil
		}
		return SGDetail{}, err
	}
	lims, seen := parseSGIOLimits(raw)
	levels, seenL := parseSGLevels(raw)
	if len(dropped) == len(sgDetailFields) || (!seen && !seenL) {
		c.learn.set(none, nil) // this release has no such fields: do not ask again this hour
	}
	return SGDetail{Limits: lims, Levels: levels}, nil
}

// parseSGIOLimits returns the groups with a limit and whether any item carried a limit field at all.
func parseSGIOLimits(raw json.RawMessage) ([]SGIOLimit, bool) {
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) != nil {
			return nil, false
		}
		for _, v := range obj {
			if json.Unmarshal(v, &items) == nil {
				break
			}
		}
	}
	seen := false
	val := func(it map[string]any, keys ...string) (float64, bool) {
		for _, k := range keys {
			v, ok := it[k]
			if !ok {
				continue
			}
			seen = true
			if s, isStr := v.(string); isStr && (strings.EqualFold(strings.TrimSpace(s), "nolimit") || strings.TrimSpace(s) == "") {
				return 0, false
			}
			if f, ok := numOf(v); ok && f > 0 {
				return f, true
			}
		}
		return 0, false
	}
	var out []SGIOLimit
	for _, it := range items {
		id := strOf(it["id"])
		if id == "" {
			id = strOf(it["storageGroupId"])
		}
		if id == "" {
			continue
		}
		src := it
		for _, k := range []string{"hostIOLimit", "host_io_limit"} {
			if n, ok := it[k].(map[string]any); ok {
				src = n
				seen = true
			}
		}
		l := SGIOLimit{SG: id}
		l.IOPS, _ = val(src, "host_io_limit_io_sec", "hostIOLimitIOSec", "io_sec")
		l.MBs, _ = val(src, "host_io_limit_mb_sec", "hostIOLimitMBSec", "mb_sec")
		if l.IOPS > 0 || l.MBs > 0 {
			out = append(out, l)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SG < out[j].SG })
	return out, seen
}

// ioLimitSamples: sanset_powermax_sg_host_io_limit_iops / _mbs{array, sg}.
func ioLimitSamples(instance, array string, ls []SGIOLimit, now time.Time) []metrics.Sample {
	var out []metrics.Sample
	for _, l := range ls {
		lb := []metrics.Label{metrics.L("instance", instance), metrics.L("array", array), metrics.L("sg", l.SG)}
		if l.IOPS > 0 {
			out = append(out, metrics.NewSample("sanset_powermax_sg_host_io_limit_iops", l.IOPS, now, lb...))
		}
		if l.MBs > 0 {
			out = append(out, metrics.NewSample("sanset_powermax_sg_host_io_limit_mbs", l.MBs, now, lb...))
		}
	}
	return out
}
