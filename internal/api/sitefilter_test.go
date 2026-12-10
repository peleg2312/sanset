package api

import (
	"encoding/json"
	"strings"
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

// A report table's Links (per row) are cut with its Rows, so row i never
// opens row j's page, and its Total drops by the rows cut.
func TestCutSiteTableLinks(t *testing.T) {
	names := map[string]string{"vc01": "maof", "vc02": "fn"}
	var v any
	dec := json.NewDecoder(strings.NewReader(`{"Tables":[{"Rows":[["a","1"],["b","2"],["c","3"]],
		"Links":["/hosts/vc01/h1","/hosts/vc02/h2","/vms/vc01/v3"],"ObjectLinks":["","",""],"Total":9}]}`))
	dec.UseNumber()
	dec.Decode(&v)
	tb := cutSite(v, "maof", names).(map[string]any)["Tables"].([]any)[0].(map[string]any)
	rows, links := tb["Rows"].([]any), tb["Links"].([]any)
	if len(rows) != 2 || len(links) != 2 || len(tb["ObjectLinks"].([]any)) != 2 || links[1] != "/vms/vc01/v3" || rows[1].([]any)[0] != "c" {
		t.Errorf("rows %v links %v", rows, links)
	}
	if tb["Total"] != int64(8) {
		t.Errorf("total %v", tb["Total"])
	}
}
