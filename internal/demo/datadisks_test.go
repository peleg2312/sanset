package demo

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

// roadmap #19 in the demo: one vCenter lists data disks on second
// datastores (exact counts); the others name one per VM (a floor, check first).
func TestDemoDataDisks(t *testing.T) {
	e := Build(Scale{VCenters: 14, Hosts: 400, VMs: 4000})
	if e.DataDiskVC == "" {
		t.Fatal("no vCenter with data disks")
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), path, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	s, err := topology.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	var multiNAA, singleNAA, vm string
	for _, x := range e.Exports {
		for n, v := range x.VMs {
			if x.VC == e.DataDiskVC && len(v.Datastores) > 1 && multiNAA == "" {
				multiNAA, vm = x.DS[v.Datastores[1]].NAA, x.VC+"/"+n
			}
			if x.VC != e.DataDiskVC && !x.MultiDatastore() && singleNAA == "" && x.DS[v.Datastore].NAA != "" {
				singleNAA = x.DS[v.Datastore].NAA
			}
		}
	}
	for _, c := range []struct {
		name, naa string
		note      bool
	}{{"all datastores listed", multiNAA, false}, {"one datastore per VM", singleNAA, true}} {
		t.Run(c.name, func(t *testing.T) {
			d, err := s.LUN(ctx, c.naa)
			if err != nil {
				t.Fatal(err)
			}
			if d.Delete.Verdict == "safe_to_unmask" {
				t.Errorf("datastore LUN marked safe: %s", d.Delete.Reason)
			}
			// A device can be a datastore in two vCenters; the note follows any one-per-VM vCenter.
			if c.note && d.VMCountNote == "" || !c.note && len(d.OneDSPerVM) == 0 && d.VMCountNote != "" {
				t.Errorf("note %q (one per VM in %v)", d.VMCountNote, d.OneDSPerVM)
			}
			if !c.note {
				found := false
				for _, r := range d.VMRefs {
					found = found || r == vm
				}
				if !found {
					t.Errorf("%s has a data disk on %s but no path", vm, c.naa)
				}
			}
		})
	}
}
