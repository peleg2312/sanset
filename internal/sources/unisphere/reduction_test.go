package unisphere

import (
	"os"
	"reflect"
	"testing"
	"time"
)

func TestParseSGReductions(t *testing.T) {
	raw, err := os.ReadFile("testdata/storage-groups-dr.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		raw    []byte
		want   []SGReduction
		fields []string
	}{
		{"fixture", raw, []SGReduction{
			{SG: "SG_APP01", Reducible: 800.5 * (1 << 30), Unreducible: 120 * (1 << 30), DRR: 3.1, HaveRed: true, HaveUnred: true},
			{SG: "SG_DB01", Unreducible: 950 * (1 << 30), DRR: 1.2, HaveUnred: true},
		}, []string{"data_reduction_ratio", "reducible_data_gb", "unreducible_capacity_gb", "unreducible_data_gb"}},
		{"wrapped, tb", []byte(`{"storage_groups":[{"id":"A","unreducible_data_tb":2}]}`), []SGReduction{{SG: "A", Unreducible: 2048 * (1 << 30), HaveUnred: true}}, []string{"unreducible_data_tb"}},
		{"ids only", []byte(`[{"id":"A"},{"id":"B"}]`), nil, nil},
	} {
		got, fields, err := parseSGReductions(c.raw)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
		if !reflect.DeepEqual(fields, c.fields) {
			t.Errorf("%s: fields %v, want %v", c.name, fields, c.fields)
		}
	}
	s := reductionSamples("u1", "A1", []SGReduction{{SG: "X", Unreducible: 1, HaveUnred: true, DRR: 2}}, time.Unix(0, 0))
	if len(s) != 2 {
		t.Errorf("samples %d, want 2", len(s))
	}
	if arrayInfoSample("u1", "A1", ArrayInfo{}, time.Unix(0, 0)) != nil {
		t.Error("no info: no sample")
	}
}
