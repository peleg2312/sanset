package topology

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/ocp"
	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

func TestOpenShiftJoinAndDeleteCheck(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	const pfDev = "eui.7b2f7c3a3fa1e00f4a1b3c2d00000006"
	for _, e := range ex {
		if h, ok := e.ESX["esx-a1"]; ok {
			h.LUNs = append(h.LUNs, pfDev)
			e.ESX["esx-a1"] = h
		}
	}
	orphan := pfx + "ff" // unused LUN in the fixture: esx-a1 sees it, nothing uses it
	pf := &powerflex.Inventory{Name: "pf", SystemID: "7b2f7c3a3fa1e00f", System: "pf",
		Volumes: []powerflex.Volume{{ID: "4a1b3c2d00000006", Name: "v6", SDCs: []string{"s1"}}},
		SDCs:    []powerflex.SDC{{ID: "s1", Name: "esx-a1", OS: "Esx"}}}
	cl := &ocp.Inventory{Cluster: "ocp-prod", Collected: time.Now(), PVs: []ocp.PV{
		{Name: "pv-a", Claim: "billing/db-data", Phase: "Bound", NAA: orphan, Pods: []string{"billing/db-0"}},
		{Name: "pv-b", Claim: "web/cache", Phase: "Bound", PFVolume: "4a1b3c2d00000006"}, // old handle: volume id only
		{Name: "pv-c", Phase: "Released", NAA: "naa.60000970000120000001533030309999"},   // device no ESXi host sees
		{Name: "pv-nfs", Claim: "web/shared", Phase: "Bound", Driver: "csi.trident.netapp.io", ONTAPVolume: "trident_pvc_nfs", Protocol: "file"},
		{Name: "pv-nvme", Claim: "billing/ledger", Phase: "Bound", Driver: "csi.trident.netapp.io", ONTAPVolume: "trident_pvc_ledger", Protocol: "block", Pods: []string{"billing/ledger-0"}},
	}}
	path := filepath.Join(t.TempDir(), "topology.db")
	st, err := Build(context.Background(), path, ex, Inputs{PowerFlex: []*powerflex.Inventory{pf}, OpenShift: []*ocp.Inventory{cl}})
	if err != nil {
		t.Fatal(err)
	}
	if st.PVs != 5 || st.PVsMatched != 3 || st.PVsONTAP != 1 {
		t.Errorf("stats %+v", st)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	d, err := s.LUN(ctx, orphan)
	if err != nil {
		t.Fatal(err)
	}
	if !d.OpenShift || len(d.PVCs) != 1 || d.PVCs[0].Claim != "billing/db-data" || len(d.PVCs[0].Pods) != 1 {
		t.Fatalf("pvcs %+v", d.PVCs)
	}
	if d.Delete.Verdict != "in_use" {
		t.Errorf("LUN under a PVC: %s %s", d.Delete.Verdict, d.Delete.Reason)
	}
	for _, m := range d.Delete.Missing {
		if m == "OpenShift PVCs" {
			t.Error("OpenShift still listed as not covered")
		}
	}
	if d, _ = s.LUN(ctx, pfDev); len(d.PVCs) != 1 || d.Delete.Verdict != "in_use" {
		t.Errorf("PowerFlex device under a PVC: %+v %s", d.PVCs, d.Delete.Verdict)
	}
	// A device only OpenShift uses still gets a device page, linked to its PV.
	if d, err := s.LUN(ctx, "naa.60000970000120000001533030309999"); err != nil || d.Kind != KindOpenShift || len(d.PVCs) != 1 || d.PVCs[0].PV != "pv-c" {
		t.Errorf("OpenShift-only device: %+v %v", d, err)
	}
	hits, _ := s.Search(ctx, "db-data", 5)
	if len(hits) != 1 || hits[0].Kind != "pvc" || hits[0].Ref != orphan {
		t.Errorf("search %+v", hits)
	}
	issues, _ := s.IssueCounts(ctx)
	if issues["pv_unbound"] != 1 {
		t.Errorf("issues %v", issues)
	}
	// The OpenShift volumes page.
	sum, err := s.OpenShift(ctx)
	if err != nil || len(sum.Clusters) != 1 {
		t.Fatalf("summary %+v %v", sum, err)
	}
	c := sum.Clusters[0]
	if c.PVs != 5 || c.Bound != 4 || c.Unbound != 1 || c.Unlinked != 1 || c.Pods != 2 || c.NoPods != 2 || c.Namespaces != 2 {
		t.Errorf("cluster %+v", c)
	}
	if c.Backends["other"] != 0 || c.Backends["powerflex"] != 1 || c.Backends["fc"] != 2 || c.Backends["ontap"] != 2 { // Trident NAS and SAN
		t.Errorf("backends %v", c.Backends)
	}
	if len(sum.Namespaces) != 2 {
		t.Errorf("namespaces %+v", sum.Namespaces)
	}
	pvs, total, err := s.ListPVs(ctx, PVFilter{}, Page{Limit: 10})
	if err != nil || total != 5 || pvs[0].Claim != "billing/db-data" || pvs[0].Namespace != "billing" || pvs[0].NAA != orphan || pvs[0].PodNames != "billing/db-0" {
		t.Fatalf("list %+v %d %v", pvs, total, err)
	}
	if pvs[4].PV != "pv-c" || pvs[4].Linked || pvs[4].Backend != "fc" {
		// pv-c is a block device that no array inventory knows.
		t.Errorf("last row %+v", pvs[4])
	}
	for _, tc := range []struct {
		f    PVFilter
		want int
	}{
		{PVFilter{Namespace: "web"}, 2},
		{PVFilter{Backend: "ontap"}, 2},
		{PVFilter{Health: "unlinked"}, 1}, // the Trident SAN and NAS PVs are not "missing"
		{PVFilter{Backend: "powerflex"}, 1},
		{PVFilter{Health: "unbound"}, 1},
		{PVFilter{Health: "nopods"}, 2},
		{PVFilter{Q: "db-0"}, 1},       // pod name
		{PVFilter{Q: "3030309999"}, 1}, // NAA
		{PVFilter{Q: "nothing-here"}, 0},
		{PVFilter{Cluster: "ocp-prod", Q: "cache"}, 1},
	} {
		if _, n, err := s.ListPVs(ctx, tc.f, Page{Limit: 10}); err != nil || n != tc.want {
			t.Errorf("%+v: %d %v, want %d", tc.f, n, err, tc.want)
		}
	}
	if rows, _, _ := s.ListPVs(ctx, PVFilter{}, Page{Limit: 10, Sort: "-pods"}); rows[0].Pods != 1 {
		t.Errorf("sort by pods: %+v", rows[0])
	}
	keys, err := s.PVKeys(ctx, PVFilter{})
	if err != nil || len(keys) != 5 || keys[2].Volume != "pf/v6" || keys[1].ONTAP != "trident_pvc_ledger" || keys[3].ONTAP != "" {
		t.Fatalf("keys %+v %v", keys, err)
	}
	byID, err := s.PVsByID(ctx, []int64{keys[4].ID, keys[0].ID})
	if err != nil || len(byID) != 2 || byID[0].PV != "pv-c" || byID[1].PV != "pv-a" {
		t.Errorf("by id %+v %v", byID, err)
	}
	// A claim with no device is still found and opens this page.
	if rows, _, _ := s.ListPVs(ctx, PVFilter{Backend: "ontap"}, Page{Limit: 5, Sort: "pv"}); len(rows) != 2 || rows[0].NASVolume != "trident_pvc_nfs" || rows[0].ONTAPVolume != "" || !rows[0].Linked ||
		rows[1].ONTAPVolume != "trident_pvc_ledger" || rows[1].NASVolume != "" || !rows[1].Linked {
		t.Errorf("ontap rows %+v", rows)
	}
	if hits, _ := s.Search(ctx, "ledger", 5); len(hits) != 1 || hits[0].Ref != "ocp:ocp-prod/pv-nvme" {
		t.Errorf("search nvme %+v", hits)
	}
	if hits, _ := s.Search(ctx, "shared", 5); len(hits) != 1 || hits[0].Ref != "ocp:ocp-prod/pv-nfs" {
		t.Errorf("search no device %+v", hits)
	}
}

// A Trident ontap-san PV (iSCSI/FC) names its FlexVol, not its LUN. The LUN
// in that FlexVol is OpenShift's: the device page must not say "Not an
// OpenShift volume" and Reclaim must not offer it. An NFS PV of the same
// name pattern links no LUN.
func TestTridentSANLunIsOpenShift(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	const (
		sanLUN  = "naa.600a098038304b733030313530303031" // in trident_pvc_orders, no ESXi host
		esxLUN  = "naa.600a098038304b733030313530303032" // in trident_pvc_seen, esx-a1 sees it (unused to VMware)
		nfsLUN  = "naa.600a098038304b733030313530303033" // a LUN in a volume an NFS PV names
		freeLUN = "naa.600a098038304b733030313530303034" // nobody's
		ecoLUN  = "naa.600a098038304b733030313530303035" // ontap-san-economy: LUN trident_pvc_eco in a shared pool FlexVol
	)
	for _, e := range ex {
		if h, ok := e.ESX["esx-a1"]; ok {
			h.LUNs = append(h.LUNs, esxLUN, freeLUN, ecoLUN)
			e.ESX["esx-a1"] = h
		}
	}
	lun := func(vol, name, serial string) ontap.LUN {
		return ontap.LUN{Cluster: "ntap-11", SVM: "svm_k8s", Volume: vol, Name: name, SerialHex: serial}
	}
	inv := &ontap.Inventory{LUNs: []ontap.LUN{
		lun("trident_pvc_orders", "lun0", "38304b733030313530303031"),
		lun("trident_pvc_seen", "lun0", "38304b733030313530303032"),
		lun("trident_pvc_share", "lun0", "38304b733030313530303033"),
		lun("vol_free", "lun0", "38304b733030313530303034"),
		lun("trident_lun_pool_k8s_XYZ", "trident_pvc_eco", "38304b733030313530303035"),
		lun("trident_lun_pool_k8s_XYZ", "trident_pvc_eco2", "38304b733030313530303036"),
	}}
	cl := &ocp.Inventory{Cluster: "ocp-prod", PVs: []ocp.PV{
		{Name: "pv-orders", Claim: "shop/orders", Phase: "Bound", Driver: "csi.trident.netapp.io", ONTAPVolume: "trident_pvc_orders", Protocol: "block"},
		{Name: "pv-seen", Claim: "shop/seen", Phase: "Bound", Driver: "csi.trident.netapp.io", ONTAPVolume: "trident_pvc_seen"}, // older Trident: no protocol
		{Name: "pv-share", Claim: "shop/share", Phase: "Bound", Driver: "csi.trident.netapp.io", ONTAPVolume: "trident_pvc_share", Protocol: "file"},
		{Name: "pv-eco", Claim: "shop/eco", Phase: "Failed", Driver: "csi.trident.netapp.io", ONTAPVolume: "trident_pvc_eco", Protocol: "block"}, // backend type unknown: fallback by LUN name
		{Name: "pv-eco2", Claim: "shop/eco2", Phase: "Bound", Driver: "csi.trident.netapp.io", ONTAPLUN: "trident_pvc_eco2", Protocol: "block"},
	}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{ONTAP: inv, OpenShift: []*ocp.Inventory{cl}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	for _, tc := range []struct {
		naa, kind, verdict, claim string
	}{
		{sanLUN, KindOpenShift, "in_use", "shop/orders"},
		{esxLUN, KindOpenShift, "in_use", "shop/seen"},
		{nfsLUN, KindNoHost, "check_first", ""},
		{freeLUN, kuparashit.KindUnused, "check_first", ""}, // ONTAP igroups are not read
		{ecoLUN, KindOpenShift, "check_first", "shop/eco"},  // Failed PV, no pod: Reclaim lists it too
	} {
		d, err := s.LUN(ctx, tc.naa)
		if err != nil {
			t.Fatalf("%s: %v", tc.naa, err)
		}
		claim := ""
		if len(d.PVCs) == 1 {
			claim = d.PVCs[0].Claim
		}
		if d.Kind != tc.kind || d.Delete.Verdict != tc.verdict || claim != tc.claim || len(d.PVCs) > 1 {
			t.Errorf("%s: kind %s verdict %s pvcs %+v, want %s %s %q", tc.naa, d.Kind, d.Delete.Verdict, d.PVCs, tc.kind, tc.verdict, tc.claim)
		}
	}
	rc, err := s.Reclaim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var refs []string
	for _, it := range rc.Items {
		if it.Kind == "lun" {
			refs = append(refs, it.Ref)
		}
		// An ONTAP LUN is listed under its cluster, so the array filter finds it.
		if it.Ref == freeLUN && it.Where != "ntap-11" {
			t.Errorf("reclaim %s: where %q, want ntap-11", freeLUN, it.Where)
		}
	}
	if !slices.Contains(refs, freeLUN) || slices.Contains(refs, esxLUN) || slices.Contains(refs, ecoLUN) {
		t.Errorf("reclaim LUNs %v: want %s, not %s or %s", refs, freeLUN, esxLUN, ecoLUN)
	}
	// Economy PVs end up on the real shared FlexVol, for latency by volume.
	for _, pv := range []string{"pv-eco", "pv-eco2"} {
		var vol, l string
		if err := s.db.QueryRowContext(ctx, "SELECT COALESCE(ontap_volume,''), COALESCE(ontap_lun,'') FROM ocp_pvs WHERE name = ?", pv).Scan(&vol, &l); err != nil ||
			vol != "trident_lun_pool_k8s_XYZ" || !strings.HasPrefix(l, "trident_pvc_eco") {
			t.Errorf("%s: ontap_volume %q ontap_lun %q %v, want the pool FlexVol and the LUN name", pv, vol, l, err)
		}
	}
	// A Failed PV still holds its LUN: it counts as unbound, and its backend is ONTAP.
	rows, _, err := s.ListPVs(ctx, PVFilter{Health: "unbound"}, Page{Limit: 5, Sort: "pv"})
	if err != nil || len(rows) != 1 || rows[0].PV != "pv-eco" || rows[0].Backend != "ontap" {
		t.Errorf("unbound PVs %+v %v, want pv-eco on ontap", rows, err)
	}
}

// TestTridentEconomyUsesIndexes: the economy link looks ONTAP LUNs up by name
// and by volume once per Trident PV. Scanning all ONTAP LUNs per PV took 16 s
// of a 59 s build at twice the site (5,000 Trident PVs x 48,000 LUNs).
func TestTridentEconomyUsesIndexes(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query("EXPLAIN QUERY PLAN " + tridentEconomySQL)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	for _, want := range []string{"ontap_luns_name", "ontap_luns_volume"} {
		if !slices.ContainsFunc(plan, func(d string) bool { return strings.Contains(d, want) }) {
			t.Errorf("plan %q: want index %s", plan, want)
		}
	}
	for _, d := range plan {
		if strings.HasPrefix(d, "SCAN n") || strings.HasPrefix(d, "SCAN m") {
			t.Errorf("plan %q scans ontap_luns", plan)
		}
	}
}
