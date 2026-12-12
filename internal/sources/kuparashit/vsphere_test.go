package kuparashit

import (
	"encoding/json"
	"testing"
)

func TestDatastoreVSphereFacts(t *testing.T) {
	gb := int64(1) << 30
	for _, c := range []struct {
		name, in         string
		free, unc        int64 // -1 = nil
		vmfs, maj, unmap string
	}{
		{"vcenter export", `{"naa":"naa.1","size":4398046511104,"free":1099511627776,"uncommitted":2199023255552,"vmfs_version":"6.82","vmfs_major":6,"unmap_priority":"low"}`,
			1024 * gb, 2048 * gb, "6.82", "6", "low"},
		{"kuparashit without", `{"naa":"naa.1","size":"4TB"}`, -1, -1, "", "0", ""},
		{"units", `{"naa":"naa.1","size":"4TB","free":"1.5 TB","vmfs":"VMFS 5.81"}`, 1536 * gb, -1, "VMFS 5.81", "5", ""},
		{"PowerCLI GB numbers, provisioned", `{"naa":"naa.1","size":4096,"FreeSpaceGB":1,"free":1024,"provisioned":5120}`, 1024 * gb, 2048 * gb, "", "0", ""},
		{"null", `{"naa":"naa.1","size":4096,"free":null}`, -1, -1, "", "0", ""},
	} {
		var d Datastore
		if err := json.Unmarshal([]byte(c.in), &d); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		chk := func(what string, p *int64, want int64) {
			switch {
			case want < 0 && p != nil:
				t.Errorf("%s: %s = %d, want not read", c.name, what, *p)
			case want >= 0 && (p == nil || *p != want):
				t.Errorf("%s: %s = %v, want %d", c.name, what, p, want)
			}
		}
		chk("free", d.Free, c.free)
		chk("uncommitted", d.Uncommitted, c.unc)
		if d.VMFSVersion != c.vmfs || itoa(d.VMFSMajor) != c.maj || d.UnmapPriority != c.unmap {
			t.Errorf("%s: vmfs %q major %d unmap %q", c.name, d.VMFSVersion, d.VMFSMajor, d.UnmapPriority)
		}
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestVMVDisks(t *testing.T) {
	var v VM
	in := `{"hostname":"esx1","datastores":["ds1"],"vdisks":[{"unit":"scsi0:0","datastore":"ds1","size_kb":1024,"provision":"thick-eager"},
	  {"unit":"scsi1:2","rdm":"NAA.600A","rdm_mode":"physical","bus_sharing":"physicalSharing","sharing":"sharingMultiWriter"}, 5, {}]}`
	if err := json.Unmarshal([]byte(in), &v); err != nil {
		t.Fatal(err)
	}
	if len(v.VDisks) != 2 || v.VDisks[0].Provision != "thick-eager" || v.VDisks[1].RDM != "naa.600a" || v.VDisks[1].RDMMode != "physical" {
		t.Errorf("vdisks %+v", v.VDisks)
	}
	if len(v.DSForms) != 1 || v.Datastore != "ds1" {
		t.Errorf("vdisks must not change the datastore forms: %v %q", v.DSForms, v.Datastore)
	}
}
