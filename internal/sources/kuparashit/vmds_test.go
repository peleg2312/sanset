package kuparashit

import (
	"encoding/json"
	"slices"
	"strings"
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

// A datastore's naa: one device, a list (VMFS on extents), or no device
// (NFS, vSAN). Before, a list failed the whole vCenter's export and every
// NFS/vSAN datastore became one fake shared LUN "naa.not found".
func TestDatastoreDevices(t *testing.T) {
	e, err := Parse([]byte(`{"vc":"v","esx":{},"vms":{},"ds":{
	 "vmfs":   {"naa":"60000970000120000001533030304101"},
	 "span":   {"naa":["naa.60000970000120000001533030304102","NAA.60000970000120000001533030304103","naa.60000970000120000001533030304102"]},
	 "nf":     {"naa":"not found"},
	 "empty":  {"naa":""},
	 "nfs":    {"naa":"10.1.2.3:/vol/vm_nfs"},
	 "vsan":   {"naa":"vsan:52a1b2c3d4e5f607-8899aabbccddeeff"},
	 "none":   {"size":5},
	 "nvme":   {"naa":"eui.0025384c41a00001"},
	 "t10":    {"naa":"t10.ATA_____Samsung_SSD"}}}`), "v")
	if err != nil {
		t.Fatal(err)
	}
	const p = "naa.600009700001200000015330303041"
	for name, want := range map[string]struct {
		devs   []string
		notSAN string
	}{
		"vmfs":  {[]string{p + "01"}, ""},
		"span":  {[]string{p + "02", p + "03"}, ""},
		"nf":    {nil, "NFS"},
		"empty": {nil, "NFS"},
		"nfs":   {nil, "10.1.2.3:/vol/vm_nfs"},
		"vsan":  {nil, "vsan:52a1b2c3d4e5f607-8899aabbccddeeff"},
		"none":  {nil, "NFS"},
		"nvme":  {[]string{"eui.0025384c41a00001"}, ""},
		"t10":   {[]string{"t10.ata_____samsung_ssd"}, ""},
	} {
		d := e.DS[name]
		if !slices.Equal(d.Devices(), want.devs) || d.NotSAN != want.notSAN {
			t.Errorf("%s: devices %v notSAN %q, want %v %q", name, d.Devices(), d.NotSAN, want.devs, want.notSAN)
		}
		if len(want.devs) > 0 && d.NAA != want.devs[0] {
			t.Errorf("%s: head %q", name, d.NAA)
		}
	}
	luns := Classify([]*Export{e})
	if l := luns[p+"03"]; l == nil || l.Kind != KindDatastore {
		t.Errorf("second extent: %+v, want a datastore LUN", l)
	}
	for naa := range luns {
		if !strings.HasPrefix(naa, "naa.6") && !strings.HasPrefix(naa, "eui.") && !strings.HasPrefix(naa, "t10.") {
			t.Errorf("fake LUN %q", naa)
		}
	}
}
