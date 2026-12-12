package powerflex

import (
	"encoding/json"
	"os"
	"testing"
)

// The SDC state and driver version come from the Sdc instances the
// inventory already reads (no new call): versionInfo, else
// softwareVersionInfo, else installedSoftwareVersionInfo (WP8 F48).
func TestSDCStateAndVersion(t *testing.T) {
	b, err := os.ReadFile("testdata/Sdc_versions.json")
	if err != nil {
		t.Fatal(err)
	}
	var sdcs []SDC
	if err := json.Unmarshal(b, &sdcs); err != nil {
		t.Fatal(err)
	}
	want := []struct{ name, ip, state, version string }{
		{"esx-v1", "10.0.1.11", "Connected", "R4_5.2100.0"},
		{"esx-v2", "10.0.1.12", "Disconnected", "R3_6.700.0"},
		{"ocp-w3", "10.0.1.13", "Connected", "R4_6.0.200"},
		{"old-sdc", "10.0.1.14", "", ""},
	}
	if len(sdcs) != len(want) {
		t.Fatalf("%d SDCs", len(sdcs))
	}
	for i, w := range want {
		s := sdcs[i]
		if s.Name != w.name || s.IP != w.ip || s.State != w.state || s.Version != w.version {
			t.Errorf("%d: %+v, want %+v", i, s, w)
		}
	}
}
