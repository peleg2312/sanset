package sim

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/ocp"
)

func TestSmallEstate(t *testing.T) {
	e := New(Small, 1)
	if len(e.Hosts) != Small.Hosts || len(e.VMs) != Small.VMs+Small.ExtraVMs() {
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

// Every OpenShift PV has a volume of its own, except the deliberate
// two-owner cases: one PowerFlex volume in two clusters, one PowerMax device
// that is also an ESXi datastore.
func TestOCPPlacement(t *testing.T) {
	for _, c := range []struct {
		name string
		s    Scale
		want int
	}{{"small", Small, 1}, {"full", Full, 2}} {
		t.Run(c.name, func(t *testing.T) {
			e := New(c.s, 1)
			esx := map[string]bool{}
			for _, dss := range e.DS {
				for _, d := range dss {
					esx[d.NAA] = true
				}
			}
			for _, v := range e.VMs {
				for _, r := range v.RDMs {
					esx[r] = true
				}
			}
			owners := map[string]int{}
			shared := 0
			for idx := range e.ocpDev {
				for p := range e.ocpDev[idx] {
					switch ocpBackend(p) {
					case "pmax":
						d := e.ocpDev[idx][p]
						owners[d.NAA]++
						if esx[d.NAA] {
							shared++
						}
					case "pflex":
						r := e.ocpPF[idx][p]
						id := "eui." + PFSystemID(r.sys) + PFVolumeID(r.sys, r.vol)
						owners[id]++
						if esx[id] || r.vol < pfOnESXi || r.vol%10 == 0 {
							t.Errorf("PV %d/%d on volume %d of system %d (ESXi's or unmapped)", idx, p, r.vol, r.sys)
						}
					}
				}
			}
			for id, n := range owners {
				if n > 1 {
					shared++
					if !strings.HasPrefix(id, "eui.") {
						t.Errorf("%s bound by %d PVs", id, n)
					}
				}
			}
			if shared != c.want || len(e.TwoOwners) != c.want {
				t.Errorf("%d shared volumes, %d cases; want %d", shared, len(e.TwoOwners), c.want)
			}
		})
	}
}

// The kuparashit data problems: stale RDMs and datastores that are also an
// RDM, at both scales, same on every run.
func TestStaleRDMsAndConflicts(t *testing.T) {
	for _, s := range []Scale{Small, Full} {
		e := New(s, 1)
		if len(e.StaleRDMs) != 3 || len(e.Conflicts) != 2 {
			t.Fatalf("%d stale RDMs, %d conflicts", len(e.StaleRDMs), len(e.Conflicts))
		}
		seen := map[string]bool{}
		for _, h := range e.Hosts {
			for _, l := range h.LUNs {
				seen[l] = true
			}
		}
		for _, v := range e.VMs {
			for _, k := range e.StaleRDMs {
				if v.VC+"/"+v.Name == k && seen[v.RDMs[len(v.RDMs)-1]] {
					t.Errorf("%s: its stale RDM is seen by a host", k)
				}
			}
		}
		for _, c := range e.Conflicts {
			if !seen[c] {
				t.Errorf("conflict %s seen by no host", c)
			}
		}
		if again := New(s, 1); again.StaleRDMs[0] != e.StaleRDMs[0] || again.Conflicts[1] != e.Conflicts[1] {
			t.Error("not deterministic")
		}
	}
}

// Every ONTAP cluster's fake Harvest lists its FC LIFs (fc_lif_labels), and
// each LIF logs in to an MDS port, so the topology links LIF to switch port.
func TestONTAPFCLIFs(t *testing.T) {
	e := New(Small, 1)
	if e.Scale.ONTAPClusters == 0 {
		t.Skip("no ONTAP in this scale")
	}
	rec := httptest.NewRecorder()
	e.Harvest(0).ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	body := rec.Body.String()
	for f := 0; f < 2; f++ {
		for k := 0; k < LIFsPerFabric; k++ {
			if w := NetAppLIF(0, f, k); !strings.Contains(body, `wwpn="`+w+`"`) {
				t.Errorf("fc_lif_labels misses %s", w)
			}
		}
	}
	if !strings.Contains(body, `fc_lif_labels{`) || !strings.Contains(body, `home_node="ntap-01-01"`) {
		t.Error("no fc_lif_labels with a home node")
	}
	if NetAppLIF(1, 0, 0) == NetAppLIF(0, 0, 0) || len(e.NetAppLIFs[0]) != LIFsPerFabric*e.Scale.ONTAPClusters {
		t.Errorf("LIFs per fabric %d, want %d per cluster", len(e.NetAppLIFs[0]), LIFsPerFabric)
	}
}

// The first cluster's fake Harvest serves storage EMS events (and one SANset drops).
func TestHarvestEMS(t *testing.T) {
	e := New(Small, 1)
	if e.Scale.ONTAPClusters == 0 {
		t.Skip("no ONTAP in this scale")
	}
	rec := httptest.NewRecorder()
	e.Harvest(0).ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	body := rec.Body.String()
	for _, want := range []string{`message="LUN.offline"`, `lun_path="/vol/vol_san_0003/lun_0003_0"`, `message="wafl.vol.full"`, `message="callhome.battery.low"`} {
		if !strings.Contains(body, want) {
			t.Errorf("ems_events misses %s", want)
		}
	}
}
