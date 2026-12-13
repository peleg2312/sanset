package kuparashit

import (
	"encoding/json"
	"testing"
)

// A host record with keys in another case ("PWWNs", "Cluster") read like the
// VM record does and like encoding/json matched struct fields.
func TestHostKeysAnyCase(t *testing.T) {
	var h Host
	if err := json.Unmarshal([]byte(`{"PWWNs":["50:01:43:80:12:34:56:78"],"LUNs":["naa.600601601234"],"Cluster":"c1","FI":"fi-a","URL":"u","VC":"vc1"}`), &h); err != nil {
		t.Fatal(err)
	}
	if len(h.PWWNs) != 1 || len(h.LUNs) != 1 || h.Cluster != "c1" || h.FI != "fi-a" || h.URL != "u" || h.VC != "vc1" {
		t.Fatalf("host fields lost with upper-case keys: %+v", h)
	}
}
