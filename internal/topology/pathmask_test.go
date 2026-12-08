package topology

import (
	"context"
	"slices"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// TestVMPathPortGroup: the VM page path shows only the zoned array ports in
// the device's port group (as impact counts lanes); zoned ports outside it
// are listed apart (Unmasked). Taking down every port the path shows cuts
// the VM, as impact says.
func TestVMPathPortGroup(t *testing.T) {
	const arr = "000120000001"
	pg := func(id string, ports ...string) unisphere.PortGroup { return unisphere.PortGroup{ID: id, Ports: ports} }
	ig := []unisphere.InitiatorGroup{{ID: "IH_esx1", WWPNs: []string{"20:00:00:25:b5:0a:00:01", "20:00:00:25:B5:0B:00:01"}}, {ID: "IH_other", WWPNs: []string{"20:00:00:25:b5:0a:00:99"}}}
	for _, tc := range []struct {
		name          string
		mask          *unisphere.Masking
		shown, hidden []string // FE ports on the HBA rows (both fabrics)
		pgs           []string
	}{
		{"narrow port group", &unisphere.Masking{
			Views:      []unisphere.MaskingView{{ID: "MV_esx1", SG: "SG1", PG: "PG_2", IG: "IH_esx1"}, {ID: "MV_other", SG: "SG1", PG: "PG_4", IG: "IH_other"}},
			PortGroups: []unisphere.PortGroup{pg("PG_2", "FA-1D:4", "1D:5"), pg("PG_4", "FA-1D:4", "FA-2D:4", "FA-1D:5", "FA-2D:5")}, Initiators: ig},
			[]string{"FA-1D:4", "FA-1D:5"}, []string{"FA-2D:4", "FA-2D:5"}, []string{"PG_2"}},
		{"port group as wide as zoning", &unisphere.Masking{
			Views:      []unisphere.MaskingView{{ID: "MV_esx1", SG: "SG1", PG: "PG_4", IG: "IH_esx1"}},
			PortGroups: []unisphere.PortGroup{pg("PG_4", "FA-1D:4", "FA-2D:4", "FA-1D:5", "FA-2D:5")}, Initiators: ig},
			[]string{"FA-1D:4", "FA-1D:5", "FA-2D:4", "FA-2D:5"}, nil, []string{"PG_4"}},
		{"no zoned port in the port group", &unisphere.Masking{
			Views:      []unisphere.MaskingView{{ID: "MV_esx1", SG: "SG1", PG: "PG_X", IG: "IH_esx1"}},
			PortGroups: []unisphere.PortGroup{pg("PG_X", "FA-1D:4")}, Initiators: ig},
			[]string{"FA-1D:4"}, []string{"FA-1D:5", "FA-2D:4", "FA-2D:5"}, []string{"PG_X"}},
		{"device in no view: zoning alone", &unisphere.Masking{
			Views:      []unisphere.MaskingView{{ID: "MV_x", SG: "SG_OTHER", PG: "PG_X"}},
			PortGroups: []unisphere.PortGroup{pg("PG_X", "FA-1D:4")}},
			[]string{"FA-1D:4", "FA-1D:5", "FA-2D:4", "FA-2D:5"}, nil, nil},
		{"no masking read", nil, []string{"FA-1D:4", "FA-1D:5", "FA-2D:4", "FA-2D:5"}, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := impactEstateMask(t, nil, tc.mask)
			ctx := context.Background()
			rows, err := s.VMPath(ctx, "vc-x", "vm-pm")
			if err != nil {
				t.Fatal(err)
			}
			var shown, hidden []string
			var els []Element
			for _, r := range rows {
				if r.WWPN == "" || r.Platform != "powermax" {
					continue
				}
				if !slices.Equal(r.PortGroups, tc.pgs) {
					t.Errorf("%s port groups %v, want %v", r.WWPN, r.PortGroups, tc.pgs)
				}
				for _, x := range r.Targets {
					shown = append(shown, x.FEPort)
					els = append(els, Element{"arrayport", arr + "/" + x.FEPort})
				}
				for _, x := range r.Unmasked {
					hidden = append(hidden, x.FEPort)
				}
			}
			slices.Sort(shown)
			slices.Sort(hidden)
			if !slices.Equal(shown, tc.shown) || !slices.Equal(hidden, tc.hidden) {
				t.Fatalf("shown %v hidden %v, want %v and %v", shown, hidden, tc.shown, tc.hidden)
			}
			// Every port the path draws down: the VM loses its disk.
			im, err := s.ImpactMany(ctx, els)
			if err != nil {
				t.Fatal(err)
			}
			if len(im.LoseAccess) != 1 || im.LoseAccess[0].Name != "vm-pm" {
				t.Errorf("all drawn ports down: lose access %+v, fewer paths %+v", im.LoseAccess, im.LoseRedundancy)
			}
		})
	}
}
