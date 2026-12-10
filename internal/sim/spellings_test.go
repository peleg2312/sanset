package sim

import (
	"strings"
	"testing"
)

// TestSpellingsSite: the estate read through every real reader, once as the
// sources normally spell their ids and once with each source spelling them
// its own way (FaultIDSpellings). Every count, join, impact answer, removal
// verdict and metric series must be the same.
func TestSpellingsSite(t *testing.T) {
	small := Small
	small.OCPClusters = 2
	small.HostsPerCluster = 4 // ten clusters: one has NetApp LUNs
	run := func(spell bool, port int) *siteRun {
		e := New(small, 1)
		if spell {
			if err := e.SetFaults(FaultIDSpellings); err != nil {
				t.Fatal(err)
			}
		}
		vm := ""
		if !testing.Short() {
			vm = harvestVM(t, e, port)
		}
		return runSite(t, e, vm)
	}
	normal := run(false, 20640)
	if !testing.Short() && normal.Stats.ONTAPLUNs == 0 {
		t.Log("no VictoriaMetrics binary: ONTAP not covered")
	}
	// Every spelling of a LUN, WWPN or host finds the object.
	for k, v := range normal.Matched {
		if strings.HasPrefix(k, "lookup_") || strings.HasPrefix(k, "search_") {
			t.Logf("%s = %d", k, v)
			want := normal.Matched["lookup_lun_exact"]
			if strings.HasPrefix(k, "search_") {
				want = normal.Matched["search_wwpn_colon"]
			}
			if want == 0 || v != want {
				t.Errorf("%s: %d found, want %d", k, v, want)
			}
		}
	}
	st := normal.Stats
	t.Logf("joins: paths %d, VM-device %d, PowerMax linked %d, PowerFlex matched %d, PVs matched %d, UCS vHBAs %d, logins %d, ONTAP LUNs %d linked %d LIFs %d",
		st.Paths, st.HostLUNs, st.PowerMaxLinked, st.PFMatched, st.PVsMatched, st.VHBAs, st.Logins, st.ONTAPLUNs, st.ONTAPLinked, st.ONTAPLIFs)
	t.Logf("Aria VMs matched %d, unmatched %d", normal.Matched["aria_vms_matched"], normal.Matched["aria_vms_unmatched"])
	compareRuns(t, normal, run(true, 20641))
}

// TestSpellingsWithOtherFaults: the same, with the odd answers the sources
// give on other days (each without Harvest: the estate's own VM-to-device
// paths, fabric, PowerMax, PowerFlex and OpenShift joins).
func TestSpellingsWithOtherFaults(t *testing.T) {
	if testing.Short() {
		t.Skip("six more estates")
	}
	small := Small
	small.OCPClusters = 2
	small.HostsPerCluster = 4
	for _, extra := range []string{FaultMDSZoneForms, FaultMDSNPV, FaultKupDeviceForms, FaultKupNameDrift, FaultKupEUIGaps, FaultUniPortsShape, FaultUniPortsClassic} {
		t.Run(extra, func(t *testing.T) {
			run := func(faults string) *siteRun {
				e := New(small, 1)
				if err := e.SetFaults(faults); err != nil {
					t.Fatal(err)
				}
				return runSite(t, e, "")
			}
			compareRuns(t, run(extra), run(extra+","+FaultIDSpellings))
		})
	}
}
