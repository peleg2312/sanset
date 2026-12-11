// Package otlp reads (and, for the simulator and tests, writes) OpenTelemetry
// metrics as OTLP/HTTP carries them: an ExportMetricsServiceRequest in
// protobuf (application/x-protobuf) or in JSON (application/json).
//
// Standard library only: the protobuf wire format is read by hand, field by
// field, for the few messages a metrics export uses (opentelemetry-proto
// v1: collector/metrics/v1, metrics/v1, common/v1, resource/v1). Gauges and
// sums are read; histograms, exponential histograms and summaries are
// counted and skipped (SANset stores none of them). Unknown fields are
// skipped, so a newer sender still decodes.
package otlp

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Kind of a metric.
type Kind uint8

const (
	Gauge Kind = iota + 1
	Sum
)

// Point is one number of one metric, flattened with its resource and scope.
type Point struct {
	Metric string
	Unit   string
	Kind   Kind
	// Cumulative: a Sum whose value counts from Start (aggregation
	// temporality CUMULATIVE); false for a delta Sum or a Gauge.
	Cumulative bool
	Monotonic  bool
	// Resource holds the resource attributes (shared by every point of the
	// resource: do not change it). Attrs are the point's own attributes.
	Resource map[string]string
	Attrs    map[string]string
	Scope    string
	Start    int64 // start_time_unix_nano (0 when not sent)
	Time     int64 // time_unix_nano: the SOURCE time of the value
	Value    float64
}

// Stats counts what one request carried.
type Stats struct {
	Points  int // gauge and sum points handed on
	Skipped int // points of histograms, summaries or with no value
	Metrics int
}

// ErrTooDeep: an attribute value nested deeper than SANset reads.
var ErrTooDeep = errors.New("otlp: attribute value nested too deep")

// Decode reads one export request and calls fn for each gauge and sum
// point. contentType picks the encoding ("application/json" or anything
// with "json": JSON; otherwise protobuf).
func Decode(body []byte, contentType string, fn func(Point)) (Stats, error) {
	if strings.Contains(strings.ToLower(contentType), "json") {
		return decodeJSON(body, fn)
	}
	return decodeProto(body, fn)
}

// ---------- protobuf ----------

const (
	wtVarint = 0
	wtI64    = 1
	wtLen    = 2
	wtI32    = 5
)

type field struct {
	num  int
	wt   int
	u    uint64 // varint or fixed value
	data []byte // length-delimited value
}

// fields walks one message. fn returns an error to stop.
func fields(b []byte, fn func(f field) error) error {
	for len(b) > 0 {
		key, n := binary.Uvarint(b)
		if n <= 0 {
			return errors.New("otlp: bad field key")
		}
		b = b[n:]
		f := field{num: int(key >> 3), wt: int(key & 7)}
		switch f.wt {
		case wtVarint:
			v, n := binary.Uvarint(b)
			if n <= 0 {
				return errors.New("otlp: bad varint")
			}
			f.u, b = v, b[n:]
		case wtI64:
			if len(b) < 8 {
				return errors.New("otlp: short fixed64")
			}
			f.u, b = binary.LittleEndian.Uint64(b), b[8:]
		case wtI32:
			if len(b) < 4 {
				return errors.New("otlp: short fixed32")
			}
			f.u, b = uint64(binary.LittleEndian.Uint32(b)), b[4:]
		case wtLen:
			l, n := binary.Uvarint(b)
			if n <= 0 || l > uint64(len(b)-n) {
				return errors.New("otlp: bad length")
			}
			f.data, b = b[n:n+int(l)], b[n+int(l):]
		default: // groups (3, 4) are not used by OTLP
			return fmt.Errorf("otlp: wire type %d not supported", f.wt)
		}
		if err := fn(f); err != nil {
			return err
		}
	}
	return nil
}

func decodeProto(b []byte, fn func(Point)) (Stats, error) {
	var st Stats
	err := fields(b, func(f field) error {
		if f.num == 1 && f.wt == wtLen { // resource_metrics
			return protoResourceMetrics(f.data, fn, &st)
		}
		return nil
	})
	return st, err
}

func protoResourceMetrics(b []byte, fn func(Point), st *Stats) error {
	res := map[string]string{}
	var scopes [][]byte
	err := fields(b, func(f field) error {
		switch {
		case f.num == 1 && f.wt == wtLen: // resource
			return fields(f.data, func(g field) error {
				if g.num == 1 && g.wt == wtLen {
					return protoKV(g.data, res, 0)
				}
				return nil
			})
		case (f.num == 2 || f.num == 1000) && f.wt == wtLen: // scope_metrics (1000: old instrumentation_library_metrics)
			scopes = append(scopes, f.data)
		}
		return nil
	})
	if err != nil {
		return err
	}
	// Resource may come after the scopes on the wire: read them once it is known.
	for _, s := range scopes {
		if err := protoScope(s, res, fn, st); err != nil {
			return err
		}
	}
	return nil
}

func protoScope(b []byte, res map[string]string, fn func(Point), st *Stats) error {
	scope := ""
	var ms [][]byte
	err := fields(b, func(f field) error {
		switch {
		case f.num == 1 && f.wt == wtLen:
			return fields(f.data, func(g field) error {
				if g.num == 1 && g.wt == wtLen {
					scope = string(g.data)
				}
				return nil
			})
		case f.num == 2 && f.wt == wtLen:
			ms = append(ms, f.data)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, m := range ms {
		if err := protoMetric(m, res, scope, fn, st); err != nil {
			return err
		}
	}
	return nil
}

func protoMetric(b []byte, res map[string]string, scope string, fn func(Point), st *Stats) error {
	base := Point{Resource: res, Scope: scope}
	var gauge, sum []byte
	other := false
	err := fields(b, func(f field) error {
		if f.wt != wtLen {
			return nil
		}
		switch f.num {
		case 1:
			base.Metric = string(f.data)
		case 3:
			base.Unit = string(f.data)
		case 5:
			gauge = f.data
		case 7:
			sum = f.data
		case 9, 10, 11: // histogram, exponential histogram, summary
			other = true
			return fields(f.data, func(g field) error {
				if g.num == 1 && g.wt == wtLen {
					st.Skipped++
				}
				return nil
			})
		}
		return nil
	})
	if err != nil {
		return err
	}
	st.Metrics++
	var pts []byte
	switch {
	case gauge != nil:
		base.Kind, pts = Gauge, gauge
	case sum != nil:
		base.Kind, pts = Sum, sum
	default:
		_ = other
		return nil
	}
	var dps [][]byte
	err = fields(pts, func(f field) error {
		switch {
		case f.num == 1 && f.wt == wtLen:
			dps = append(dps, f.data)
		case f.num == 2 && f.wt == wtVarint && base.Kind == Sum:
			base.Cumulative = f.u == 2 // AGGREGATION_TEMPORALITY_CUMULATIVE
		case f.num == 3 && f.wt == wtVarint && base.Kind == Sum:
			base.Monotonic = f.u != 0
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, d := range dps {
		p := base
		p.Attrs = map[string]string{}
		has, noValue := false, false
		err := fields(d, func(f field) error {
			switch {
			case f.num == 7 && f.wt == wtLen:
				return protoKV(f.data, p.Attrs, 0)
			case f.num == 2 && f.wt == wtI64:
				p.Start = int64(f.u)
			case f.num == 3 && f.wt == wtI64:
				p.Time = int64(f.u)
			case f.num == 4 && f.wt == wtI64:
				p.Value, has = math.Float64frombits(f.u), true
			case f.num == 6 && f.wt == wtI64:
				p.Value, has = float64(int64(f.u)), true
			case f.num == 8 && f.wt == wtVarint:
				noValue = f.u&1 == 1 // FLAG_NO_RECORDED_VALUE
			}
			return nil
		})
		if err != nil {
			return err
		}
		if !has || noValue || p.Time == 0 {
			st.Skipped++
			continue
		}
		st.Points++
		fn(p)
	}
	return nil
}

// protoKV reads one KeyValue into m (values as text).
func protoKV(b []byte, m map[string]string, depth int) error {
	var key, val string
	err := fields(b, func(f field) error {
		switch {
		case f.num == 1 && f.wt == wtLen:
			key = string(f.data)
		case f.num == 2 && f.wt == wtLen:
			v, err := protoAny(f.data, depth)
			val = v
			return err
		}
		return nil
	})
	if err == nil && key != "" {
		m[key] = val
	}
	return err
}

func protoAny(b []byte, depth int) (string, error) {
	if depth > 4 {
		return "", ErrTooDeep
	}
	var out string
	err := fields(b, func(f field) error {
		switch f.num {
		case 1, 7: // string, bytes
			if f.wt == wtLen {
				out = string(f.data)
			}
		case 2:
			out = strconv.FormatBool(f.u != 0)
		case 3:
			out = strconv.FormatInt(int64(f.u), 10)
		case 4:
			out = strconv.FormatFloat(math.Float64frombits(f.u), 'g', -1, 64)
		case 5: // array: values joined with ","
			var parts []string
			err := fields(f.data, func(g field) error {
				if g.num == 1 && g.wt == wtLen {
					v, err := protoAny(g.data, depth+1)
					parts = append(parts, v)
					return err
				}
				return nil
			})
			out = strings.Join(parts, ",")
			return err
		case 6: // kvlist: not used for ids; left empty
		}
		return nil
	})
	return out, err
}

// ---------- JSON (OTLP/HTTP JSON: lowerCamelCase, 64-bit ints as strings) ----------

type jReq struct {
	ResourceMetrics []jRM `json:"resourceMetrics"`
}

type jRM struct {
	Resource struct {
		Attributes []jKV `json:"attributes"`
	} `json:"resource"`
	ScopeMetrics []jSM `json:"scopeMetrics"`
	ILM          []jSM `json:"instrumentationLibraryMetrics"`
}

type jSM struct {
	Scope struct {
		Name string `json:"name"`
	} `json:"scope"`
	Metrics []jMetric `json:"metrics"`
}

type jMetric struct {
	Name      string           `json:"name"`
	Unit      string           `json:"unit"`
	Gauge     *jPoints         `json:"gauge"`
	Sum       *jPoints         `json:"sum"`
	Histogram *json.RawMessage `json:"histogram"`
	Summary   *json.RawMessage `json:"summary"`
}

type jPoints struct {
	DataPoints  []jNDP `json:"dataPoints"`
	Temporality jEnum  `json:"aggregationTemporality"`
	IsMonotonic bool   `json:"isMonotonic"`
}

type jNDP struct {
	Attributes []jKV   `json:"attributes"`
	Start      jInt    `json:"startTimeUnixNano"`
	Time       jInt    `json:"timeUnixNano"`
	AsDouble   *jFloat `json:"asDouble"`
	AsInt      *jInt   `json:"asInt"`
	Flags      int     `json:"flags"`
}

type jKV struct {
	Key   string `json:"key"`
	Value jAny   `json:"value"`
}

type jAny struct {
	StringValue *string `json:"stringValue"`
	BoolValue   *bool   `json:"boolValue"`
	IntValue    *jInt   `json:"intValue"`
	DoubleValue *jFloat `json:"doubleValue"`
	BytesValue  *string `json:"bytesValue"`
	ArrayValue  *struct {
		Values []jAny `json:"values"`
	} `json:"arrayValue"`
}

func (a jAny) text() string {
	switch {
	case a.StringValue != nil:
		return *a.StringValue
	case a.BoolValue != nil:
		return strconv.FormatBool(*a.BoolValue)
	case a.IntValue != nil:
		return strconv.FormatInt(int64(*a.IntValue), 10)
	case a.DoubleValue != nil:
		return strconv.FormatFloat(float64(*a.DoubleValue), 'g', -1, 64)
	case a.BytesValue != nil:
		return *a.BytesValue
	case a.ArrayValue != nil:
		parts := make([]string, 0, len(a.ArrayValue.Values))
		for _, v := range a.ArrayValue.Values {
			parts = append(parts, v.text())
		}
		return strings.Join(parts, ",")
	}
	return ""
}

// jInt is an int64 sent as a JSON string (the OTLP rule) or a number.
type jInt int64

func (v *jInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		return nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		*v = jInt(n)
		return nil
	}
	f, err := strconv.ParseFloat(s, 64) // 1.7e18 from a sender that wrote a float
	if err != nil {
		return fmt.Errorf("otlp: %q is not an integer", s)
	}
	*v = jInt(int64(f))
	return nil
}

// jFloat is a double, also "NaN", "Infinity" or a quoted number.
type jFloat float64

func (v *jFloat) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	switch s {
	case "NaN":
		*v = jFloat(math.NaN())
		return nil
	case "Infinity":
		*v = jFloat(math.Inf(1))
		return nil
	case "-Infinity":
		*v = jFloat(math.Inf(-1))
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return fmt.Errorf("otlp: %q is not a number", s)
	}
	*v = jFloat(f)
	return nil
}

// jEnum is an enum as its number or its name.
type jEnum int

func (v *jEnum) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	switch {
	case strings.HasSuffix(s, "CUMULATIVE"):
		*v = 2
	case strings.HasSuffix(s, "DELTA"):
		*v = 1
	default:
		n, _ := strconv.Atoi(s)
		*v = jEnum(n)
	}
	return nil
}

func decodeJSON(b []byte, fn func(Point)) (Stats, error) {
	var st Stats
	var req jReq
	if err := json.Unmarshal(b, &req); err != nil {
		return st, fmt.Errorf("otlp json: %w", err)
	}
	for _, rm := range req.ResourceMetrics {
		res := map[string]string{}
		for _, kv := range rm.Resource.Attributes {
			res[kv.Key] = kv.Value.text()
		}
		for _, sm := range append(rm.ScopeMetrics, rm.ILM...) {
			for _, m := range sm.Metrics {
				st.Metrics++
				base := Point{Metric: m.Name, Unit: m.Unit, Resource: res, Scope: sm.Scope.Name}
				var pts *jPoints
				switch {
				case m.Gauge != nil:
					base.Kind, pts = Gauge, m.Gauge
				case m.Sum != nil:
					base.Kind, pts = Sum, m.Sum
					base.Cumulative, base.Monotonic = m.Sum.Temporality == 2, m.Sum.IsMonotonic
				default:
					st.Skipped++
					continue
				}
				for _, d := range pts.DataPoints {
					p := base
					switch {
					case d.AsDouble != nil:
						p.Value = float64(*d.AsDouble)
					case d.AsInt != nil:
						p.Value = float64(*d.AsInt)
					default:
						st.Skipped++
						continue
					}
					if d.Flags&1 == 1 || d.Time == 0 {
						st.Skipped++
						continue
					}
					p.Start, p.Time = int64(d.Start), int64(d.Time)
					p.Attrs = make(map[string]string, len(d.Attributes))
					for _, kv := range d.Attributes {
						p.Attrs[kv.Key] = kv.Value.text()
					}
					st.Points++
					fn(p)
				}
			}
		}
	}
	return st, nil
}
