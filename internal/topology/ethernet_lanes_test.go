package topology

import (
	"context"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// ethEstate: esx1 has an FC HBA on each fabric (zoned to PowerMax and NetApp
// ports) and runs vm-pm (PowerMax device) and vm-na (NetApp LUN). mask and
// igs say how the arrays serve them.
func ethEstate(t *testing.T, mask *unisphere.Masking, igs []ontap.Igroup) *Snapshot {
	t.Helper()
	const (
		arr   = "000120000001"
		pmDev = "naa.60000970000120000001533030303031"
		naDev = "naa.600a098038303053453f463045727a41"
		h1a   = "20:00:00:25:b5:0a:00:01"
		h1b   = "20:00:00:25:b5:0b:00:01"
		tA1   = "50:00:09:73:00:00:00:00"
		tB1   = "50:00:09:73:00:00:00:01"
		nA    = "20:01:00:a0:98:5a:00:40"
		nB    = "20:01:00:a0:98:5a:10:40"
	)
	ex := []*kuparashit.Export{{VC: "vc-x",
		ESX: map[string]kuparashit.Host{"esx1": {PWWNs: []string{h1a, h1b}, LUNs: []string{pmDev, naDev}, Cluster: "CL1"}},
		DS:  map[string]kuparashit.Datastore{"ds-pm": {NAA: pmDev}, "ds-na": {NAA: naDev}},
		VMs: map[string]kuparashit.VM{"vm-pm": {Hostname: "esx1", Datastore: "ds-pm"}, "vm-na": {Hostname: "esx1", Datastore: "ds-na"}}}}
	login := func(port, w string) mds.Login { return mds.Login{Port: port, VSAN: 10, WWPN: w} }
	zone := func(name string, m ...string) mds.Zone { return mds.Zone{VSAN: 10, Name: name, Members: m} }
	zA := []mds.Zone{zone("z1a", h1a, tA1), zone("z1a_na", h1a, nA)}
	zB := []mds.Zone{zone("z1b", h1b, tB1), zone("z1b_na", h1b, nB)}
	fab := []*mds.Inventory{
		{Switch: "mds-a1", Fabric: "A", ZonesRead: true, Zones: zA, Logins: []mds.Login{login("fc9/1", tA1), login("fc9/3", nA), login("fc1/1", h1a)}},
		{Switch: "mds-b1", Fabric: "B", ZonesRead: true, Zones: zB, Logins: []mds.Login{login("fc9/1", tB1), login("fc9/3", nB), login("fc1/1", h1b)}},
	}
	pm := &unisphere.Inventory{Source: "u4p", Arrays: []unisphere.ArrayInventory{{Array: arr,
		Volumes: []unisphere.Volume{{ID: "00001", NAA: pmDev, SGs: []string{"SG1"}}},
		Ports:   []unisphere.Port{{ID: "FA-1D:4", WWPN: tA1}, {ID: "FA-1D:5", WWPN: tB1}},
		Masking: mask}}}
	in := Inputs{Fabric: fab, PowerMax: []*unisphere.Inventory{pm}}
	if igs != nil {
		in.ONTAP = &ontap.Inventory{Collected: time.Now(), Igroups: igs,
			LUNs: []ontap.LUN{{Cluster: "c1", SVM: "svm1", Volume: "v1", Name: "l1", SerialHex: "38303053453f463045727a41"}},
			LIFs: []ontap.LIF{{Cluster: "c1", SVM: "svm1", Name: "lif1", WWPN: nA}, {Cluster: "c1", SVM: "svm1", Name: "lif2", WWPN: nB}}}
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, in); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func fcMask(pgs ...PGSpec) *unisphere.Masking {
	m := &unisphere.Masking{}
	for i, p := range pgs {
		m.PortGroups = append(m.PortGroups, unisphere.PortGroup{ID: p.pg, Ports: p.ports})
		m.Views = append(m.Views, unisphere.MaskingView{ID: "MV" + p.pg, SG: "SG1", PG: p.pg, IG: p.ig})
		if p.ig != "" && len(p.wwpns) > 0 {
			m.Initiators = append(m.Initiators, unisphere.InitiatorGroup{ID: p.ig, WWPNs: p.wwpns})
		}
		_ = i
	}
	return m
}

type PGSpec struct {
	pg, ig string
	ports  []string
	wwpns  []string
}

// A device whose only masking views use Ethernet ports (SE directors) is
// iSCSI or NVMe/TCP, whatever FC HBAs its host has: no HBA, no fabric lane,
// and switch impact does not count it. Mixed views, an FC view for this HBA,
// an OR port the array lists (FC) and unread masking stay FC.
func TestPowerMaxEthernetLanes(t *testing.T) {
	h1a, h1b := "20000025b50a0001", "20000025b50b0001"
	fa := []string{"FA-1D:4", "FA-1D:5"}
	se := []string{"SE-1G:0", "SE-1G:1"}
	for _, tc := range []struct {
		name string
		mask *unisphere.Masking
		eth  bool
	}{
		{"iscsi only", fcMask(PGSpec{pg: "PG_I", ig: "IG_I", ports: se}), true},
		{"nvme/tcp ports on an OR director with no WWPN", fcMask(PGSpec{pg: "PG_I", ports: []string{"OR-1C:8"}}), true},
		{"fc only", fcMask(PGSpec{pg: "PG_F", ports: fa}), false},
		{"mixed port group", fcMask(PGSpec{pg: "PG_M", ports: []string{"FA-1D:4", "SE-1G:0"}}), false},
		{"iscsi view and an FC view of this host", fcMask(PGSpec{pg: "PG_I", ig: "IG_I", ports: se}, PGSpec{pg: "PG_F", ig: "IG_F", ports: fa, wwpns: []string{h1a, h1b}}), false},
		{"iscsi view and an FC view of another host", fcMask(PGSpec{pg: "PG_I", ig: "IG_I", ports: se}, PGSpec{pg: "PG_F", ig: "IG_F", ports: fa, wwpns: []string{"20000025b5ff0001"}}), true},
		{"masking not read", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := ethEstate(t, tc.mask, nil)
			ctx := context.Background()
			rows, err := s.VMPath(ctx, "vc-x", "vm-pm")
			if err != nil || len(rows) == 0 {
				t.Fatalf("%v %v", rows, err)
			}
			for _, r := range rows {
				if tc.eth && (r.Transport != TransportIP || r.WWPN != "" || len(r.Targets) != 0) {
					t.Errorf("want an Ethernet row, got %+v", r)
				}
				if !tc.eth && (r.Transport != TransportFC || r.WWPN == "") {
					t.Errorf("want FC rows, got %+v", r)
				}
			}
			if tc.eth && len(rows) != 1 {
				t.Errorf("Ethernet rows are folded to one, got %d", len(rows))
			}
			im, err := s.ImpactMany(ctx, []Element{{"switch", "mds-a1"}})
			if err != nil {
				t.Fatal(err)
			}
			var hit []string
			for _, v := range append(append([]ImpactVM{}, im.LoseAccess...), im.LoseRedundancy...) {
				hit = append(hit, v.Name)
			}
			sort.Strings(hit)
			if has := sliceHas(hit, "vm-pm"); has == tc.eth {
				t.Errorf("switch impact lists %v, Ethernet=%v", hit, tc.eth)
			}
			// The host going down still takes the VM.
			im, err = s.ImpactMany(ctx, []Element{{"host", "vc-x/esx1"}})
			if err != nil || !impactHas(im, "vm-pm") {
				t.Errorf("host impact lost vm-pm: %v %v", im, err)
			}
		})
	}
}

func sliceHas(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func impactHas(im *Impact, vm string) bool {
	for _, v := range append(append([]ImpactVM{}, im.LoseAccess...), im.LoseRedundancy...) {
		if v.Name == vm {
			return true
		}
	}
	return false
}

// A NetApp LUN whose host HBAs are in no FC igroup of its SVM (iSCSI or
// NVMe/TCP igroups only) is not on the fabric; an FC igroup, a mixed one or
// no igroup data at all keep it FC.
func TestNetAppEthernetLanes(t *testing.T) {
	h1a, h1b := "20:00:00:25:b5:0a:00:01", "20:00:00:25:b5:0b:00:01"
	for _, tc := range []struct {
		name string
		igs  []ontap.Igroup
		eth  bool
	}{
		{"iscsi igroup", []ontap.Igroup{{Cluster: "c1", SVM: "svm1", Name: "i", Protocol: "iscsi", Initiators: []string{"iqn.1998-01.com.vmware:esx1"}}}, true},
		{"fc igroup", []ontap.Igroup{{Cluster: "c1", SVM: "svm1", Name: "f", Protocol: "fcp", Initiators: []string{h1a, h1b}}}, false},
		{"mixed igroup", []ontap.Igroup{{Cluster: "c1", SVM: "svm1", Name: "m", Protocol: "mixed", Initiators: []string{h1a, h1b}}}, false},
		{"fc on one fabric only", []ontap.Igroup{{Cluster: "c1", SVM: "svm1", Name: "f", Protocol: "fcp", Initiators: []string{h1a}}}, false},
		{"igroup with no protocol label", []ontap.Igroup{{Cluster: "c1", SVM: "svm1", Name: "f", Initiators: []string{h1a, h1b}}}, false},
		{"nvme igroup", []ontap.Igroup{{Cluster: "c1", SVM: "svm1", Name: "n", Protocol: "NVMe", Initiators: []string{h1a, h1b}}}, true},
		{"igroups of another svm", []ontap.Igroup{{Cluster: "c1", SVM: "svm9", Name: "f", Protocol: "iscsi", Initiators: []string{"iqn.x"}}}, false},
		{"empty igroup list", []ontap.Igroup{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := ethEstate(t, nil, tc.igs)
			ctx := context.Background()
			rows, err := s.VMPath(ctx, "vc-x", "vm-na")
			if err != nil || len(rows) == 0 {
				t.Fatalf("%v %v", rows, err)
			}
			fc := 0
			for _, r := range rows {
				if r.Transport == TransportFC && r.WWPN != "" {
					fc++
				}
			}
			if tc.eth && (len(rows) != 1 || rows[0].Transport != TransportIP || rows[0].WWPN != "") {
				t.Errorf("want one Ethernet row, got %+v", rows)
			}
			if !tc.eth && fc == 0 {
				t.Errorf("want FC rows, got %+v", rows)
			}
			im, err := s.ImpactMany(ctx, []Element{{"switch", "mds-a1"}})
			if err != nil {
				t.Fatal(err)
			}
			if impactHas(im, "vm-na") == tc.eth {
				t.Errorf("switch impact vm-na listed=%v, Ethernet=%v", impactHas(im, "vm-na"), tc.eth)
			}
		})
	}
}
