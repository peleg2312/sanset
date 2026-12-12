package topology

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHealthChecks(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "topology.db")
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	e := smallEstate()
	e.in.At = t0
	if _, err := Build(ctx, path, e.ex, e.in); err != nil {
		t.Fatal(err)
	}

	// Next build: a host loses its fabric B login, an HBA's zone loses one of its two array ports,
	// and a zone gets a second host HBA.
	e = smallEstate()
	e.in.At = t0.Add(time.Hour)
	var lostHost string
	for _, f := range e.in.Fabric {
		if f.Fabric == "B" && len(f.Logins) > 0 {
			l := f.Logins[len(f.Logins)-1]
			f.Logins = f.Logins[:len(f.Logins)-1]
			for _, x := range e.ex {
				for hn, h := range x.ESX {
					for _, w := range h.PWWNs {
						if w == l.WWPN {
							lostHost = x.VC + "/" + hn
						}
					}
				}
			}
			break
		}
	}
	a := e.in.Fabric[0]
	a.Zones[0].Members = a.Zones[0].Members[:2]
	a.Zones[1].Members = append(a.Zones[1].Members, a.Zones[2].Members[0])
	if _, err := Build(ctx, path, e.ex, e.in); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	res, err := s.CheckResults(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]CheckResult{}
	for _, r := range res {
		got[r.ID] = r
		if !r.Ran && r.ID != "ucs_fi_fabric_mismatch" && r.ID != "zoned_no_devices" && // no UCS or Unisphere ports in this estate
			r.ID != "volume_two_owners" && r.ID != "pflex_unmapped_in_use" && // nor OpenShift or PowerFlex
			!strings.HasPrefix(r.ID, "ontap_") && // nor NetApp LIFs or LUN maps (TestNetAppChecks)
			r.ID != "vhba_vsan_not_trunked" && // nor UCS (TestVHBAVSANNotTrunked)
			r.ID != "mds_port_monitor" && // nor switch config backups (TestDemoPortMonitorAudit)
			r.ID != "zone_smart_no_role" && r.ID != "zone_smart_off" && !strings.HasPrefix(r.ID, "fcalias_") && // nor smart zoning or fcalias reads (TestSmartZoningChecks)
			r.ID != "masked_not_zoned" && r.ID != "masked_one_fabric" && r.ID != "zoned_not_masked" && // nor masking (TestZoneMask)
			!strings.HasPrefix(r.ID, "ocp_") && // nor OpenShift nodes (TestDemoPVDiagnosis)
			!strings.HasPrefix(r.ID, "pmax_") && !strings.HasPrefix(r.ID, "pflex_") && // nor Unisphere masking or PowerFlex SDSs (checks_dell_test.go)
			!strings.HasPrefix(r.ID, "ds_") && // nor vSphere datastore numbers (TestVSphereFacts)
			!strings.HasPrefix(r.ID, "mp_") && !strings.HasPrefix(r.ID, "hba_mixed_") { // nor multipath records or HBA details (TestMultipathChecks, TestHBAInfo; hba_mixed_ucs: TestInteropHosts)
			t.Errorf("%s did not run: %s", r.ID, r.Note)
		}
	}
	for id, n := range map[string]int{"host_one_fabric": 1, "hba_not_logged_in": 1, "hba_one_target": 1, "zone_multi_initiator": 1, "host_single_hba": 0, "zone_no_target": 0} {
		if got[id].Findings != n {
			t.Errorf("%s: %d findings, want %d", id, got[id].Findings, n)
		}
	}
	fs, err := s.Findings(ctx, "host_one_fabric")
	if err != nil || len(fs) != 1 || fs[0].Object != lostHost || fs[0].FirstSeen != t0.Add(time.Hour).Format(time.RFC3339) {
		t.Fatalf("host_one_fabric findings %+v, %v (want %s)", fs, err, lostHost)
	}

	// Third build, nothing new: the finding keeps its first-seen time.
	e2 := e
	e2.in.At = t0.Add(2 * time.Hour)
	if _, err := Build(ctx, path, e2.ex, e2.in); err != nil {
		t.Fatal(err)
	}
	s2, _ := Open(path)
	defer s2.Close()
	fs, _ = s2.Findings(ctx, "host_one_fabric")
	if len(fs) != 1 || fs[0].FirstSeen != t0.Add(time.Hour).Format(time.RFC3339) {
		t.Errorf("first seen not carried: %+v", fs)
	}
}
