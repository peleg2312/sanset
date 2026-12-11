package topology

import (
	"context"
	"path/filepath"
	"slices"
	"sort"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// TestZoneMask: per host, array and fabric, the masked ports against the
// zoned ports (masked_not_zoned, masked_one_fabric, zoned_not_masked).
func TestZoneMask(t *testing.T) {
	const (
		arr = "000120000009"
		a1  = "20:00:00:25:b5:0a:00:01" // esx1, fabric A
		b1  = "20:00:00:25:b5:0b:00:01" // esx1, fabric B
		tA1 = "50:00:09:73:00:00:90:00" // FA-1D:4
		tA2 = "50:00:09:73:00:00:91:00" // FA-2D:4
		tB1 = "50:00:09:73:00:00:90:01" // FA-1D:5
		tB2 = "50:00:09:73:00:00:91:01" // FA-2D:5
		tX  = "50:00:09:73:00:00:92:00" // FA-3D:4, fabric A, zoned to nobody
		nA1 = "20:01:00:a0:98:5a:00:01" // NetApp LIF on node n1, fabric A
		nB1 = "20:01:00:a0:98:5a:10:01" // node n1, fabric B
		nA3 = "20:01:00:a0:98:5a:00:03" // node n3, fabric A
		nB3 = "20:01:00:a0:98:5a:10:03" // node n3, fabric B
	)
	pg := func(id string, ports ...string) unisphere.PortGroup { return unisphere.PortGroup{ID: id, Ports: ports} }
	allPG := pg("PG_ALL", "FA-1D:4", "FA-2D:4", "FA-1D:5", "FA-2D:5")
	igBoth := unisphere.InitiatorGroup{ID: "IG_esx1", WWPNs: []string{a1, b1}}
	view := func(pgID, ig string) []unisphere.MaskingView {
		return []unisphere.MaskingView{{ID: "MV_esx1", SG: "SG1", PG: pgID, IG: ig}}
	}
	naMap := func(nodes ...string) []ontap.LunMap {
		return []ontap.LunMap{{Cluster: "na1", SVM: "s1", Volume: "v1", LUN: "l1", Igroup: "ig_esx1", Nodes: nodes}}
	}
	type want map[string][]string
	for _, tc := range []struct {
		name     string
		mask     *unisphere.Masking
		igProto  string // "" = no NetApp
		naMaps   []ontap.LunMap
		bUnread  bool // fabric B zones not read
		expected want
	}{
		{"zoned and masked alike", &unisphere.Masking{Views: view("PG_ALL", "IG_esx1"), PortGroups: []unisphere.PortGroup{allPG},
			Initiators: []unisphere.InitiatorGroup{igBoth}}, "", nil, false, want{}},
		{"masked through a port group no zone reaches", &unisphere.Masking{Views: view("PG_X", "IG_esx1"), PortGroups: []unisphere.PortGroup{pg("PG_X", "FA-3D:4")},
			Initiators: []unisphere.InitiatorGroup{igBoth}}, "", nil, false,
			want{"masked_not_zoned": {"vc-x/esx1 " + arr}}},
		{"same, fabric B zones not read: not judged", &unisphere.Masking{Views: view("PG_X", "IG_esx1"), PortGroups: []unisphere.PortGroup{pg("PG_X", "FA-3D:4")},
			Initiators: []unisphere.InitiatorGroup{igBoth}}, "", nil, true, want{}},
		{"port group on fabric A only", &unisphere.Masking{Views: view("PG_A", "IG_esx1"), PortGroups: []unisphere.PortGroup{pg("PG_A", "FA-1D:4", "FA-2D:4")},
			Initiators: []unisphere.InitiatorGroup{igBoth}}, "", nil, false,
			want{"masked_one_fabric": {"vc-x/esx1 " + arr + " fabric B"}}},
		{"one fabric, other fabric unread", &unisphere.Masking{Views: view("PG_A", "IG_esx1"), PortGroups: []unisphere.PortGroup{pg("PG_A", "FA-1D:4", "FA-2D:4")},
			Initiators: []unisphere.InitiatorGroup{igBoth}}, "", nil, true, want{}},
		{"leftover zones: masked to another host only", &unisphere.Masking{Views: view("PG_ALL", "IG_other"), PortGroups: []unisphere.PortGroup{allPG},
			Initiators: []unisphere.InitiatorGroup{{ID: "IG_other", WWPNs: []string{"20:00:00:25:b5:0a:00:99"}}}}, "", nil, false,
			want{"zoned_not_masked": {"vc-x/esx1 " + arr + " fabric A", "vc-x/esx1 " + arr + " fabric B"}}},
		{"fabric B HBA missing from the initiator group", &unisphere.Masking{Views: view("PG_ALL", "IG_a"), PortGroups: []unisphere.PortGroup{allPG},
			Initiators: []unisphere.InitiatorGroup{{ID: "IG_a", WWPNs: []string{a1}}}}, "", nil, false,
			want{"zoned_not_masked": {"vc-x/esx1 " + arr + " fabric B"}}},
		{"Ethernet port group (NVMe/TCP): not FC masking", &unisphere.Masking{Views: view("PG_TCP", "IG_esx1"), PortGroups: []unisphere.PortGroup{pg("PG_TCP", "SE-1E:0")},
			Initiators: []unisphere.InitiatorGroup{igBoth}}, "", nil, false,
			want{"zoned_not_masked": {"vc-x/esx1 " + arr + " fabric A", "vc-x/esx1 " + arr + " fabric B"}}},
		{"NetApp LUN on the zoned LIFs' nodes", nil, "fcp", naMap("n1", "n2"), false, want{}},
		{"NetApp LUN reported on other nodes (SLM)", nil, "fcp", naMap("n3", "n4"), false,
			want{"masked_not_zoned": {"vc-x/esx1 na1"}}},
		{"NetApp iSCSI igroup: not FC", nil, "iscsi", naMap("n1", "n2"), false,
			want{"zoned_not_masked": {"vc-x/esx1 na1 fabric A", "vc-x/esx1 na1 fabric B"}}},
		{"NetApp, no LUN map read: not judged", nil, "fcp", nil, false, want{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex := []*kuparashit.Export{{VC: "vc-x",
				ESX: map[string]kuparashit.Host{"esx1": {PWWNs: []string{a1, b1}, Cluster: "CL1"}}}}
			login := func(port, w string) mds.Login { return mds.Login{Port: port, VSAN: 10, WWPN: w} }
			zone := func(name string, m ...string) mds.Zone { return mds.Zone{VSAN: 10, Name: name, Members: m} }
			zA := []mds.Zone{zone("z1a", a1, tA1, tA2)}
			zB := []mds.Zone{zone("z1b", b1, tB1, tB2)}
			in := Inputs{}
			if tc.igProto != "" {
				zA = []mds.Zone{zone("z1a_na", a1, nA1)} // smart zone: HBA + LIF
				zB = []mds.Zone{zone("z1b_na", b1, nB1)}
				in.ONTAP = &ontap.Inventory{
					LIFs: []ontap.LIF{{Cluster: "na1", SVM: "s1", Name: "lif_a1", WWPN: nA1, HomeNode: "n1"}, {Cluster: "na1", SVM: "s1", Name: "lif_b1", WWPN: nB1, HomeNode: "n1"},
						{Cluster: "na1", SVM: "s1", Name: "lif_a3", WWPN: nA3, HomeNode: "n3"}, {Cluster: "na1", SVM: "s1", Name: "lif_b3", WWPN: nB3, HomeNode: "n3"}},
					Igroups: []ontap.Igroup{{Cluster: "na1", SVM: "s1", Name: "ig_esx1", Protocol: tc.igProto, Initiators: []string{a1, b1}}},
					LunMaps: tc.naMaps,
				}
			}
			in.Fabric = []*mds.Inventory{
				{Switch: "mds-a1", Fabric: "A", ZonesRead: true, Zones: zA,
					Logins: []mds.Login{login("fc1/1", a1), login("fc9/1", tA1), login("fc9/2", tA2), login("fc9/3", tX), login("fc9/4", nA1), login("fc9/5", nA3)}},
				{Switch: "mds-b1", Fabric: "B", ZonesRead: !tc.bUnread, Zones: zB,
					Logins: []mds.Login{login("fc1/1", b1), login("fc9/1", tB1), login("fc9/2", tB2), login("fc9/4", nB1), login("fc9/5", nB3)}},
			}
			if tc.mask != nil {
				in.PowerMax = []*unisphere.Inventory{{Source: "u4p", Arrays: []unisphere.ArrayInventory{{Array: arr,
					Volumes: []unisphere.Volume{{ID: "00001", NAA: "naa.60000970000120000009533030303031", SGs: []string{"SG1"}}},
					Ports: []unisphere.Port{{ID: "FA-1D:4", WWPN: tA1}, {ID: "FA-2D:4", WWPN: tA2}, {ID: "FA-1D:5", WWPN: tB1},
						{ID: "FA-2D:5", WWPN: tB2}, {ID: "FA-3D:4", WWPN: tX}},
					Masking: tc.mask}}}}
			}
			path := filepath.Join(t.TempDir(), "topology.db")
			ctx := context.Background()
			if _, err := Build(ctx, path, ex, in); err != nil {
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
			for _, r := range res {
				if r.ID == "masked_not_zoned" && !r.Ran && (tc.mask != nil || tc.naMaps != nil) {
					t.Fatalf("masked_not_zoned did not run: %s", r.Note)
				}
			}
			got := want{}
			for _, id := range []string{"masked_not_zoned", "masked_one_fabric", "zoned_not_masked"} {
				fs, err := s.Findings(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				for _, f := range fs {
					got[id] = append(got[id], f.Object)
					if f.Detail == "" || !slices.Contains(f.Refs, "host:vc-x/esx1") {
						t.Errorf("%s %s: detail %q refs %v", id, f.Object, f.Detail, f.Refs)
					}
					t.Logf("%s %s: %s", id, f.Object, f.Detail)
				}
				sort.Strings(got[id])
			}
			for id := range tc.expected {
				if !slices.Equal(got[id], tc.expected[id]) {
					t.Errorf("%s: %v, want %v", id, got[id], tc.expected[id])
				}
			}
			for id := range got {
				if _, ok := tc.expected[id]; !ok {
					t.Errorf("%s: unexpected %v", id, got[id])
				}
			}
		})
	}
}
