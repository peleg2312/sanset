package unisphere

import (
	"encoding/json"
	"testing"
	"time"
)

// TestArrayRDFSListedByHand: Array or RDFS added to unisphere.categories
// write only pickSamples' fixed names (not every raw field), and the
// window still moves on.
func TestArrayRDFSListedByHand(t *testing.T) {
	row := `{"timestamp": 1765087500000, "PercentCacheWP": 81, "PercentHit": 90, "ResponseTime": 2}`
	for _, cat := range []string{"Array", "RDFS"} {
		var m CategoryMetrics
		if err := json.Unmarshal([]byte(`{"metric_instances":[{"id":"a","metrics":[`+row+`]}]}`), &m); err != nil {
			t.Fatal(err)
		}
		s, newest := toSamples("u4p", "000120000001", cat, m, time.Time{})
		if len(s) != 0 {
			t.Errorf("%s: %d raw series, want none: %+v", cat, len(s), s)
		}
		if !newest.Equal(time.UnixMilli(1765087500000)) {
			t.Errorf("%s: newest %v", cat, newest)
		}
	}
}
