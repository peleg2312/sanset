package topology

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/ocp"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

// One volume, two owners: PVs in two OpenShift clusters, or a PV and an
// ESXi datastore or RDM. And PowerFlex volumes ESXi uses that PowerFlex
// maps to no SDC: a risk, never a reclaim candidate.
func TestVolumeOwnersAndUnmappedInUse(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	const sys = "7b2f7c3a3fa1e00f"
	dev := func(v string) string { return "eui." + sys + v }
	const (
		vDS   = "4a1b3c2d00000006" // ESXi datastore, unmapped, also under a PV in ocp-a
		vTwo  = "4a1b3c2d00000007" // PVs in ocp-a and ocp-b
		vOne  = "4a1b3c2d00000008" // one PV: fine
		vSeen = "4a1b3c2d00000009" // hosts see it, nothing uses it, unmapped
		vGone = "4a1b3c2d0000000a" // no host, unmapped: a reclaim candidate
	)
	for _, e := range ex {
		if h, ok := e.ESX["esx-a1"]; ok {
			h.LUNs = append(h.LUNs, dev(vDS), dev(vSeen))
			e.ESX["esx-a1"] = h
			e.DS["DS-PF"] = kuparashit.Datastore{NAA: dev(vDS), URL: "https://vc-a/dspf"}
		}
	}
	pf := &powerflex.Inventory{Name: "pf", SystemID: sys, System: "pflex-01",
		SDCs: []powerflex.SDC{{ID: "s1", Name: "lnx01", OS: "Linux"}},
		Volumes: []powerflex.Volume{
			{ID: vDS, Name: "vmfs-01"},
			{ID: vTwo, Name: "shared-pv", SDCs: []string{"s1"}},
			{ID: vOne, Name: "app-pv", SDCs: []string{"s1"}},
			{ID: vSeen, Name: "seen-01"},
			{ID: vGone, Name: "gone-01"},
		}}
	rdm := pfx + "32" // db01's RDM in vc-a
	in := Inputs{PowerFlex: []*powerflex.Inventory{pf}, OpenShift: []*ocp.Inventory{
		{Cluster: "ocp-a", Collected: time.Now(), PVs: []ocp.PV{
			{Name: "pv-ds", Phase: "Bound", PFSystem: sys, PFVolume: vDS},
			{Name: "pv-two", Phase: "Bound", PFSystem: sys, PFVolume: vTwo},
			{Name: "pv-one", Phase: "Bound", PFSystem: sys, PFVolume: vOne},
			{Name: "pv-own", Phase: "Bound", NAA: pfx + "ff"}, // a LUN ESXi sees but does not use: one owner
		}},
		{Cluster: "ocp-b", PVs: []ocp.PV{
			{Name: "pv-two", Phase: "Released", PFSystem: sys, PFVolume: vTwo},
			{Name: "pv-rdm", Phase: "Bound", NAA: rdm},
		}},
	}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, in); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()

	fs, err := s.Findings(ctx, "volume_two_owners")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Finding{}
	for _, f := range fs {
		got[f.Object] = f
	}
	if len(fs) != 3 {
		t.Fatalf("%d two-owner findings, want 3: %+v", len(fs), fs)
	}
	f := got["pflex-01/shared-pv"]
	if !strings.HasPrefix(f.Detail, "2 OpenShift clusters") || !strings.Contains(f.Detail, "ocp-b pv-two (Released)") ||
		!strings.Contains(strings.Join(f.Refs, " "), "pflex:pflex-01") || !strings.Contains(strings.Join(f.Refs, " "), "ocp:ocp-b") {
		t.Errorf("two clusters: %+v", f)
	}
	f = got["pflex-01/vmfs-01"]
	if !strings.HasPrefix(f.Detail, "OpenShift and ESXi") || !strings.Contains(f.Detail, "datastore vc-a/DS-PF") || f.Refs[0] != "lun:"+dev(vDS) {
		t.Errorf("PV and datastore: %+v", f)
	}
	f = got[rdm]
	if !strings.Contains(f.Detail, "RDM of vc-a/db01") || !strings.Contains(f.Detail, "ocp-b pv-rdm") {
		t.Errorf("PV and RDM: %+v", f)
	}

	issues, _ := s.IssueCounts(ctx)
	if issues["powerflex_unmapped_in_use"] != 2 || issues["powerflex_volume_unmapped"] != 1 {
		t.Errorf("issues %v: want 2 in use (datastore, seen) and 1 unmapped", issues)
	}
	fs, _ = s.Findings(ctx, "pflex_unmapped_in_use")
	if len(fs) != 2 {
		t.Fatalf("unmapped in use: %+v", fs)
	}
	for _, f := range fs {
		if f.Object == dev(vDS) && !strings.Contains(f.Detail, "datastore vc-a/DS-PF") || f.Object == dev(vSeen) && !strings.Contains(f.Detail, "ESXi hosts still see it") {
			t.Errorf("unmapped in use: %+v", f)
		}
	}
	rc, err := s.Reclaim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var risk *Risk
	for i, r := range rc.Risks {
		if r.Kind == "powerflex_unmapped_in_use" {
			risk = &rc.Risks[i]
		}
	}
	if risk == nil || risk.Count != 2 {
		t.Errorf("reclaim risks %+v", rc.Risks)
	}
	for _, it := range rc.Items {
		if it.Name == "vmfs-01" || it.Ref == dev(vDS) || it.Safe && it.Ref == dev(vSeen) {
			t.Errorf("volume ESXi uses offered for reclaim: %+v", it)
		}
	}
}
