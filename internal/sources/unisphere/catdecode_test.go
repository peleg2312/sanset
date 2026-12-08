package unisphere

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// A storage group answer with metric_type=All: the stored fields plus many
// the collector never stores. Decoded for the collector, only the stored
// fields (and the timestamp) are kept, any key case; the samples are the
// same as from a full decode.
func TestCategoryDecodeKeepsStoredFieldsOnly(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"id":"StorageGroup","extra":{"x":[1,2]},"metric_instances":[`)
	for i := 0; i < 3; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"id":"SG%d","dimensions":{"a":"b"},"metrics":[`, i)
		for r := 0; r < 4; r++ {
			if r > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `{"timestamp":%d,"HostIOs":%d,"responsetime":1.5,"AllocatedCapacity":2`, 1765087200000+int64(r)*300000, 10+r)
			for k := 0; k < 120; k++ {
				fmt.Fprintf(&b, `,"Diag%03d":%d.5`, k, k)
			}
			b.WriteString(`,"Note":"text","Nested":{"a":[1,{"b":null}]}}`)
		}
		b.WriteString(`]}`)
	}
	b.WriteString(`]}`)
	raw := b.String()

	var full CategoryMetrics
	if err := full.DecodeStream(strings.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	kept := CategoryMetrics{keep: keepDecode("StorageGroup")}
	if err := kept.DecodeStream(strings.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	// A retry decodes into the same value: no duplicates.
	if err := kept.DecodeStream(strings.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	if kept.ID != "StorageGroup" || len(kept.MetricInstances) != 3 || kept.MetricInstances[2].ID != "SG2" || len(kept.MetricInstances[0].Metrics) != 4 {
		t.Fatalf("shape %+v", kept)
	}
	if n := len(kept.MetricInstances[0].Metrics[0]); n != 4 {
		t.Errorf("row keeps %d fields, want 4 (timestamp, HostIOs, responsetime, AllocatedCapacity): %v", n, kept.MetricInstances[0].Metrics[0])
	}
	if n := len(full.MetricInstances[0].Metrics[0]); n < 120 {
		t.Errorf("unfiltered decode keeps %d fields", n)
	}
	a, _ := toSamples("u", "000120000001", "StorageGroup", full, time.Time{})
	k, _ := toSamples("u", "000120000001", "StorageGroup", kept, time.Time{})
	if len(a) != len(k) || len(k) != 3*4*3 {
		t.Fatalf("samples full %d, filtered %d, want 36", len(a), len(k))
	}
	// Categories without a keep list decode every field.
	if keepDecode("Array") != nil || keepDecode("RDFA") != nil || keepDecode("Custom") != nil {
		t.Error("only categories with a CategoryKeep list are filtered")
	}
	// null and empty parts.
	for _, s := range []string{`{"id":"StorageGroup","metric_instances":null}`, `{"metric_instances":[{"id":"SG1","metrics":null}]}`, `{}`} {
		m := CategoryMetrics{keep: keepDecode("StorageGroup")}
		if err := m.DecodeStream(strings.NewReader(s)); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	m := CategoryMetrics{keep: keepDecode("StorageGroup")}
	if err := m.DecodeStream(strings.NewReader(`{"metric_instances":{"x":1}}`)); err == nil {
		t.Error("bad shape must fail")
	}
	var chk map[string]any
	if json.Unmarshal([]byte(raw), &chk) != nil {
		t.Fatal("fixture is not JSON")
	}
}
