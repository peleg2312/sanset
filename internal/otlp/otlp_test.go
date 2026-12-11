package otlp

import (
	"encoding/hex"
	"math"
	"os"
	"strings"
	"testing"
)

func sample() []Resource {
	return []Resource{{
		Attrs: map[string]string{"powermax.array.id": "000197900123", "service.name": "powermax"},
		Scope: "powermaxos",
		Metrics: []Metric{
			{Name: "powermax.storage_group.response_time", Unit: "ms", Kind: Gauge, Points: []DataPoint{
				{Attrs: map[string]string{"storage_group": "SG_A"}, Time: 1765400000000000000, Value: 0.42},
				{Attrs: map[string]string{"storage_group": "SG_B"}, Time: 1765400000000000000, Value: 1.5},
			}},
			{Name: "powermax.fe_port.ios", Kind: Sum, Cumulative: true, Monotonic: true, Points: []DataPoint{
				{Attrs: map[string]string{"director": "FA-1D", "port": "4"}, Start: 1765300000000000000, Time: 1765400000000000000, Value: 123456},
			}},
		},
	}}
}

func collect(t *testing.T, b []byte, ct string) ([]Point, Stats) {
	t.Helper()
	var got []Point
	st, err := Decode(b, ct, func(p Point) { got = append(got, p) })
	if err != nil {
		t.Fatal(err)
	}
	return got, st
}

func TestDecodeRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name string
		body []byte
		ct   string
	}{
		{"protobuf", EncodeProto(sample()), "application/x-protobuf"},
		{"json", EncodeJSON(sample()), "application/json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, st := collect(t, tc.body, tc.ct)
			if st.Points != 3 || len(got) != 3 || st.Metrics != 2 {
				t.Fatalf("stats %+v, %d points", st, len(got))
			}
			p := got[0]
			if p.Metric != "powermax.storage_group.response_time" || p.Unit != "ms" || p.Kind != Gauge || p.Value != 0.42 ||
				p.Attrs["storage_group"] != "SG_A" || p.Resource["powermax.array.id"] != "000197900123" || p.Scope != "powermaxos" ||
				p.Time != 1765400000000000000 {
				t.Errorf("first point %+v", p)
			}
			s := got[2]
			if s.Kind != Sum || !s.Cumulative || !s.Monotonic || s.Start != 1765300000000000000 || s.Value != 123456 || s.Attrs["port"] != "4" {
				t.Errorf("sum point %+v", s)
			}
		})
	}
}

// Fixtures written by hand the way an OpenTelemetry SDK writes them: JSON
// with ints as strings, asInt, enum names, a histogram to skip, a point with
// no value; protobuf with an unknown field, as_int and a resource after its scopes.
func TestDecodeFixtures(t *testing.T) {
	js, err := os.ReadFile("testdata/export.json")
	if err != nil {
		t.Fatal(err)
	}
	got, st := collect(t, js, "application/json; charset=utf-8")
	if st.Points != 3 || st.Skipped != 2 {
		t.Errorf("json stats %+v", st)
	}
	want := map[string]float64{"pmax_storage_group_host_ios": 1200, "pmax_storage_group_read_response_time": 0.8, "pmax_fe_port_ios_total": 9000000}
	for _, p := range got {
		if w, ok := want[p.Metric]; !ok || w != p.Value {
			t.Errorf("json %s = %v", p.Metric, p.Value)
		}
		if p.Resource["symmetrix_id"] != "197900123" {
			t.Errorf("resource %v", p.Resource)
		}
		if p.Metric == "pmax_fe_port_ios_total" && (!p.Cumulative || !p.Monotonic) {
			t.Errorf("sum flags %+v", p)
		}
	}

	hx, err := os.ReadFile("testdata/export.pb.hex")
	if err != nil {
		t.Fatal(err)
	}
	pb, err := hex.DecodeString(strings.Join(strings.Fields(string(hx)), ""))
	if err != nil {
		t.Fatal(err)
	}
	got, st = collect(t, pb, "application/x-protobuf")
	if len(got) != 1 || st.Points != 1 {
		t.Fatalf("pb points %d %+v", len(got), st)
	}
	p := got[0]
	if p.Metric != "a.b" || p.Value != 7 || p.Attrs["sg"] != "X" || p.Resource["array"] != "1" || p.Time != 1000 {
		t.Errorf("pb point %+v", p)
	}
}

func TestDecodeBad(t *testing.T) {
	for _, b := range [][]byte{{0x0a, 0x05, 0x01}, {0x0b}, {0x0a, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}} {
		if _, err := Decode(b, "application/x-protobuf", func(Point) {}); err == nil {
			t.Errorf("% x: no error", b)
		}
	}
	if _, err := Decode([]byte("{"), "application/json", func(Point) {}); err == nil {
		t.Error("bad json: no error")
	}
	// An empty request is fine (an exporter's keep-alive).
	if st, err := Decode(nil, "application/x-protobuf", func(Point) {}); err != nil || st.Points != 0 {
		t.Errorf("empty: %v %+v", err, st)
	}
}

func TestJSONSpecials(t *testing.T) {
	b := []byte(`{"resourceMetrics":[{"resource":{"attributes":[{"key":"n","value":{"intValue":"12"}}]},"scopeMetrics":[{"metrics":[
	 {"name":"x","gauge":{"dataPoints":[{"timeUnixNano":1765400000000000000,"asDouble":"NaN"},{"timeUnixNano":"5","asInt":3,"attributes":[{"key":"b","value":{"boolValue":true}}]}]}}]}]}]}`)
	got, _ := collect(t, b, "application/json")
	if len(got) != 2 || !math.IsNaN(got[0].Value) || got[1].Value != 3 || got[1].Attrs["b"] != "true" || got[0].Resource["n"] != "12" {
		t.Fatalf("%+v", got)
	}
}
