package topology

import (
	"context"
	"encoding/hex"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

const (
	nvPMArray = "000120000005"
	nvPMNQN   = "nqn.1988-11.com.dell:powermax:00:" + nvPMArray
	nvNANQN   = "nqn.1992-08.com.netapp:sn.89bb1a28a89a11ed8a88d039ea263f93:subsystem.ss_esx"
	nvNAUUID  = "f4f14337-c3ad-4a63-9edf-0e21de8b88bf"
	nvNADev   = "uuid.f4f14337c3ad4a639edf0e21de8b88bf" // ESXi 8 lists the ONTAP namespace by its UUID
	nvNALIF2  = "20:02:00:a0:98:5a:00:40"               // ntap-11's LIF on node 02
)

// nvPMDev is the ESXi id of PowerMax device dev as the guessed NGUID layout
// builds it ("0302" + ASCII "S"+id + "0000" + "9760" + serial digits).
func nvPMDev(dev string) string {
	return "eui.0302" + hex.EncodeToString([]byte("S"+dev)) + "00009760" + nvPMArray[4:]
}

// nvmeEstate: esx-a1 (two FC HBAs) reaches PowerMax 000120000005 over
// NVMe/TCP (two controllers) and ONTAP ntap-11 over NVMe/FC on its first
// HBA (one LIF per node: AO and ANO); esx-t1 has no HBA at all and reaches
// the PowerMax namespace over TCP. VMs: nv01 (esx-a1, datastore on PowerMax
// NVMe), na01 (esx-a1, RDM on the ONTAP namespace), tcp01 (esx-t1).
func nvmeEstate(t *testing.T) (*Snapshot, Stats) {
	t.Helper()
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	pmA, pmB := nvPMDev("00A01"), nvPMDev("00A02")
	pmNS := func(ana string) []kuparashit.NVMeNS {
		return []kuparashit.NVMeNS{{Device: pmA, NSID: 1, ANA: ana}, {Device: pmB, NSID: 2, ANA: ana}}
	}
	for _, e := range ex {
		if e.VC != "vc-a" {
			continue
		}
		h := e.ESX["esx-a1"]
		h.NVMe = []kuparashit.NVMeCtrl{
			{Adapter: "vmhba65", Transport: "tcp", SubNQN: nvPMNQN, Number: 259, Address: "10.0.5.21:4420", Namespaces: pmNS(kuparashit.ANAOptimized)},
			{Adapter: "vmhba65", Transport: "tcp", SubNQN: nvPMNQN, Number: 260, Address: "10.0.6.21:4420", Namespaces: pmNS(kuparashit.ANAOptimized)},
			{Adapter: "vmhba66", Transport: "fc", SubNQN: nvNANQN, Number: 261, Address: naLIF, HostWWPN: esxHBA,
				Namespaces: []kuparashit.NVMeNS{{Device: nvNADev, NSID: 1, ANA: kuparashit.ANAOptimized}}},
			{Adapter: "vmhba66", Transport: "fc", SubNQN: nvNANQN, Number: 262, Address: nvNALIF2, HostWWPN: esxHBA,
				Namespaces: []kuparashit.NVMeNS{{Device: nvNADev, NSID: 1, ANA: kuparashit.ANANonOptimized}}},
		}
		h.LUNs = append(h.LUNs, pmA, pmB, nvNADev)
		e.ESX["esx-a1"] = h
		e.ESX["esx-t1"] = kuparashit.Host{Cluster: "CL-NV", VC: "vc-a", LUNs: []string{pmA},
			NVMe: []kuparashit.NVMeCtrl{{Adapter: "vmhba64", Transport: "tcp", SubNQN: nvPMNQN, Number: 1, Address: "10.0.5.21:4420", Namespaces: pmNS(kuparashit.ANAOptimized)[:1]}}}
		e.DS["DS-NV"] = kuparashit.Datastore{NAA: pmA, Cluster: "DSC-NV"}
		e.VMs["nv01"] = kuparashit.VM{Hostname: "esx-a1", Datastore: "DS-NV"}
		e.VMs["na01"] = kuparashit.VM{Hostname: "esx-a1", Datastore: "DS-01", NAAs: []string{nvNADev}}
		e.VMs["tcp01"] = kuparashit.VM{Hostname: "esx-t1", Datastore: "DS-NV"}
	}
	nguid := strings.TrimPrefix(pmA, "eui.")
	pm := &unisphere.Inventory{Source: "u4p-5", Arrays: []unisphere.ArrayInventory{{Array: nvPMArray,
		Volumes: []unisphere.Volume{
			{ID: "00A01", NAA: "naa.60000970000120000005533030413031", NGUID: nguid, SizeBytes: 1 << 40, SGs: []string{"SG_NV"}},
			{ID: "00A02", NAA: "naa.60000970000120000005533030413032", SizeBytes: 1 << 40, SGs: []string{"SG_NV"}}, // no NGUID: found by id and serial
		}}}}
	inv := &ontap.Inventory{
		Volumes:    []ontap.Volume{{Cluster: "ntap-11", SVM: "svm_san1", Name: "vol_nv", Node: "ntap-11-01"}},
		Namespaces: []ontap.Namespace{{Cluster: "ntap-11", SVM: "svm_san1", Volume: "vol_nv", Name: "ns_esx", Node: "ntap-11-01", UUID: nvNAUUID, NSID: "1", Subsystem: "ss_esx", SizeBytes: 1 << 40}},
		LIFs: []ontap.LIF{{Cluster: "ntap-11", SVM: "svm_san1", Name: "lif_fc_1a", WWPN: naLIF, HomeNode: "ntap-11-01", HomePort: "0e", State: "up"},
			{Cluster: "ntap-11", SVM: "svm_san1", Name: "lif_fc_2a", WWPN: nvNALIF2, HomeNode: "ntap-11-02", HomePort: "0e", State: "up"}},
	}
	fab := []*mds.Inventory{{Switch: "mds-a01", Fabric: "A", ZonesRead: true,
		Ports:  []mds.Port{{Name: "fc11/45", VSAN: 10, State: "up"}, {Name: "fc1/2", VSAN: 10, State: "up"}, {Name: "fc1/5", VSAN: 10, State: "up"}},
		Logins: []mds.Login{{Port: "fc11/45", VSAN: 10, WWPN: esxHBA}, {Port: "fc1/2", VSAN: 10, WWPN: naLIF}, {Port: "fc1/5", VSAN: 10, WWPN: nvNALIF2}},
		Zones:  []mds.Zone{{VSAN: 10, Name: "z_esx_a1_na", Members: []string{esxHBA, naLIF, nvNALIF2}}}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	st, err := Build(context.Background(), path, ex, Inputs{ONTAP: inv, PowerMax: []*unisphere.Inventory{pm}, Fabric: fab})
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, st
}

func TestNVMePathsBuild(t *testing.T) {
	s, st := nvmeEstate(t)
	ctx := context.Background()
	if st.NVMeCtrls != 5 || st.NVMePaths != 7 || st.PowerMaxNVMe != 2 || st.ONTAPNSLinked != 1 {
		t.Errorf("stats ctrls %d paths %d pmax %d ontap %d", st.NVMeCtrls, st.NVMePaths, st.PowerMaxNVMe, st.ONTAPNSLinked)
	}
	is, _, err := s.IssuesOf(ctx, 10, "nvme_powermax")
	if err != nil || len(is) != 1 || !strings.Contains(is[0].Detail, "by nguid 1, by device id and serial 1") {
		t.Errorf("issue %+v %v", is, err)
	}

	// NVMe/TCP to PowerMax: one lane with no HBA, the TCP controllers on it.
	rows, err := s.VMPath(ctx, "vc-a", "nv01")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("nv01 rows %+v", rows)
	}
	r := rows[0]
	if r.WWPN != "" || r.Platform != "powermax" || r.Array != nvPMArray || r.Device != "00A01" || r.Transport != TransportIP ||
		!strings.Contains(r.TransportWhy, "NVMe/TCP") || len(r.NVMe) != 2 || r.NVMe[0].Address != "10.0.5.21:4420" ||
		r.NVMe[0].Vendor != "powermax" || r.NVMe[0].Subsystem != nvPMArray || r.NVMe[0].ANA != kuparashit.ANAOptimized {
		t.Errorf("nv01 row %+v nvme %+v", r, r.NVMe)
	}
	// A host with no HBA still has the lane.
	rows, err = s.VMPath(ctx, "vc-a", "tcp01")
	if err != nil || len(rows) != 1 || !rows[0].HostSeesLUN || len(rows[0].NVMe) != 1 || rows[0].Transport != TransportIP {
		t.Errorf("tcp01 %+v %v", rows, err)
	}

	// NVMe/FC to ONTAP (uuid. id): the HBA the controllers name only, FC,
	// with ANA on the two LIFs (beats node ownership).
	rows, err = s.VMPath(ctx, "vc-a", "na01")
	if err != nil {
		t.Fatal(err)
	}
	var na []PathRow
	for _, r := range rows {
		if r.NAA == nvNADev {
			na = append(na, r)
		}
	}
	if len(na) != 1 || na[0].WWPN != esxHBA || na[0].Transport != TransportFC || na[0].NetApp == nil || !na[0].NetApp.NVMe || len(na[0].NVMe) != 2 {
		t.Fatalf("na01 rows %+v", na)
	}
	alua := map[string]string{}
	for _, g := range na[0].Targets {
		alua[g.WWPN] = g.ALUA
	}
	if alua[naLIF] != ALUAOptimized || alua[nvNALIF2] != ALUANonOptimized {
		t.Errorf("targets %+v", na[0].Targets)
	}

	// The LUN page's host rows: the TCP-only host as one IP row.
	hrows, hosts, err := s.HostLUNPaths(ctx, nvPMDev("00A01"), nil, 10)
	if err != nil || hosts != 2 {
		t.Fatalf("host rows %d %v", hosts, err)
	}
	for _, r := range hrows {
		if r.WWPN != "" || len(r.NVMe) == 0 {
			t.Errorf("host row %+v", r)
		}
	}

	// Fabric A down: the TCP VMs keep their storage, and are not "not known".
	im, err := s.Impact(ctx, "switch", "mds-a01")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range append(im.LoseAccess, im.LoseRedundancy...) {
		if v.Name == "nv01" || v.Name == "tcp01" {
			t.Errorf("%s hit by a switch down: %+v", v.Name, im)
		}
	}
	var hbaUnknown int // one fabric read: HBA lanes logged in nowhere are "not known"; tcp01 (no HBA, NVMe/TCP) is not one of them
	if err := s.db.QueryRow("SELECT count(*) FROM vm_paths p WHERE p.wwpn != '' AND NOT EXISTS (SELECT 1 FROM wwpn_hop h WHERE h.wwpn = p.wwpn)").Scan(&hbaUnknown); err != nil || im.Unknown != hbaUnknown {
		t.Errorf("unknown %d (%s), want %d", im.Unknown, im.UnknownWhy, hbaUnknown)
	}
	// The host down takes the TCP VM with it.
	im, err = s.Impact(ctx, "host", "vc-a/esx-t1")
	if err != nil || len(im.LoseAccess) != 1 || im.LoseAccess[0].Name != "tcp01" {
		t.Errorf("host down %+v %v", im, err)
	}

	// Subsystems, rows by filter, search by NQN and the LUN list text.
	subs, err := s.NVMeSubsystems(ctx, "")
	if err != nil || len(subs) != 2 {
		t.Fatalf("subsystems %+v %v", subs, err)
	}
	for _, x := range subs {
		switch x.NQN {
		case nvPMNQN:
			if x.Vendor != "powermax" || x.Array != nvPMArray || x.Hosts != 2 || x.Namespaces != 2 || x.Paths != 5 || !slices.Equal(x.Transports, []string{"tcp"}) {
				t.Errorf("pmax subsystem %+v", x)
			}
		case nvNANQN:
			if x.Vendor != "netapp" || x.ID != "ss_esx" || x.Array != "ntap-11" || x.Optimized != 1 || x.NonOpt != 1 {
				t.Errorf("netapp subsystem %+v", x)
			}
		}
	}
	prs, total, err := s.NVMePaths(ctx, NVMeFilter{State: "problem"}, 10, 0)
	if err != nil || total != 1 || prs[0].ANA != kuparashit.ANANonOptimized || prs[0].Platform != "netapp" || prs[0].Address != nvNALIF2 {
		t.Errorf("problem rows %+v %d %v", prs, total, err)
	}
	prs, total, err = s.NVMePaths(ctx, NVMeFilter{VC: "vc-a", Host: "esx-t1"}, 10, 0)
	if err != nil || total != 1 || prs[0].Platform != "powermax" || prs[0].Array != nvPMArray {
		t.Errorf("host rows %+v %d %v", prs, total, err)
	}
	hits, err := s.Search(ctx, "ss_esx", 10)
	if err != nil || !slices.ContainsFunc(hits, func(h Hit) bool { return h.Kind == "nqn" && h.Name == nvNANQN }) {
		t.Errorf("search %+v %v", hits, err)
	}
	luns, _, err := s.ListLUNs(ctx, LUNFilter{Q: "powermax:00:" + nvPMArray}, Page{Limit: 10})
	if err != nil || len(luns) != 2 {
		t.Errorf("lun list %d %v", len(luns), err)
	}
}

func TestNQNTarget(t *testing.T) {
	for _, tc := range []struct{ nqn, vendor, id string }{
		{nvNANQN, "netapp", "ss_esx"},
		{nvPMNQN, "powermax", nvPMArray},
		{"nqn.1988-11.com.dell:PowerMax_8500:00:000120000005", "powermax", nvPMArray},
		{"nqn.1988-11.com.dell:powerflex:00:7b2f7c3a3fa1e00f", "powerflex", "7b2f7c3a3fa1e00f"},
		{"nqn.2014-08.org.nvmexpress:uuid:1234", "", ""},
	} {
		if v, id := NQNTarget(tc.nqn); v != tc.vendor || id != tc.id {
			t.Errorf("%s: %s %s", tc.nqn, v, id)
		}
	}
}

// TestPmaxNVMeFind: the device id and serial heuristic, with the device id
// as Unisphere spells it (leading zeros dropped, lower case).
func TestPmaxNVMeFind(t *testing.T) {
	ix := newPmaxNVMeIndex(map[string]int64{"eui.03025330303030370000976020000001": 1, "naa.60000970000120000001533030303037": 2})
	for _, c := range []struct{ serial, dev, want string }{
		{"000120000001", "00007", "eui.03025330303030370000976020000001"},
		{"000120000001", "7", "eui.03025330303030370000976020000001"},
		{"000120000001", "0x00007", "eui.03025330303030370000976020000001"},
		{"000120000002", "00007", ""},
		{"000120000001", "00008", ""},
	} {
		if got := ix.find(c.serial, c.dev); got != c.want {
			t.Errorf("find(%s, %s) = %q, want %q", c.serial, c.dev, got, c.want)
		}
	}
}
