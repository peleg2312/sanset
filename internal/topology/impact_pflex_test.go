package topology

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

// pfImpactEstate: esx1 runs vm-pf on a PowerFlex datastore in pool SP1 of
// protection domain PD1: 4 SDSs (sds-4 holds 2 TiB, the others 1 TiB), 30%
// spare of 4 TiB raw (1.2 TiB). edit changes the inventory before the build.
func pfImpactEstate(t *testing.T, edit func(*powerflex.Inventory)) *Snapshot {
	t.Helper()
	const dev = "eui.7b2f7c3a3fa1e00f4a1b3c2d00000006"
	ex := []*kuparashit.Export{{VC: "vc-x",
		ESX: map[string]kuparashit.Host{"esx1": {LUNs: []string{dev}, Cluster: "CL1"}},
		DS:  map[string]kuparashit.Datastore{"ds-pf": {NAA: dev}},
		VMs: map[string]kuparashit.VM{"vm-pf": {Hostname: "esx1", Datastore: "ds-pf"}}}}
	pf := &powerflex.Inventory{Name: "pf", SystemID: "7b2f7c3a3fa1e00f", System: "pflex-01",
		PDs:     []powerflex.ProtectionDomain{{ID: "pd1", Name: "PD1", State: "Active"}},
		Pools:   []powerflex.Pool{{ID: "p1", Name: "SP1", PDID: "pd1", SparePct: 30, Health: &powerflex.PoolHealth{RawBytes: 4 << 40}}},
		Volumes: []powerflex.Volume{{ID: "4a1b3c2d00000006", Name: "v6", PoolID: "p1", SDCs: []string{"s1"}}},
		SDCs:    []powerflex.SDC{{ID: "s1", Name: "esx1", OS: "Esx"}}}
	for i, n := range []string{"sds-1", "sds-2", "sds-3", "sds-4"} {
		id := "d" + n
		pf.SDSs = append(pf.SDSs, powerflex.SDS{ID: id, Name: n, PDID: "pd1", State: "Normal", MDMConn: "Connected"})
		pf.Devices = append(pf.Devices, powerflex.Device{ID: id + "x", SDSID: id, PoolID: "p1", MaxKb: int64(1+i/3) << 30}) // sds-4: 2 TiB
	}
	if edit != nil {
		edit(pf)
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{PowerFlex: []*powerflex.Inventory{pf}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestPowerFlexImpact(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name    string
		edit    func(*powerflex.Inventory)
		elems   []Element
		verdict string
		reason  string // in some reason
		lose    int    // VMs losing access
		weak    int    // VMs losing redundancy
		unknown bool
	}{
		{name: "one SDS, healthy", elems: []Element{{"sds", "pflex-01/sds-1"}}, verdict: PFSurvivable, reason: "One copy", weak: 1},
		{name: "by source name", elems: []Element{{"sds", "pf/sds-2"}}, verdict: PFSurvivable, weak: 1},
		{name: "pool picks the largest SDS: spare too small", elems: []Element{{"pfpool", "pflex-01/SP1"}},
			edit: func(p *powerflex.Inventory) { p.Pools[0].SparePct = 30 }, verdict: PFCheckFirst, reason: "below the 2.0 TB", weak: 1},
		{name: "spare below SDS", elems: []Element{{"pfpd", "pflex-01/PD1"}},
			edit: func(p *powerflex.Inventory) { p.Pools[0].SparePct = 10 }, verdict: PFCheckFirst, reason: "spare", weak: 1},
		{name: "rebuilding", elems: []Element{{"sds", "pflex-01/sds-1"}},
			edit: func(p *powerflex.Inventory) { p.Pools[0].Health.RebuildBps = 100 << 20 }, verdict: PFCheckFirst, reason: "rebuild running", weak: 1},
		{name: "degraded", elems: []Element{{"sds", "pflex-01/sds-1"}},
			edit: func(p *powerflex.Inventory) { p.Pools[0].Health.DegradedBytes = 1 << 30 }, verdict: PFCheckFirst, reason: "degraded", weak: 1},
		{name: "health not read", elems: []Element{{"sds", "pflex-01/sds-1"}},
			edit: func(p *powerflex.Inventory) { p.Pools[0].Health = nil }, verdict: PFCheckFirst, reason: "not read", weak: 1},
		{name: "disk sizes not read", elems: []Element{{"sds", "pflex-01/sds-1"}},
			edit: func(p *powerflex.Inventory) { p.Devices[0].MaxKb = 0 }, verdict: PFCheckFirst, reason: "not reported", weak: 1},
		{name: "too few SDSs", elems: []Element{{"sds", "pflex-01/sds-1"}},
			edit: func(p *powerflex.Inventory) { p.SDSs, p.Devices = p.SDSs[:2], p.Devices[:2] }, verdict: PFCheckFirst, reason: "at least 3", weak: 1},
		{name: "PD inactive", elems: []Element{{"sds", "pflex-01/sds-1"}},
			edit: func(p *powerflex.Inventory) { p.PDs[0].State = "Inactive" }, verdict: PFCheckFirst, reason: "not Active", weak: 1},
		{name: "two SDSs down", elems: []Element{{"sds", "pflex-01/sds-1"}, {"sds", "pflex-01/sds-2"}}, verdict: PFLoseAccess, reason: "unavailable", lose: 1},
		{name: "one already down", elems: []Element{{"sds", "pflex-01/sds-1"}},
			edit: func(p *powerflex.Inventory) { p.SDSs[2].MDMConn = "Disconnected" }, verdict: PFLoseAccess, reason: "already down: sds-3", lose: 1},
		{name: "two in one fault set", elems: []Element{{"sds", "pflex-01/sds-1"}, {"sds", "pflex-01/sds-2"}},
			edit: func(p *powerflex.Inventory) {
				for i := range p.SDSs {
					p.SDSs[i].FaultSet = []string{"fs1", "fs1", "fs2", "fs3"}[i]
				}
				p.Pools[0].SparePct = 60
			}, verdict: PFSurvivable, weak: 1},
		{name: "PD from pools when SDS has none", elems: []Element{{"sds", "pflex-01/sds-1"}},
			edit: func(p *powerflex.Inventory) {
				for i := range p.SDSs {
					p.SDSs[i].PDID = ""
				}
			}, verdict: PFSurvivable, weak: 1},
		{name: "gateway", elems: []Element{{"pfgateway", "pflex-01"}}, verdict: PFManagementOnly, reason: "SDCs keep reading"},
		{name: "unknown SDS", elems: []Element{{"sds", "pflex-01/nope"}}, unknown: true},
		{name: "unknown system", elems: []Element{{"pfgateway", "nope"}}, unknown: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := pfImpactEstate(t, c.edit)
			im, err := s.ImpactMany(ctx, c.elems)
			if c.unknown {
				if !IsUnknown(err) {
					t.Fatalf("err %v, want unknown", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			pf := im.PowerFlex
			if pf == nil || pf.Verdict != c.verdict {
				t.Fatalf("verdict %+v, want %s", pf, c.verdict)
			}
			if c.reason != "" && !strings.Contains(strings.Join(pf.Reasons, " | "), c.reason) {
				t.Errorf("reasons %q, want %q", pf.Reasons, c.reason)
			}
			if len(im.LoseAccess) != c.lose || len(im.LoseRedundancy) != c.weak {
				t.Errorf("lose %d weak %d, want %d %d", len(im.LoseAccess), len(im.LoseRedundancy), c.lose, c.weak)
			}
			if strings.Contains(pf.Note, "ReadAt") || strings.Contains(pf.Note, "()") {
				t.Errorf("note leaks a field name: %q", pf.Note)
			}
			if strings.Contains(pf.Note, "0001-") {
				t.Errorf("note shows a zero time: %q", pf.Note)
			}
			if pf.Volumes != 1 || pf.SDCCount != 1 || pf.SDCs[0] != "esx1" || pf.VMs != 1 || pf.Hosts != 1 {
				t.Errorf("affected %+v", pf)
			}
		})
	}
}

// An FC element and a PowerFlex SDS in one window: both answers, VMs merged.
func TestPowerFlexImpactWithFC(t *testing.T) {
	s := impactEstate(t)
	if _, err := s.ImpactMany(context.Background(), []Element{{"switch", "mds-a1"}, {"sds", "pf/x"}}); !IsUnknown(err) {
		t.Fatalf("err %v, want unknown sds (the estate has no SDS)", err)
	}
	im, err := s.ImpactMany(context.Background(), []Element{{"switch", "mds-a1"}, {"pfgateway", "pf"}})
	if err != nil {
		t.Fatal(err)
	}
	if im.PowerFlex == nil || im.PowerFlex.Verdict != PFManagementOnly || im.Lanes == 0 {
		t.Fatalf("%+v %+v", im, im.PowerFlex)
	}
}

// Pool names repeat across protection domains (SP1 in PD1 and in PD2): a
// window in PD1 must not count PD2's volumes, and "system/SP1" must not
// silently pick one domain. Volumes show their pool as PD/pool then.
func TestPowerFlexImpactSamePoolName(t *testing.T) {
	ctx := context.Background()
	s := pfImpactEstate(t, func(p *powerflex.Inventory) {
		p.PDs = append(p.PDs, powerflex.ProtectionDomain{ID: "pd2", Name: "PD2", State: "Active"})
		p.Pools = append(p.Pools, powerflex.Pool{ID: "p2", Name: "SP1", PDID: "pd2", SparePct: 30,
			Health: &powerflex.PoolHealth{RawBytes: 4 << 40, DegradedBytes: 1 << 30}})
		p.Volumes = append(p.Volumes, powerflex.Volume{ID: "4a1b3c2d00000007", Name: "v7", PoolID: "p2"})
		for _, n := range []string{"sds-5", "sds-6", "sds-7", "sds-8"} {
			p.SDSs = append(p.SDSs, powerflex.SDS{ID: "d" + n, Name: n, PDID: "pd2", State: "Normal", MDMConn: "Connected"})
			p.Devices = append(p.Devices, powerflex.Device{ID: "d" + n + "x", SDSID: "d" + n, PoolID: "p2", MaxKb: 1 << 30})
		}
	})
	if _, err := s.ImpactMany(ctx, []Element{{"pfpool", "pflex-01/SP1"}}); !IsBadElement(err) || !strings.Contains(err.Error(), "PD1, PD2") {
		t.Errorf("ambiguous pool: %v, want a bad element naming both domains", err)
	}
	im, err := s.ImpactMany(ctx, []Element{{"pfpool", "pflex-01/PD2/SP1"}})
	if err != nil {
		t.Fatal(err)
	}
	if pf := im.PowerFlex; pf.Verdict != PFCheckFirst || len(pf.Domains) != 1 || pf.Domains[0].PD != "PD2" || pf.Volumes != 1 || pf.VolumeList[0] != "pflex-01/PD2/SP1/v7" ||
		len(pf.Reasons) == 0 || !strings.HasPrefix(pf.Reasons[0], "pflex-01/PD2/SP1: already degraded") {
		t.Errorf("PD2/SP1: %+v", pf)
	}
	im, err = s.ImpactMany(ctx, []Element{{"sds", "pflex-01/sds-1"}, {"sds", "pflex-01/sds-2"}})
	if err != nil {
		t.Fatal(err)
	}
	if pf := im.PowerFlex; pf.Verdict != PFLoseAccess || pf.Volumes != 1 || pf.VolumeList[0] != "pflex-01/PD1/SP1/v6" {
		t.Errorf("two SDSs of PD1 counted PD2's volumes: %+v", pf)
	}
}

func TestSiteClock(t *testing.T) {
	if got := siteClock(""); got != "" {
		t.Errorf("empty: %q", got)
	}
	if got := siteClock("0001-01-01T00:00:00Z"); got != "" {
		t.Errorf("zero: %q", got)
	}
	if got := siteClock("not a time"); got != "" {
		t.Errorf("bad: %q", got)
	}
	if got := siteClock("2026-12-10T08:00:00Z"); !strings.HasPrefix(got, "2026-12-10 ") && !strings.HasPrefix(got, "2026-12-09 ") {
		t.Errorf("site time %q", got)
	}
}
