package kuparashit

import (
	"encoding/json"
	"testing"
)

// fc_paths' target number, under the keys an export may use; missing or
// unreadable stays nil (T unknown), never 0.
func TestParseITsTarget(t *testing.T) {
	in := `[{"hba": "vmhba2", "hba_wwpn": "20:00:00:25:b5:00:00:01", "target_wwpn": "50:00:09:73:00:30:00:01", "target": 0},
	        {"hba": "vmhba2", "hba_wwpn": "20:00:00:25:b5:00:00:01", "target_wwpn": "50:00:09:73:00:30:00:02", "Target Number": "3"},
	        {"hba": "vmhba3", "hba_wwpn": "20:00:00:25:b5:00:00:02", "target_wwpn": "50:00:09:73:00:30:00:03"},
	        {"hba": "vmhba3", "hba_wwpn": "20:00:00:25:b5:00:00:02", "target_wwpn": "50:00:09:73:00:30:00:04", "target": "x"}]`
	got := parseITs(json.RawMessage(in))
	want := []int{0, 3, -1, -1}
	if len(got) != len(want) {
		t.Fatalf("%d pairs", len(got))
	}
	for i, w := range want {
		switch {
		case w < 0 && got[i].Target != nil:
			t.Errorf("%d: target %d, want none", i, *got[i].Target)
		case w >= 0 && (got[i].Target == nil || *got[i].Target != w):
			t.Errorf("%d: target %v, want %d", i, got[i].Target, w)
		}
	}
	b, _ := json.Marshal(got[0])
	var back ITNexus
	if json.Unmarshal(b, &back) != nil || back.Target == nil || *back.Target != 0 {
		t.Errorf("round trip lost T0: %s", b)
	}
}
