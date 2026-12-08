package topology

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

// The site's shape (Gilad, 2026-12-08): PowerFlex datastores and RDMs carry
// eui.<system id><volume id> (Dell: the last 16 digits are the volume id),
// pwwns have colons, NFS datastores have an empty or missing naa. Read
// through Parse as on site, with upper case ids from the export and the
// gateway, the SDC's own size-0 device on each host, and one host device
// whose first 16 digits are not the system id.
func TestEUISiteShape(t *testing.T) {
	const (
		sys      = "8C40194F563E090F" // as the gateway may print it
		sysLow   = "8c40194f563e090f"
		volDS    = "2902B2D500000010"
		volRDM   = "2902b2d600000011"
		volOdd   = "2902b2d700000012" // host shows another prefix
		volTwice = "2902b2d800000013" // id on two systems: no tail match
		sdcID    = "997fade30000000f"
	)
	dsDev := "EUI." + sys + volDS // as an export may write it
	rdmDev := "eui." + sysLow + volRDM
	oddDev := "eui.1111222233334444" + volOdd
	twiceDev := "eui.5555666677778888" + volTwice
	ghost := "eui." + sysLow + sdcID
	e, err := kuparashit.Parse([]byte(`{"vc":"vc-a",
 "esx":{
  "esx1":{"pwwns":["20:00:00:25:B5:00:00:01"],"luns":["`+dsDev+`","`+strings.ToUpper(rdmDev)+`","`+oddDev+`","`+twiceDev+`","`+ghost+`"],"cluster":"CL"},
  "esx2":{"pwwns":["20:00:00:25:b5:00:00:02"],"luns":["`+dsDev+`","`+rdmDev+`","`+oddDev+`","`+twiceDev+`","eui.`+sysLow+`997fade300000010"],"cluster":"CL"}},
 "vms":{
  "app1":{"hostname":"esx1","datastore":"PF-DS01","naas":["`+strings.ToUpper(rdmDev)+`"]},
  "web1":{"hostname":"esx2","datastore":"NFS-A","naas":"not found"},
  "web2":{"hostname":"esx2","datastore":"NFS-B","naas":""}},
 "ds":{
  "PF-DS01":{"naa":"`+dsDev+`","size":1000},
  "PF-ODD": {"naa":"`+oddDev+`","size":1000},
  "NFS-A":  {"naa":"","size":500},
  "NFS-B":  {"size":500}}}`), "vc-a")
	if err != nil {
		t.Fatal(err)
	}
	pf := &powerflex.Inventory{Name: "pflex-01", SystemID: sys, System: "pflex-01",
		Pools: []powerflex.Pool{{ID: "p1", Name: "SP1"}},
		SDCs:  []powerflex.SDC{{ID: strings.ToUpper(sdcID), Name: "esx1", OS: "Esx"}, {ID: "997fade300000010", Name: "esx2", OS: "Esx"}},
		Volumes: []powerflex.Volume{
			{ID: volDS, Name: "pf-ds01", PoolID: "p1", SDCs: []string{"997fade30000000f"}},
			{ID: strings.ToUpper(volRDM), Name: "pf-rdm01", PoolID: "p1", SDCs: []string{"997fade30000000f"}},
			{ID: volOdd, Name: "pf-odd", PoolID: "p1", SDCs: []string{"997fade30000000f"}},
			{ID: volTwice, Name: "pf-twice-1", PoolID: "p1"},
		}}
	pf2 := &powerflex.Inventory{Name: "pflex-02", SystemID: "aaaabbbbccccdddd", System: "pflex-02",
		Volumes: []powerflex.Volume{{ID: volTwice, Name: "pf-twice-2"}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	st, err := Build(context.Background(), path, []*kuparashit.Export{e}, Inputs{PowerFlex: []*powerflex.Inventory{pf, pf2}})
	if err != nil {
		t.Fatal(err)
	}
	if st.PFMatched != 3 { // datastore, RDM, odd prefix by its volume id; never the shared id
		t.Errorf("matched %d, want 3", st.PFMatched)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()

	lower := strings.ToLower(dsDev)
	for dev, want := range map[string]string{lower: "pf-ds01", rdmDev: "pf-rdm01", oddDev: "pf-odd"} {
		d, err := s.LUN(ctx, dev)
		if err != nil {
			t.Fatalf("%s: %v", dev, err)
		}
		if d.PowerFlex == nil || d.PowerFlex.Name != want || len(d.HostRefs) != 2 {
			t.Errorf("%s: powerflex %+v hosts %v, want %s", dev, d.PowerFlex, d.HostRefs, want)
		}
	}
	if d, _ := s.LUN(ctx, twiceDev); d == nil || d.PowerFlex != nil {
		t.Errorf("an id two systems share was matched by its tail: %+v", d)
	}
	d, _ := s.LUN(ctx, rdmDev)
	if d.Kind != kuparashit.KindRDM || len(d.RDMVMRefs) != 1 {
		t.Errorf("RDM: kind %s, VMs %v", d.Kind, d.RDMVMRefs)
	}

	// VM page: the datastore and the RDM are PowerFlex lanes over IP, seen by the host.
	vm, err := s.VM(ctx, "vc-a", "app1")
	if err != nil {
		t.Fatal(err)
	}
	via := map[string]string{}
	for _, p := range vm.Paths {
		if p.Platform != "powerflex" || !p.HostSeesLUN || p.WWPN != "" {
			t.Errorf("app1 path %+v", p)
		}
		via[p.NAA] = p.Via
	}
	if via[lower] != "datastore" || via[rdmDev] != "rdm" {
		t.Errorf("app1 paths %v", via)
	}

	// The SDC's own device is no LUN: not in the list, not on Reclaim.
	for _, g := range []string{ghost, "eui." + sysLow + "997fade300000010"} {
		if _, err := s.LUN(ctx, g); err == nil {
			t.Errorf("SDC device %s is a LUN", g)
		}
	}
	rc, err := s.Reclaim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range rc.Items {
		if strings.Contains(it.Ref, sdcID) || strings.HasPrefix(it.Name, "NFS-") && !strings.Contains(it.Detail, "not on a SAN device") {
			t.Errorf("reclaim %+v", it)
		}
	}

	// NFS with no naa: no problem, no LUN, no blind path.
	issues, _, err := s.IssuesOf(ctx, 100, "path_host_blind", "datastore_without_naa")
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 0 {
		t.Errorf("issues %+v", issues)
	}
	var n int
	_ = s.db.QueryRow(`SELECT count(*) FROM luns WHERE naa NOT LIKE 'eui.%'`).Scan(&n)
	if n != 0 {
		t.Errorf("%d LUNs that are no eui. device", n)
	}

	// Search: the device with or without eui., in any case, and the volume id alone.
	for _, q := range []string{lower, strings.ToUpper(lower), strings.TrimPrefix(lower, "eui."), strings.ToLower(volDS)} {
		hits, err := s.Search(ctx, q, 5)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, h := range hits {
			found = found || h.Ref == lower || strings.HasSuffix(h.Ref, lower)
		}
		if !found {
			t.Errorf("search %q: %+v", q, hits)
		}
	}
}
