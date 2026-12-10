package powerflex

import (
	"encoding/json"
	"slices"
	"testing"
)

// Gone answers as Dell's clients show them (goscaleio types/v1 Error,
// csi-vxflexos tests), including "Error with details" with the MDM code only.
func TestGoneBodyVendorShapes(t *testing.T) {
	for _, tc := range []struct {
		body string
		want bool
	}{
		{`{"message":"Could not find the volume","httpStatusCode":500,"errorCode":79}`, true},
		{`{"message":"Volume not found","httpStatusCode":404,"errorCode":79}`, true},
		{`{"message":"Error with details","httpStatusCode":500,"errorCode":0,"details":[{"error":"VOL_NOT_FOUND","rc":65,"errorMessage":""}]}`, true},
		{`{"message":"Error with details","httpStatusCode":500,"errorCode":0,"details":[{"error":"VTREE_NOT_FOUND","rc":1}]}`, true},
		{`{"message":"The V-Tree with specified ID was not found.","httpStatusCode":500}`, true},
		{`404 page not found`, false},
		{`{"message":"no route handled","httpStatusCode":400,"errorCode":0}`, false},
		{`{"message":"Object of type Volume with id 4a1b has GenType EC, which is not supported by this API","httpStatusCode":400}`, false},
		{`{"message":"Error with details","httpStatusCode":500,"details":[{"error":"LICENSE_UNKNOWN_VER"}]}`, false},
	} {
		if got := goneBody(tc.body); got != tc.want {
			t.Errorf("goneBody(%s) = %v", tc.body, got)
		}
	}
}

// mappingToAllSdcsEnabled in any spelling maps the volume to every SDC (NVMe hosts aside).
func TestMapAllSDCs(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want bool
	}{{`true`, true}, {`"true"`, true}, {`"yes"`, true}, {`1`, true}, {`false`, false}, {`null`, false}, {`"N/A"`, false}} {
		var v wireVolume
		if err := json.Unmarshal([]byte(`{"id":"1","sizeInKb":8,"mappedSdcInfo":null,"mappingToAllSdcsEnabled":`+tc.raw+`}`), &v); err != nil {
			t.Fatalf("%s: %v", tc.raw, err)
		}
		if v.MapAll.V != tc.want {
			t.Errorf("%s: %v", tc.raw, v.MapAll.V)
		}
	}
	inv := &Inventory{
		SDCs:    []SDC{{ID: "a"}, {ID: "b"}, {ID: "n", HostType: "NVMeHost"}},
		Volumes: []Volume{{ID: "1", AllSDCs: true, SDCs: []string{"b"}}, {ID: "2"}},
	}
	inv.expandMapAll()
	if got := inv.Volumes[0].SDCs; !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("map-all volume SDCs %v", got)
	}
	if len(inv.Volumes[1].SDCs) != 0 {
		t.Errorf("plain volume SDCs %v", inv.Volumes[1].SDCs)
	}
}

func TestSDCIPsAndSnapshotType(t *testing.T) {
	for _, c := range []struct{ name, js, ip string }{
		{"sdcIp", `{"id":"a","SdcIp":"10.0.0.1"}`, "10.0.0.1"},
		{"only list", `{"id":"a","SdcIp":"","sdcIps":["10.0.0.9","10.0.1.9"]}`, "10.0.0.9"},
		{"null ip", `{"id":"a","sdcIp":null,"SdcIps":[" ","10.0.2.2"]}`, "10.0.2.2"},
	} {
		var s SDC
		if err := json.Unmarshal([]byte(c.js), &s); err != nil || s.IP != c.ip {
			t.Errorf("%s: ip %q err %v, want %q", c.name, s.IP, err, c.ip)
		}
	}
	for _, c := range []struct {
		v    Volume
		want bool
	}{
		{Volume{VolumeType: "ThinProvisioned"}, false},
		{Volume{VolumeType: "Snapshot"}, true},
		{Volume{VolumeType: "ThinProvisioned", Ancestor: "abc"}, true},
		{Volume{VolumeType: "snapshot"}, true},
	} {
		if c.v.IsSnapshot() != c.want {
			t.Errorf("%+v: got %v", c.v, !c.want)
		}
	}
}
