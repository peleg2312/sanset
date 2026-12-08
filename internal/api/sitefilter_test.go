package api

import (
	"encoding/json"
	"testing"
)

func TestCutSite(t *testing.T) {
	names := map[string]string{"vc01": "maof", "vc02": "fn", "000197900123": "maof", "mds-a01": "fn", "esx-1": "maof", "dup": ""}
	var v any
	json.Unmarshal([]byte(`{"Rows":[
		{"VC":"vc01","Name":"a"},
		{"VC":"vc02","Name":"b"},
		{"Name":"plain"},
		{"Ref":"vc02/esx-9"},
		{"Refs":["vcenter:vc02","array:000197900123"]},
		{"Link":"/arrays/000197900123"},
		{"Switch":"mds-a01","Port":"fc1/1"},
		{"Host":"dup"}
	],"Tables":[{"Rows":[["vc01","x"],["vc02","y"],["n/a",1]]}],"Total":8}`), &v)
	got := cutSite(v, "maof", names).(map[string]any)
	rows := got["Rows"].([]any)
	if len(rows) != 5 { // vc01, plain, refs (one at maof), link, dup
		t.Fatalf("rows %v", rows)
	}
	tr := got["Tables"].([]any)[0].(map[string]any)["Rows"].([]any)
	if len(tr) != 2 {
		t.Errorf("table rows %v", tr)
	}
}
