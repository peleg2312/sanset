package unisphere

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestParseSGIOLimits(t *testing.T) {
	for _, c := range []struct {
		name, raw string
		want      []SGIOLimit
		seen      bool
	}{
		{"flat", `[{"id":"SG_B","host_io_limit_io_sec":5000,"host_io_limit_mb_sec":"NOLIMIT"},{"id":"SG_A","host_io_limit_io_sec":"NOLIMIT","host_io_limit_mb_sec":"400"}]`,
			[]SGIOLimit{{SG: "SG_A", MBs: 400}, {SG: "SG_B", IOPS: 5000}}, true},
		{"nested", `{"storage_groups":[{"storageGroupId":"SG_C","hostIOLimit":{"hostIOLimitIOSec":"3000"}}]}`,
			[]SGIOLimit{{SG: "SG_C", IOPS: 3000}}, true},
		{"no limits", `[{"id":"SG_D","host_io_limit_io_sec":"NOLIMIT"}]`, nil, true},
		{"fields absent", `[{"id":"SG_E"}]`, nil, false},
		{"bad", `"x"`, nil, false},
	} {
		got, seen := parseSGIOLimits(json.RawMessage(c.raw))
		if !reflect.DeepEqual(got, c.want) || seen != c.seen {
			t.Errorf("%s: %+v %v, want %+v %v", c.name, got, seen, c.want, c.seen)
		}
	}
}
