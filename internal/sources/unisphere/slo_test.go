package unisphere

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestParseSGLevels(t *testing.T) {
	for _, c := range []struct {
		name, raw string
		want      []SGLevel
		seen      bool
	}{
		{"flat", `[{"id":"SG_B","service_level":"Diamond"},{"id":"SG_A","service_level":"Optimized"}]`,
			[]SGLevel{{"SG_A", "Optimized"}, {"SG_B", "Diamond"}}, true},
		{"classic name", `[{"id":"SG_C","slo":"Gold"}]`, []SGLevel{{"SG_C", "Gold"}}, true},
		{"camel wrapped", `{"storage_groups":[{"storageGroupId":"SG_D","serviceLevel":"Platinum"}]}`, []SGLevel{{"SG_D", "Platinum"}}, true},
		{"nested object", `[{"id":"SG_E","service_level":{"name":"Silver"}}]`, []SGLevel{{"SG_E", "Silver"}}, true},
		{"none", `[{"id":"SG_F","service_level":"NONE"},{"id":"SG_G","service_level":""}]`, nil, true},
		{"absent", `[{"id":"SG_H","host_io_limit_io_sec":5}]`, nil, false},
		{"bad", `"x"`, nil, false},
	} {
		got, seen := parseSGLevels(json.RawMessage(c.raw))
		if !reflect.DeepEqual(got, c.want) || seen != c.seen {
			t.Errorf("%s: %+v %v, want %+v %v", c.name, got, seen, c.want, c.seen)
		}
	}
}
