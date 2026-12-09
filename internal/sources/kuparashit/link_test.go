package kuparashit

import (
	"reflect"
	"strings"
	"testing"
)

const (
	tA = "naa.60000970000197801234533030303441"
	tB = "naa.60000970000197801234533030303442"
)

// TestDeviceIDForms: device ids in the forms vSphere tools print them are
// read as the device. Before, "naa.X:1" became a 33-digit device no array
// has, and the path and display-name forms were no device at all, so the
// datastore's real LUN looked unused ("unmask it, then delete").
func TestDeviceIDForms(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{tA, tA},
		{tA + ":1", tA}, // VMFS partition
		{"NAA.60000970000197801234533030303441:3", tA}, // any case
		{"/vmfs/devices/disks/" + tA, tA},
		{"/vmfs/devices/disks/" + tA + ":1", tA},
		{"EMC Fibre Channel Disk (" + tA + ")", tA}, // vSphere display name
		{"vml.02000100006000097000019780123453303030344153594d4d4554:1", tA},
		{"60000970000197801234533030303441:1", tA},
		{"eui.0011223344556677aabbccddeeff0011:1", "eui.0011223344556677aabbccddeeff0011"},
		{"60:00:09:70:00:01:97:80:12:34:53:30:30:30:34:41", tA}, // colon WWN stays whole
	} {
		got, ok := deviceID(c.in)
		if got != c.want || !ok {
			t.Errorf("deviceID(%q) = %q %v, want %q", c.in, got, ok, c.want)
		}
	}
	for _, s := range []string{"10.1.2.3:/vol/ab", "mpx.vmhba32:C0:T0:L0"} {
		if _, ok := deviceID(s); ok {
			t.Errorf("deviceID(%q) is a device", s)
		}
	}
}

// TestJoinedIDs: several device ids in one string (a joined list:
// "a, b", "a;b", PowerShell's "a b") are each a device, for host luns, VM
// naas and datastore extents alike. Before, a VM's joined naas were dropped
// as "not a device": its RDMs looked unused and were offered for unmasking.
func TestJoinedIDs(t *testing.T) {
	doc := `{"vc":"v","esx":{"h":{"luns":"` + tA + ` ` + tB + `"}},
	"vms":{"a":{"hostname":"h","naas":"` + tA + `, ` + tB + `"},
	       "b":{"hostname":"h","naas":"` + strings.ToUpper(tA[4:]) + `;` + tB + `"}},
	"ds":{"d":{"naa":"` + tA + ` | ` + tB + `"}}}`
	e, err := Parse([]byte(doc), "x")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{tA, tB}
	if got := []string(e.ESX["h"].LUNs); !reflect.DeepEqual(got, want) {
		t.Errorf("host luns %v", got)
	}
	for _, vm := range []string{"a", "b"} {
		if got := []string(e.VMs[vm].NAAs); !reflect.DeepEqual(got, want) {
			t.Errorf("vm %s naas %v", vm, got)
		}
	}
	if got := e.DS["d"].Devices(); !reflect.DeepEqual(got, want) {
		t.Errorf("datastore devices %v", got)
	}
	l := Classify([]*Export{e})
	if l[tA].Kind != KindConflict || l[tB].Kind != KindConflict {
		t.Errorf("kinds %s %s", l[tA].Kind, l[tB].Kind)
	}
}

// TestDatastoreDeviceUnreadable: a datastore whose naa is text SANset cannot
// read as a device, and is no NFS, vSAN or vVol id, is not called "not on a
// SAN device": its device is unknown, it is reported, and the vCenter is
// marked as having left something out (so no LUN there reads as unused).
func TestDatastoreDeviceUnreadable(t *testing.T) {
	doc := `{"vc":"v","esx":{"h":{"luns":["` + tA + `"]}},"vms":{},
	"ds":{"vmfs1":{"naa":"ERROR: device lookup timed out"},
	      "nfs1":{"naa":"10.1.2.3:/vol/nfs1"},"nfs2":{"naa":""},
	      "vsan":{"naa":"vsan:52a1b2c3d4e5f6a7-0011223344556677"},
	      "vvol":{"naa":"vvol:6a5b4c3d2e1f0a9b-8c7d6e5f4a3b2c1d"},
	      "url":{"naa":"ds:///vmfs/volumes/5f3a1b2c-11aa22bb-33cc-0050568a0b1c/"}}}`
	e, err := Parse([]byte(doc), "x")
	if err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]bool{"vmfs1": true, "url": true, "nfs1": false, "nfs2": false, "vsan": false, "vvol": false} {
		d := e.DS[name]
		if (d.BadDevice != "") != bad || bad && d.NotSAN != "" || !bad && d.NotSAN == "" {
			t.Errorf("%s: bad %q notSAN %q", name, d.BadDevice, d.NotSAN)
		}
	}
	p := strings.Join(e.Problems, "\n")
	if !strings.Contains(p, "2 datastores whose device SANset cannot read") {
		t.Errorf("problems %q", p)
	}
	if e.LeftOut["ds devices"] != 2 {
		t.Errorf("left out %v", e.LeftOut)
	}
}

// TestLeftOutCounts: items left out are counted per section, so the
// topology can say a vCenter was read only in part.
func TestLeftOutCounts(t *testing.T) {
	e, err := Parse([]byte(`{"vc":"v","esx":{"h1":"oops","h2":{}},"vms":"error","ds":{"a":[1],"b":{},"c":7}}`), "x")
	if err != nil {
		t.Fatal(err)
	}
	if e.LeftOut["esx"] != 1 || e.LeftOut["ds"] != 2 || e.LeftOut["vms"] != -1 {
		t.Errorf("left out %v", e.LeftOut)
	}
	if got := e.LeftOutText(); got != "1 host, every VM, 2 datastores" {
		t.Errorf("text %q", got)
	}
}
