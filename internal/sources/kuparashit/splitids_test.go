package kuparashit

import (
	"slices"
	"testing"
)

// A space-joined host list that also holds a bare-hex eui id (odd hosts of kup-esx-eui-gaps)
// is split into every id; before it stayed ONE entry and the host saw none of its LUNs.
func TestSplitIDsBareHex(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		want     []string
	}{
		{"prefixed", "naa.aa naa.bb", []string{"naa.aa", "naa.bb"}},
		{"bare hex among naa", "naa.60000970000120000008533030303031 7b2f7c3a00000002e5c1000100000002 naa.6000097000019780999900000000051d",
			[]string{"naa.60000970000120000008533030303031", "7b2f7c3a00000002e5c1000100000002", "naa.6000097000019780999900000000051d"}},
		{"placeholder in the list", "naa.aa mpx.vmhba32:C0:T0:L0 N/A", []string{"naa.aa", "mpx.vmhba32:C0:T0:L0", "N/A"}},
		{"spaced wwn stays one", "60 00 09 70 00 01", []string{"60 00 09 70 00 01"}},
	} {
		if got := splitIDs(tc.in); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
}
