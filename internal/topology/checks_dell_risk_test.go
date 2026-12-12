package topology

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

func TestDellRiskChecksPowerFlex(t *testing.T) {
	off, on, crit := false, true, 85
	used := 88.0
	s := pfImpactEstate(t, func(pf *powerflex.Inventory) {
		pf.Pools[0].Settings = &powerflex.PoolSettings{RebuildEnabled: &off, RebalanceEnabled: &on, RebuildPolicy: "unlimited", RebalancePolicy: "favorAppIos", CapCritPct: &crit}
		if pf.Pools[0].Health == nil {
			pf.Pools[0].Health = &powerflex.PoolHealth{}
		}
		pf.Pools[0].Health.UsedPct = &used
		pf.SDSs[1].Maintenance, pf.SDSs[1].MaintenanceType = "InMaintenance", "InstantMaintenance"
		pf.SDSs[2].Maintenance, pf.SDSs[2].MaintenanceType = "InMaintenance", "ProtectedMaintenance"
	})
	for id, want := range map[string]string{
		"pflex_rebuild_disabled":  "rebuild is turned off",
		"pflex_rebuild_unlimited": "rebuild I/O priority policy unlimited",
		"pflex_pool_critical":     "88% used, critical line 85%",
		"pflex_sds_instant_maint": "sds-2",
		"pflex_sds_maint":         "ProtectedMaintenance",
	} {
		fs := findingsOf(t, s, id)
		if len(fs) != 1 || !strings.Contains(fs[0].Detail, want) || !strings.Contains(strings.Join(fs[0].Refs, " "), "pflex:pflex-01") {
			t.Errorf("%s: %+v", id, fs)
		}
	}
	for _, id := range []string{"pflex_rebalance_disabled", "pflex_pool_high"} {
		if fs := findingsOf(t, s, id); len(fs) != 0 {
			t.Errorf("%s: %+v", id, fs)
		}
	}
	// Nothing sent: no finding.
	s = pfImpactEstate(t, nil)
	for _, id := range []string{"pflex_rebuild_disabled", "pflex_pool_critical", "pflex_sds_instant_maint", "pflex_rebuild_unlimited"} {
		if fs := findingsOf(t, s, id); len(fs) != 0 {
			t.Errorf("plain %s: %+v", id, fs)
		}
	}
}

func TestDellRiskChecksMetro(t *testing.T) {
	inv := &unisphere.Inventory{Source: "u1", Arrays: []unisphere.ArrayInventory{{Array: "000197900123", Metro: []unisphere.MetroPair{
		{SG: "SG_A", Group: 20, RemoteArray: "000197900124", State: "ActiveBias", Risk: "witness-lost"},
		{SG: "SG_B", Group: 30, RemoteArray: "000197900124", State: "ActiveBias", Risk: "bias"},
		{SG: "SG_C", Group: 40, RemoteArray: "000197900124", State: "ActiveActive"},
	}}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, nil, Inputs{PowerMax: []*unisphere.Inventory{inv}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for id, want := range map[string]string{"pmax_metro_witness_lost": "000197900123 SG_A RDF 20", "pmax_metro_bias": "000197900123 SG_B RDF 30"} {
		fs := findingsOf(t, s, id)
		if len(fs) != 1 || fs[0].Object != want {
			t.Errorf("%s: %+v", id, fs)
		}
	}
}
