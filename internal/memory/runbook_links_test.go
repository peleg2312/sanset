package memory

import "testing"

// TestElemLinkOpensAPage: every element link names a route and a filter the UI has, and keeps the
// object (a PowerFlex or NetApp element listed nothing with ?kind=powerflex / ?kind=netapp).
func TestElemLinkOpensAPage(t *testing.T) {
	for _, c := range []struct{ el, want string }{
		{"array:000120000001", "/luns?array=000120000001"},
		{"sg:000120000001/SG_A", "/luns?group=000120000001%2FSG_A"},
		{"switch:mds-a01", "/fabric/mds-a01"},
		{"port:mds-a01/fc1/3", "/fabric/mds-a01?port=fc1%2F3"},
		{"host:vc01/esx01.corp", "/hosts/vc01/esx01.corp"},
		{"pfvol:pflex-07/vol 1", "/luns?pfvolume=pflex-07%2Fvol+1"},
		{"pfpool:pflex-07/SP-SSD-1", "/heatmap?platform=powerflex&array=pflex-07"},
		{"pfsystem:pflex-07", "/heatmap?platform=powerflex&array=pflex-07"},
		{"aggr:ntap-03/aggr1_01", "/heatmap?platform=ontap&array=ntap-03"},
		{"navol:ntap-03/svm1/vol1", "/heatmap?platform=ontap&array=ntap-03"},
		{"ontap:ntap-03", "/heatmap?platform=ontap&array=ntap-03"},
	} {
		if got := elemLink(c.el); got != c.want {
			t.Errorf("elemLink(%q) = %q, want %q", c.el, got, c.want)
		}
	}
}
