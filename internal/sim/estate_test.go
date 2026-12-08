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

// The estate repeats names across storage systems, each clash a hot object
// and a calm one, on a normal day and a bad one, at both scales.
func TestNameClashes(t *testing.T) {
	for _, c := range []struct {
		name string
		s    Scale
		bad  bool
	}{{"small", Small, false}, {"small bad", Small, true}, {"full", Full, false}, {"full bad", Full, true}} {
		t.Run(c.name, func(t *testing.T) {
			e := New(c.s, 1)
			if c.bad {
				e.MakeBadDay()
			}
			if e.SGs[0][SharedSG] == 0 || e.SGs[1][SharedSG] == 0 {
				t.Errorf("%s not on arrays 0 and 1: %d, %d", SharedSG, e.SGs[0][SharedSG], e.SGs[1][SharedSG])
			}
			if !e.HotSGs[0][SharedSG] || e.HotSGs[1][SharedSG] {
				t.Errorf("%s should be hot on array 0 only", SharedSG)
			}
			a, b := e.PFClashSystems()
			if e.PFVolumeName(a, 0) != SharedPFVolume || e.PFVolumeName(b, 0) != SharedPFVolume || e.PFVolumeName(a, 1) == SharedPFVolume {
				t.Errorf("PowerFlex clash on %d and %d: %s %s", a, b, e.PFVolumeName(a, 0), e.PFVolumeName(b, 0))
			}
			if c.bad && c.s.PowerFlex > 3 && (!e.rebuilding(a) || e.rebuilding(b)) {
				t.Errorf("bad day: system %d should rebuild and %d not", a, b)
			}
			// ONTAP: vol_san_0000 on node 01 of every cluster; on a bad day
			// hot on some clusters and healthy on others.
			hot, calm := 0, 0
			for i := 0; i < c.s.ONTAPClusters; i++ {
				v := e.ONTAPVolumes(i)[0]
				if v.SVM != "svm_san1" || v.Name != "vol_san_0000" || v.Node != ONTAPName(i)+"-01" || len(v.LUNs) == 0 || v.LUNs[0].Name != "lun_0000_0" {
					t.Fatalf("cluster %d first volume %+v", i, v)
				}
				if e.hotAggr(v.Cluster, v.Aggr) {
					hot++
				} else {
					calm++
				}
			}
			if c.bad && c.s.ONTAPClusters >= 3 && (hot == 0 || calm == 0) {
				t.Errorf("vol_san_0000: %d hot, %d calm clusters", hot, calm)
			}
		})
	}
}

// Two devices are datastores in two vCenters: one used in the first and
// mounted empty in the second, one empty in both (Reclaim judges per device).
func TestSharedDatastores(t *testing.T) {
	e := New(Small, 1)
	vcs := map[string]map[string]bool{}
	for vc, dss := range e.DS {
		for _, d := range dss {
			if vcs[d.NAA] == nil {
				vcs[d.NAA] = map[string]bool{}
			}
			vcs[d.NAA][vc] = true
		}
	}
	used := map[string]bool{}
	for _, v := range e.VMs {
		for _, d := range e.DS[v.VC] {
			if d.Name == v.Datastore {
				used[d.NAA] = true
			}
		}
	}
	var withVMs, empty int
	for naa, m := range vcs {
		if len(m) < 2 {
			continue
		}
		if used[naa] {
			withVMs++
		} else {
			empty++
		}
	}
	if withVMs != 1 || empty != 1 {
		t.Errorf("shared datastores: %d with VMs, %d empty; want 1 and 1", withVMs, empty)
	}
}
