package topology

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Smart zoning on fabric A (VSAN 10), off on B (VSAN 20) with roles given;
// an fcalias database with an unused, an empty and a dead fcalias.
func TestSmartZoningChecks(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "topology.db")
	e := smallEstate()
	e.in.At = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	var a0, b0 = e.in.Fabric[0], e.in.Fabric[6]
	a0.SmartZoning = map[int]bool{10: true}
	b0.SmartZoning = map[int]bool{20: false}
	var hostZ, wrongZ, noRoleZ, multiZ string
	n := 0
	for _, inv := range e.in.Fabric {
		for i := range inv.Zones {
			z := &inv.Zones[i]
			z.RolesRead = true
			z.Roles = map[string]string{z.Members[0]: "init", z.Members[1]: "target", z.Members[2]: "target"}
			z.FCAliases = map[string][]string{"fca_" + z.Members[0]: {z.Members[0]}}
			if inv.Fabric != "A" {
				continue
			}
			switch n {
			case 0:
				hostZ = z.Name
			case 1:
				delete(z.Roles, z.Members[2]) // acts as both
				noRoleZ = z.Name
			case 2:
				z.Roles[z.Members[0]] = "target" // host tagged target
				wrongZ = z.Name
			case 3:
				// a cluster zone: a second host HBA, smart zoning keeps them apart
				z.Members = append(z.Members, e.in.Fabric[1].Zones[0].Members[0])
				z.Roles[z.Members[3]] = "init"
				multiZ = z.Name
			}
			n++
		}
	}
	a0.FCAliasDB = map[string][]string{
		"10/fca_" + a0.Zones[0].Members[0]: {a0.Zones[0].Members[0]},
		"10/left_over":                     {"21:00:00:24:ff:99:99:99"},
		"10/empty_one":                     nil,
	}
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
	}
	for id, want := range map[string]int{"zone_smart_no_role": 1, "zone_smart_role_wrong": 1, "zone_smart_off": 1,
		"fcalias_unused": 1, "fcalias_empty": 1, "fcalias_dead_member": 1, "zone_multi_initiator": 0} {
		if !got[id].Ran || got[id].Findings != want {
			t.Errorf("%s: ran %v, %d findings, want %d (%s)", id, got[id].Ran, got[id].Findings, want, got[id].Note)
		}
	}
	fs, _ := s.Findings(ctx, "zone_smart_off")
	if len(fs) != 1 || !strings.Contains(fs[0].Object, "B VSAN 20") {
		t.Errorf("smart off findings %+v", fs)
	}
	x, err := s.ZoneIndex(ctx)
	if err != nil {
		t.Fatal(err)
	}
	flags := map[string][]string{}
	for _, z := range x.Zones {
		flags[z.Name] = z.Flags
		if z.Name == hostZ && (z.Smart != "on" || len(z.FCAliases) != 1) {
			t.Errorf("zone %s smart %q fcaliases %v", z.Name, z.Smart, z.FCAliases)
		}
	}
	if !slices.Contains(flags[noRoleZ], ZoneNoRole) || !slices.Contains(flags[wrongZ], ZoneWrongRole) || slices.Contains(flags[multiZ], ZoneMultiInitiator) {
		t.Errorf("flags no-role %v wrong %v multi %v", flags[noRoleZ], flags[wrongZ], flags[multiZ])
	}
	foundFCA := false
	for _, d := range x.Devices {
		if d.WWPN == a0.Zones[0].Members[0] && strings.HasPrefix(d.FCAlias, "fca_") {
			foundFCA = true
		}
	}
	if !foundFCA {
		t.Errorf("end device has no fcalias name")
	}
	z, _ := x.FindZone("A", 10, wrongZ)
	d, err := s.ZoneDetail(ctx, x, z)
	if err != nil || len(d.List) == 0 || d.List[0].Role == "" {
		t.Errorf("detail %+v %v", d, err)
	}
}
