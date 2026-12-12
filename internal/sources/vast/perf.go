package vast

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// Object types SANset asks analytics of (monitors/ad_hoc_query object_type).
const (
	ObjCluster = "cluster"
	ObjCNode   = "cnode"
	ObjView    = "view"
	ObjVolume  = "volume"
)

// The six numbers SANset keeps per object, as metric name suffixes.
const (
	mReadIOPS  = "read_iops"
	mWriteIOPS = "write_iops"
	mReadBps   = "read_bytes_per_second"
	mWriteBps  = "write_bytes_per_second"
	mReadLat   = "read_latency_ms"
	mWriteLat  = "write_latency_ms"
)

// defaultProps are the analytics metric names asked when the VMS metric
// catalogue (GET metrics/) cannot be read: VAST's common protocol metrics.
var defaultProps = []string{
	"ProtoMetrics,proto_name=ProtoCommon,rd_iops", "ProtoMetrics,proto_name=ProtoCommon,wr_iops",
	"ProtoMetrics,proto_name=ProtoCommon,rd_bw", "ProtoMetrics,proto_name=ProtoCommon,wr_bw",
	"ProtoMetrics,proto_name=ProtoCommon,rd_latency", "ProtoMetrics,proto_name=ProtoCommon,wr_latency",
}

// propUnit is what a metric name says about itself: which of the six it is,
// and its unit when the name carries one (scale 0 = not said: found from the
// numbers, see units).
type propUnit struct {
	metric string
	scale  float64
}

// classify reads an analytics metric name ("ProtoMetrics,proto_name=
// ProtoCommon,rd_latency", "rd_latency_ms", "write_bw_mb", "iops").
func classify(prop string) (propUnit, bool) {
	last := strings.ToLower(prop)
	if i := strings.LastIndexAny(last, ",."); i >= 0 {
		last = last[i+1:]
	}
	var dir string
	for _, p := range []struct{ pre, dir string }{{"rd_", "read"}, {"read_", "read"}, {"r_", "read"}, {"wr_", "write"}, {"write_", "write"}, {"w_", "write"}} {
		if strings.HasPrefix(last, p.pre) {
			dir, last = p.dir, strings.TrimPrefix(last, p.pre)
			break
		}
	}
	if dir == "" {
		return propUnit{}, false
	}
	unit := ""
	for _, u := range []string{"_usec", "_us", "_ms", "_msec", "_sec", "_mb", "_mib", "_kb", "_kib", "_gb", "_bytes", "_b"} {
		if strings.HasSuffix(last, u) {
			unit, last = u, strings.TrimSuffix(last, u)
			break
		}
	}
	switch last {
	case "iops", "ops", "io":
		return propUnit{dir + "_iops", 1}, true
	case "bw", "bandwidth", "throughput", "bytes":
		s := map[string]float64{"_mb": 1e6, "_mib": 1 << 20, "_kb": 1e3, "_kib": 1 << 10, "_gb": 1e9, "_bytes": 1, "_b": 1}[unit]
		return propUnit{dir + "_bytes_per_second", s}, true
	case "latency", "lat":
		s := map[string]float64{"_usec": 1e-3, "_us": 1e-3, "_ms": 1, "_msec": 1, "_sec": 1e3}[unit]
		return propUnit{dir + "_latency_ms", s}, true
	}
	return propUnit{}, false
}

// pickProps chooses, from a list of metric names, one per kind: names of the
// common protocol (ProtoCommon / all protocols) first, then the shortest.
func pickProps(names []string) []string {
	best := map[string]string{}
	rank := func(n string) int {
		l := strings.ToLower(n)
		switch {
		case strings.Contains(l, "protocommon"):
			return 0
		case strings.Contains(l, "protoall") || strings.Contains(l, "common"):
			return 1
		case strings.Contains(l, "block") || strings.Contains(l, "nvme"):
			return 2
		}
		return 3
	}
	for _, n := range names {
		u, ok := classify(n)
		if !ok {
			continue
		}
		if b, ok := best[u.metric]; !ok || rank(n) < rank(b) || rank(n) == rank(b) && len(n) < len(b) {
			best[u.metric] = n
		}
	}
	out := make([]string, 0, len(best))
	for _, n := range best {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Catalogue reads the VMS metric catalogue (GET metrics/) and picks, per
// object type, the metric names to ask. Missing or unreadable: nil (the
// defaults are asked).
func (c *Client) Catalogue(ctx context.Context) map[string][]string {
	items, err := c.List(ctx, "metrics", nil, nil)
	if err != nil || len(items) == 0 {
		return nil
	}
	byType := map[string][]string{}
	for _, m := range items {
		o := obj(m)
		name := o.str("fqn", "name", "metric", "prop")
		if name == "" {
			continue
		}
		typ := strings.ToLower(o.str("object_type", "class", "object", "type"))
		if typ == "" {
			typ = "*"
		}
		byType[typ] = append(byType[typ], name)
	}
	out := map[string][]string{}
	for _, t := range []string{ObjCluster, ObjCNode, ObjView, ObjVolume} {
		names := append(byType[t], byType["*"]...)
		if p := pickProps(names); len(p) > 0 {
			out[t] = p
		}
	}
	return out
}

// Point is one analytics sample of one object.
type Point struct {
	At     time.Time
	Object string // object id as VMS gives it
	Values map[string]float64
}

// AdHoc asks analytics of objType between from and to. ids, when given, are
// asked in that one call (callers batch them); props are the metric names.
func (c *Client) AdHoc(ctx context.Context, objType string, props, ids []string, from, to time.Time) ([]Point, map[string]propUnit, error) {
	q := url.Values{"object_type": {objType}, "granularity": {"minutes"}, "aggregation": {"avg"},
		"from_time": {from.UTC().Format(time.RFC3339)}, "to_time": {to.UTC().Format(time.RFC3339)}}
	for _, p := range props {
		q.Add("prop_list", p)
	}
	for _, id := range ids {
		q.Add("object_ids", id)
	}
	var raw json.RawMessage
	err := c.get(ctx, "/monitors/ad_hoc_query/?"+q.Encode(), &raw)
	if err != nil && refused(err) && len(ids) > 1 {
		// Some releases take the object ids as one comma-joined value.
		q.Del("object_ids")
		q.Set("object_ids", strings.Join(ids, ","))
		raw = nil
		if err2 := c.get(ctx, "/monitors/ad_hoc_query/?"+q.Encode(), &raw); err2 == nil {
			err = nil
		}
	}
	if err != nil {
		return nil, nil, err
	}
	return parseMonitor(raw, props...)
}

// parseMonitor reads {data: [[timestamp, object_id, v1, v2 ...]], prop_list,
// object_ids}. prop_list may or may not name the timestamp and object id
// columns; both forms are read.
func parseMonitor(raw json.RawMessage, asked ...string) ([]Point, map[string]propUnit, error) {
	var md struct {
		Data     [][]json.RawMessage `json:"data"`
		PropList []string            `json:"prop_list"`
	}
	if err := json.Unmarshal(raw, &md); err != nil {
		return nil, nil, fmt.Errorf("analytics answer: %w", err)
	}
	props := md.PropList
	off := 2 // values start after timestamp and object id
	if len(props) == 0 && len(asked) > 0 && len(md.Data) > 0 {
		// An answer without prop_list: the columns are the metrics asked, after
		// the timestamp (and the object id, when a row has one more column).
		props = asked
		if n := len(md.Data[0]) - len(asked); n == 1 || n == 2 {
			off = n
		}
	}
	if len(props) >= 2 && strings.EqualFold(props[0], "timestamp") {
		props, off = props[1:], 1
		if strings.EqualFold(props[0], "object_id") || strings.EqualFold(props[0], "object") {
			props, off = props[1:], 2
		}
	}
	units := map[string]propUnit{}
	for _, p := range props {
		if u, ok := classify(p); ok {
			units[p] = u
		}
	}
	var out []Point
	for _, row := range md.Data {
		if len(row) < off {
			continue
		}
		at, ok := parseTime(row[0])
		if !ok {
			continue
		}
		var id string
		if off == 2 {
			id = rawID(row[1])
		}
		pt := Point{At: at, Object: id, Values: map[string]float64{}}
		for i, p := range props {
			if off+i >= len(row) {
				break
			}
			if f, ok := toNum(row[off+i]); ok {
				pt.Values[p] = f
			}
		}
		out = append(out, pt)
	}
	return out, units, nil
}

func rawID(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	return strings.Trim(string(raw), `"`)
}

// parseTime reads an ISO time (with or without zone) or epoch seconds/ms.
func parseTime(raw json.RawMessage) (time.Time, bool) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		for _, l := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02T15:04:05.999999"} {
			if t, err := time.Parse(l, s); err == nil {
				return t.UTC(), true
			}
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return epoch(f), true
		}
		return time.Time{}, false
	}
	if f, ok := toNum(raw); ok {
		return epoch(f), true
	}
	return time.Time{}, false
}

func epoch(f float64) time.Time {
	if f > 1e12 { // milliseconds
		return time.UnixMilli(int64(f)).UTC()
	}
	sec, frac := math.Modf(f)
	return time.Unix(int64(sec), int64(frac*1e9)).UTC()
}

// unitGuess is the unit found from the numbers for names that do not carry
// one: latency in µs or ms, bandwidth in bytes/s or MB/s.
type unitGuess struct {
	LatencyScale float64 // multiply to get ms
	BWScale      float64 // multiply to get bytes/s
}

// guessUnits looks at one answer. Bandwidth: one I/O moves at least 512
// bytes, so bandwidth/IOPS below 64 means MB/s. Latency: VAST answers in a
// few hundred µs on a healthy cluster; a median under 20 is milliseconds.
func guessUnits(points []Point, units map[string]propUnit) unitGuess {
	g := unitGuess{LatencyScale: 1e-3, BWScale: 1}
	var lats, ratios []float64
	for _, p := range points {
		var iops, bw float64
		for k, v := range p.Values {
			u := units[k]
			switch {
			case strings.HasSuffix(u.metric, "_latency_ms") && u.scale == 0 && v > 0:
				lats = append(lats, v)
			case strings.HasSuffix(u.metric, "_iops"):
				iops += v
			case strings.HasSuffix(u.metric, "_bytes_per_second") && u.scale == 0:
				bw += v
			}
		}
		if iops >= 10 && bw > 0 {
			ratios = append(ratios, bw/iops)
		}
	}
	if m, ok := median(lats); ok && m < 20 {
		g.LatencyScale = 1
	}
	if m, ok := median(ratios); ok && m < 64 {
		g.BWScale = 1e6
	}
	return g
}

func median(v []float64) (float64, bool) {
	if len(v) == 0 {
		return 0, false
	}
	sort.Float64s(v)
	return v[len(v)/2], true
}

// bucketed averages points into interval buckets per object and metric and
// gives one sample per bucket, at the bucket's end (the source's time, no-gap
// rule 2). Buckets that end after `to` are not whole yet and are left for
// the next cycle. labels gives each object's labels (nil: object skipped).
func bucketed(prefix string, points []Point, units map[string]propUnit, g unitGuess, iv time.Duration, to time.Time, labels func(id string) []metrics.Label) ([]metrics.Sample, map[string]bool) {
	type key struct {
		obj, metric string
		end         time.Time
	}
	sum, n := map[key]float64{}, map[key]int{}
	seen := map[string]bool{}
	for _, p := range points {
		end := p.At.Truncate(iv)
		if !end.Equal(p.At) {
			end = end.Add(iv)
		}
		if end.After(to) {
			continue
		}
		for name, v := range p.Values {
			u, ok := units[name]
			if !ok || v < 0 {
				continue
			}
			scale := u.scale
			if scale == 0 {
				if strings.HasSuffix(u.metric, "_latency_ms") {
					scale = g.LatencyScale
				} else {
					scale = g.BWScale
				}
			}
			k := key{p.Object, u.metric, end}
			sum[k] += v * scale
			n[k]++
		}
	}
	var out []metrics.Sample
	for k, s := range sum {
		l := labels(k.obj)
		if l == nil {
			continue
		}
		seen[k.obj] = true
		out = append(out, metrics.NewSample("sanset_vast_"+prefix+"_"+k.metric, s/float64(n[k]), k.end, l...))
	}
	return out, seen
}

// TopN reads the top objects of a kind (monitors/topn), for versions whose
// ad hoc analytics do not take that object type. The answer's shape is not
// documented: any list of objects with a name or id and numbers named like
// rd_iops / wr_latency is read. Values carry the collection time.
func (c *Client) TopN(ctx context.Context, key string, count int) ([]Point, map[string]propUnit, error) {
	units := map[string]propUnit{}
	byObj := map[string]*Point{}
	now := c.now().UTC()
	for _, typ := range []string{"iops", "latency", "bw"} {
		var raw json.RawMessage
		q := url.Values{"key": {key}, "type": {typ}, "count": {strconv.Itoa(count)}}
		if err := c.get(ctx, "/monitors/topn/?"+q.Encode(), &raw); err != nil {
			return nil, nil, err
		}
		for _, m := range findObjects(raw) {
			o := obj(m)
			id := o.str("id", "object_id", "name", "title", "path")
			if id == "" {
				continue
			}
			p := byObj[id]
			if p == nil {
				p = &Point{At: now, Object: id, Values: map[string]float64{}}
				byObj[id] = p
			}
			for k, v := range m {
				if u, ok := classify(k); ok {
					if f, ok := toNum(v); ok {
						p.Values[k] = f
						units[k] = u
					}
				}
			}
		}
	}
	out := make([]Point, 0, len(byObj))
	for _, p := range byObj {
		out = append(out, *p)
	}
	return out, units, nil
}

// findObjects returns the first list of objects found in an answer.
func findObjects(raw json.RawMessage) []map[string]json.RawMessage {
	var list []map[string]json.RawMessage
	if json.Unmarshal(raw, &list) == nil {
		return list
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if l := findObjects(m[k]); len(l) > 0 {
			return l
		}
	}
	return nil
}
