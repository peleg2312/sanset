package sim

import (
	"testing"

	"github.com/peleg2312/sanset/internal/sources/ocp"
)

func TestSmallEstate(t *testing.T) {
	e := New(Small, 1)
	if len(e.Hosts) != Small.Hosts || len(e.VMs) != Small.VMs {
		t.Fatalf("hosts %d vms %d", len(e.Hosts), len(e.VMs))
	}
	// Device NAAs use the real PowerMax layout, the one OpenShift handles decode to.
	d := e.Devices[0]
	if want := ocp.PowerMaxNAA(ArrayID(d.Array), d.ID); d.NAA != want {
		t.Errorf("naa %s, want %s", d.NAA, want)
	}
	rdm := 0
	for _, v := range e.VMs {
		if len(v.RDMs) >= Small.MinRDMs {
			rdm++
		}
	}
	if rdm != Small.RDMVMs {
		t.Errorf("%d RDM VMs, want %d", rdm, Small.RDMVMs)
	}
	if err := e.WriteExports(t.TempDir()); err != nil {
		t.Fatal(err)
	}
}
