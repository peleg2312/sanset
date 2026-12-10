package kuparashit

import (
	"slices"
	"strings"
	"testing"
)

// TestDeviceNotesAndMaps: RDM mode and LUN numbers printed next to a device
// id, maps keyed by device, and text after the document.
func TestDeviceNotesAndMaps(t *testing.T) {
	const a, b, c = "naa.60000970000197900001533030314142", "naa.60000970000197900001533030314143", "naa.60000970000197900001533030314144"
	hostLUNs := func(v string) string {
		return `{"vc":"vc1","esx":{"h":{"luns":` + v + `}},"vms":{},"ds":{}}`
	}
	vmNAAs := func(v string) string {
		return `{"vc":"vc1","esx":{},"vms":{"v":{"hostname":"h","datastore":"d","naas":` + v + `}},"ds":{}}`
	}
	for _, tc := range []struct {
		name, doc string
		host      bool
		want      []string
		problem   string
	}{
		{"lun map device->number (>255)", hostLUNs(`{"` + a + `":300,"` + b + `":7}`), true, []string{a, b}, ""},
		{"lun map number->device", hostLUNs(`{"300":"` + a + `","7":"` + b + `"}`), true, []string{a, b}, ""},
		{"lun number after id", hostLUNs(`["` + a + `, 300","` + b + `:300"]`), true, []string{a, b}, ""},
		{"bare id with note", hostLUNs(`["` + strings.TrimPrefix(a, "naa.") + ` (LUN 300)"]`), true, []string{a}, ""},
		{"rdm mode in text", vmNAAs(`["` + a + ` (physical)","` + b + `:virtual","` + c + ` physical"]`), false, []string{a, b, c}, ""},
		{"rdm map device->mode", vmNAAs(`{"` + a + `":"physical","` + b + `":{"mode":"virtual"}}`), false, []string{a, b}, ""},
		{"second document", hostLUNs(`["`+a+`"]`) + "\n" + hostLUNs(`["`+b+`"]`), true, []string{a}, "text after the end"},
	} {
		e, err := Parse([]byte(tc.doc), "fb")
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var got []string
		if tc.host {
			got = e.ESX["h"].LUNs
		} else {
			got = e.VMs["v"].NAAs
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %q want %q (problems %v)", tc.name, got, tc.want, e.Problems)
		}
		all := strings.Join(e.Problems, "|")
		if tc.problem == "" && all != "" || !strings.Contains(all, tc.problem) {
			t.Errorf("%s: problems %q, want %q", tc.name, all, tc.problem)
		}
	}
}
