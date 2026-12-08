package unisphere

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

func TestPickSamples(t *testing.T) {
	tests := []struct {
		fixture, idLabel string
		keys             map[string][]string
		after            time.Time
		want             map[string]float64 // metric -> newest value
		n                int
	}{
		{"perf_Array.json", "id", ArrayWPKeys, time.Time{}, map[string]float64{"sanset_powermax_array_percent_cache_wp": 81, "sanset_powermax_array_wp_count": 2650000}, 4},
		{"perf_Array.json", "id", ArrayWPKeys, time.UnixMilli(1765087200000), map[string]float64{"sanset_powermax_array_percent_cache_wp": 81}, 2},
		{"perf_RDFS.json", "rdf_group", RDFSKeys, time.Time{}, map[string]float64{"sanset_powermax_rdfs_response_time": 2.4}, 1}, // second key name
		{"perf_RDFS.json", "rdf_group", RDFSKeys, time.UnixMilli(1765087500000), nil, 0},
	}
	for _, tc := range tests {
		b, err := os.ReadFile("testdata/" + tc.fixture)
		if err != nil {
			t.Fatal(err)
		}
		var m CategoryMetrics
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		s, newest := pickSamples("u4p", "000120000001", tc.idLabel, tc.keys, m, tc.after)
		if len(s) != tc.n {
			t.Fatalf("%s after %v: %d samples, want %d: %+v", tc.fixture, tc.after, len(s), tc.n, s)
		}
		if tc.n > 0 && !newest.Equal(time.UnixMilli(1765087500000)) {
			t.Errorf("%s: newest %v", tc.fixture, newest)
		}
		got := map[string]float64{}
		for _, x := range s {
			if x.Time.Equal(newest) {
				got[x.Name] = x.Value
			}
		}
		for k, v := range tc.want {
			if got[k] != v {
				t.Errorf("%s: %s = %v, want %v", tc.fixture, k, got[k], v)
			}
		}
	}
}

func TestHasSync(t *testing.T) {
	tests := []struct {
		g    RDFGroup
		want bool
	}{
		{RDFGroup{Mode: "Synchronous"}, true},
		{RDFGroup{Mode: "Asynchronous", Async: true}, false},
		{RDFGroup{Mode: "Adaptive Copy"}, false},
		{RDFGroup{Mode: "Asynchronous,Synchronous"}, true},
		{RDFGroup{Metro: true}, true},
	}
	for _, tc := range tests {
		if got := (Replication{Groups: []RDFGroup{tc.g}}).HasSync(); got != tc.want {
			t.Errorf("%+v: %v", tc.g, got)
		}
	}
}
