package kuparashit

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestVMDatastoreForms(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		home     string
		all      []string
		forms    []string
	}{
		{"string", `{"datastore":"ds1"}`, "ds1", []string{"ds1"}, []string{DSFormString}},
		{"list", `{"datastore":["ds1","ds2","ds1"]}`, "ds1", []string{"ds1", "ds2"}, []string{DSFormList}},
		{"one-item list", `{"datastore":["ds1"]}`, "ds1", []string{"ds1"}, []string{DSFormList}},
		{"plural", `{"datastores":["ds1","ds2"]}`, "ds1", []string{"ds1", "ds2"}, []string{DSFormPlural}},
		{"ds key", `{"ds":"ds3"}`, "ds3", []string{"ds3"}, []string{DSFormDS}},
		{"home plus disks", `{"datastore":"ds1","disks":[{"datastore":"ds1"},{"datastore":"ds2"}]}`, "ds1", []string{"ds1", "ds2"}, []string{DSFormString, DSFormDisks}},
		{"not found", `{"datastore":"not found"}`, "", nil, nil},
		{"none", `{"hostname":"esx1"}`, "", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var v VM
			if err := json.Unmarshal([]byte(tc.in), &v); err != nil {
				t.Fatal(err)
			}
			if v.Datastore != tc.home || !slices.Equal(v.AllDatastores(), tc.all) || !slices.Equal(v.DSForms, tc.forms) {
				t.Errorf("home %q all %v forms %v", v.Datastore, v.AllDatastores(), v.DSForms)
			}
		})
	}
}

func TestMultiDatastorePerVCenter(t *testing.T) {
	one, err := Parse([]byte(`{"vc":"a","vms":{"v1":{"datastore":"ds1"},"v2":{"datastore":["ds2"]}}}`), "a")
	if err != nil {
		t.Fatal(err)
	}
	many, err := Parse([]byte(`{"vc":"b","vms":{"v1":{"datastore":"ds1"},"v2":{"datastore":["ds1","ds2"]}}}`), "b")
	if err != nil {
		t.Fatal(err)
	}
	if one.MultiDatastore() || !many.MultiDatastore() {
		t.Errorf("multi: one %v many %v", one.MultiDatastore(), many.MultiDatastore())
	}
	if got := FormsText(DatastoreForms(many.VMs)); got != "datastore 1, datastore[] 1, more than one 1" {
		t.Errorf("forms %q", got)
	}
}
