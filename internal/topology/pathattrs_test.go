package topology

import (
	"context"
	"slices"
	"testing"
)

// Every VM gets the attributes of its whole path: host side (switches, ISLs,
// zoned front-end ports on its own arrays) and device side (array, group,
// PowerFlex pool).
func TestPathAttrs(t *testing.T) {
	s := impactEstate(t)
	ix, err := s.PathAttrs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	attrs := func(vm string) map[string][]string {
		id := ix.ItemID(vm)
		if id < 0 {
			t.Fatalf("%s not indexed", vm)
		}
		out := map[string][]string{}
		for _, v := range ix.Attrs[id] {
			k := ix.Kinds[ix.KindOf[v]]
			out[k] = append(out[k], ix.Values[v])
		}
		for k := range out {
			slices.Sort(out[k])
		}
		return out
	}
	for _, tc := range []struct {
		vm, kind string
		want     []string
	}{
		{"vc-x/vm-pm", AttrHost, []string{"vc-x/esx1"}},
		{"vc-x/vm-pm", AttrCluster, []string{"vc-x/CL1"}},
		{"vc-x/vm-pm", AttrArray, []string{"000120000001"}},
		{"vc-x/vm-pm", AttrSG, []string{"000120000001/SG1"}},
		{"vc-x/vm-pm", AttrDirector, []string{"000120000001 FA-1D", "000120000001 FA-2D"}},
		{"vc-x/vm-pm", AttrFEPort, []string{"000120000001 FA-1D:4", "000120000001 FA-1D:5", "000120000001 FA-2D:4", "000120000001 FA-2D:5"}},
		{"vc-x/vm-pm", AttrSwitch, []string{"mds-a2", "mds-b2"}},
		{"vc-x/vm-pm", AttrISL, []string{"mds-a2", "mds-b2"}},
		{"vc-x/vm-pm", AttrDatastore, []string{"vc-x/ds-pm"}},
		// vm-na is on the same host but no PowerMax device: no array ports.
		{"vc-x/vm-na", AttrDirector, nil},
		{"vc-x/vm-na", AttrSwitch, []string{"mds-a2", "mds-b2"}},
		{"vc-x/vm-pf", AttrPFSystem, []string{"pf"}},
		{"vc-x/vm-pf", AttrArray, nil},
	} {
		if got := attrs(tc.vm)[tc.kind]; !slices.Equal(got, tc.want) {
			t.Errorf("%s %s = %v, want %v", tc.vm, tc.kind, got, tc.want)
		}
	}
	if again, _ := s.PathAttrs(context.Background()); again != ix {
		t.Error("not cached")
	}
}
