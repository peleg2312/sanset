package mds

import (
	"encoding/json"
	"testing"
)

func TestDeviceAliasesText(t *testing.T) {
	txt := "device-alias database\n  device-alias name h1 pwwn 21:00:00:24:FF:00:00:01\n  device-alias name h2 pwwn 21:00:00:24:ff:00:00:02\n\nTotal number of entries = 2\n"
	got := ParseDeviceAliases(txt)
	if len(got) != 2 || got["h1"] != "21:00:00:24:ff:00:00:01" {
		t.Errorf("got %v", got)
	}
}

func TestFLOGIJSONRepeatedRow(t *testing.T) {
	var b any
	row := `{"interface":"fc1/1","vsan":10,"fcid":"0x010002","port_name":"20:00:00:25:b5:a0:00:03","node_name":"20:00:00:25:b5:a0:00:02"}`
	if err := json.Unmarshal([]byte(`{"TABLE_flogi_entry":{"ROW_flogi_entry":[`+row+`,`+row+`]}}`), &b); err != nil {
		t.Fatal(err)
	}
	if got := ParseFLOGI(b); len(got) != 1 {
		t.Errorf("got %d logins, want 1", len(got))
	}
}
