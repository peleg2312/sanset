package otlp

import (
	"encoding/binary"
	"encoding/json"
	"math"
	"slices"
	"strconv"
)

// Writing is for sansim (a PowerMax 10.5 array pushing its numbers) and the
// tests; SANset itself only reads.

// Resource is one resource and its metrics, as a sender groups them.
type Resource struct {
	Attrs   map[string]string
	Scope   string
	Metrics []Metric
}

// Metric is one gauge or sum and its points.
type Metric struct {
	Name, Unit string
	Kind       Kind
	Cumulative bool
	Monotonic  bool
	Points     []DataPoint
}

// DataPoint is one value.
type DataPoint struct {
	Attrs       map[string]string
	Start, Time int64
	Value       float64
}

// EncodeProto writes an ExportMetricsServiceRequest in protobuf.
func EncodeProto(rs []Resource) []byte {
	var out []byte
	for _, r := range rs {
		out = appendLen(out, 1, encResource(r))
	}
	return out
}

func encResource(r Resource) []byte {
	var res []byte
	for _, k := range sortedKeys(r.Attrs) {
		res = appendLen(res, 1, encKV(k, r.Attrs[k]))
	}
	var sm []byte
	if r.Scope != "" {
		sm = appendLen(sm, 1, appendLen(nil, 1, []byte(r.Scope)))
	}
	for _, m := range r.Metrics {
		sm = appendLen(sm, 2, encMetric(m))
	}
	var b []byte
	b = appendLen(b, 1, res)
	b = appendLen(b, 2, sm)
	return b
}

func encMetric(m Metric) []byte {
	var b []byte
	b = appendLen(b, 1, []byte(m.Name))
	if m.Unit != "" {
		b = appendLen(b, 3, []byte(m.Unit))
	}
	var data []byte
	for _, p := range m.Points {
		var d []byte
		for _, k := range sortedKeys(p.Attrs) {
			d = appendLen(d, 7, encKV(k, p.Attrs[k]))
		}
		if p.Start != 0 {
			d = appendFixed(d, 2, uint64(p.Start))
		}
		d = appendFixed(d, 3, uint64(p.Time))
		d = appendFixed(d, 4, math.Float64bits(p.Value))
		data = appendLen(data, 1, d)
	}
	if m.Kind == Sum {
		t := uint64(1)
		if m.Cumulative {
			t = 2
		}
		data = appendVarint(data, 2, t)
		if m.Monotonic {
			data = appendVarint(data, 3, 1)
		}
		return appendLen(b, 7, data)
	}
	return appendLen(b, 5, data)
}

func encKV(k, v string) []byte {
	b := appendLen(nil, 1, []byte(k))
	return appendLen(b, 2, appendLen(nil, 1, []byte(v)))
}

func appendKey(b []byte, num, wt int) []byte {
	return binary.AppendUvarint(b, uint64(num)<<3|uint64(wt))
}

func appendLen(b []byte, num int, data []byte) []byte {
	b = appendKey(b, num, wtLen)
	b = binary.AppendUvarint(b, uint64(len(data)))
	return append(b, data...)
}

func appendFixed(b []byte, num int, v uint64) []byte {
	return binary.LittleEndian.AppendUint64(appendKey(b, num, wtI64), v)
}

func appendVarint(b []byte, num int, v uint64) []byte {
	return binary.AppendUvarint(appendKey(b, num, wtVarint), v)
}

func sortedKeys(m map[string]string) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return ks
}

// EncodeJSON writes the same request as OTLP/HTTP JSON.
func EncodeJSON(rs []Resource) []byte {
	kvs := func(m map[string]string) []any {
		out := []any{}
		for _, k := range sortedKeys(m) {
			out = append(out, map[string]any{"key": k, "value": map[string]any{"stringValue": m[k]}})
		}
		return out
	}
	var rms []any
	for _, r := range rs {
		var ms []any
		for _, m := range r.Metrics {
			var dps []any
			for _, p := range m.Points {
				d := map[string]any{"attributes": kvs(p.Attrs), "timeUnixNano": strconv.FormatInt(p.Time, 10), "asDouble": p.Value}
				if p.Start != 0 {
					d["startTimeUnixNano"] = strconv.FormatInt(p.Start, 10)
				}
				dps = append(dps, d)
			}
			jm := map[string]any{"name": m.Name}
			if m.Unit != "" {
				jm["unit"] = m.Unit
			}
			if m.Kind == Sum {
				t := 1
				if m.Cumulative {
					t = 2
				}
				jm["sum"] = map[string]any{"dataPoints": dps, "aggregationTemporality": t, "isMonotonic": m.Monotonic}
			} else {
				jm["gauge"] = map[string]any{"dataPoints": dps}
			}
			ms = append(ms, jm)
		}
		rms = append(rms, map[string]any{"resource": map[string]any{"attributes": kvs(r.Attrs)},
			"scopeMetrics": []any{map[string]any{"scope": map[string]any{"name": r.Scope}, "metrics": ms}}})
	}
	b, _ := json.Marshal(map[string]any{"resourceMetrics": rms})
	return b
}
