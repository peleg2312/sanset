package probe

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ParseVMFlags reads VictoriaMetrics' /flags page: one `-name="value"` (or
// `-name=value`) per line.
func ParseVMFlags(s string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "-") {
			continue
		}
		k, v, ok := strings.Cut(strings.TrimPrefix(line, "-"), "=")
		if !ok {
			continue
		}
		if u, err := strconv.Unquote(v); err == nil {
			v = u
		}
		out[k] = v
	}
	return out
}

// What SANset needs from the VictoriaMetrics it reads (docs/versions.md).
const (
	needQueryLen      = 256 * 1000 // VictoriaMetrics' KB is 1000 bytes
	needQueryDuration = 5 * time.Minute
	needRetention     = 35 * 24 * time.Hour
)

// VictoriaMetrics' defaults, used when /flags does not list a flag.
var vmDefaults = map[string]string{
	"search.maxQueryLen":        "16KB",
	"search.maxQueryDuration":   "30s",
	"search.maxSamplesPerQuery": "1000000000",
	"retentionPeriod":           "1",
	"dedup.minScrapeInterval":   "0s",
}

// VMFlagChecks compares the flags SANset depends on with what it needs.
func VMFlagChecks(f map[string]string) []Check {
	get := func(k string) string {
		if v, ok := f[k]; ok && v != "" {
			return v
		}
		return vmDefaults[k] + " (default)"
	}
	var out []Check
	cmpCheck := func(name string, ok, parsed bool, val, need string) {
		switch {
		case !parsed:
			out = append(out, Check{name, Warn, "cannot read " + val + ": check by hand, SANset needs " + need})
		case ok:
			out = append(out, Check{name, OK, val})
		default:
			out = append(out, Check{name, Warn, val + ": SANset needs " + need})
		}
	}
	v := get("search.maxQueryLen")
	n, err := parseVMBytes(strings.TrimSuffix(v, " (default)"))
	cmpCheck("search.maxQueryLen", n >= needQueryLen, err == nil, v, "256KB or more (long per-device queries)")
	v = get("search.maxQueryDuration")
	d, err := time.ParseDuration(strings.TrimSuffix(v, " (default)"))
	cmpCheck("search.maxQueryDuration", d >= needQueryDuration, err == nil, v, "5m or more")
	v = get("retentionPeriod")
	r, err := parseRetention(strings.TrimSuffix(v, " (default)"))
	cmpCheck("retentionPeriod", r >= needRetention, err == nil, v, "35d or more (month-over-month capacity)")
	out = append(out, Check{"search.maxSamplesPerQuery", Info, get("search.maxSamplesPerQuery")})
	out = append(out, Check{"dedup.minScrapeInterval", Info, get("dedup.minScrapeInterval")})
	if ver := f["version"]; ver != "" {
		out = append(out, Check{"victoriametrics version", Info, ver})
	}
	return out
}

// parseVMBytes reads 16KB, 1MiB, 262144.
func parseVMBytes(s string) (int64, error) {
	s = strings.TrimSpace(s)
	mult := int64(1)
	for _, u := range []struct {
		suf string
		m   int64
	}{{"KiB", 1 << 10}, {"MiB", 1 << 20}, {"GiB", 1 << 30}, {"KB", 1000}, {"MB", 1000_000}, {"GB", 1000_000_000}} {
		if strings.HasSuffix(s, u.suf) {
			s, mult = strings.TrimSuffix(s, u.suf), u.m
			break
		}
	}
	f, err := strconv.ParseFloat(s, 64)
	return int64(f * float64(mult)), err
}

// parseRetention reads VictoriaMetrics' retentionPeriod: a bare number is
// months (31 days), otherwise h, d, w or y.
func parseRetention(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty")
	}
	unit := map[byte]time.Duration{'h': time.Hour, 'd': 24 * time.Hour, 'w': 7 * 24 * time.Hour, 'y': 365 * 24 * time.Hour, 'm': 31 * 24 * time.Hour}
	mult, ok := unit[s[len(s)-1]]
	if ok {
		s = s[:len(s)-1]
	} else {
		mult = 31 * 24 * time.Hour
	}
	f, err := strconv.ParseFloat(s, 64)
	return time.Duration(f * float64(mult)), err
}
