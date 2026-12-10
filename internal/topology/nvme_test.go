package topology

import (
	"context"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/ontap"
)

const (
	nsUUID = "00112233-4455-6677-8899-aabbccddeeff"
	// ESXi shows the namespace as eui.<hex>: tried in each form ONTAP may build it.
	nsEUIPlain   = "eui.00112233445566778899aabbccddeeff"
	nsEUISwapped = "eui.33221100554477668899aabbccddeeff"
)

// A NetApp NVMe namespace is linked to the eui.* device ESXi lists, in
// whichever form ONTAP builds it from the UUID; it is NetApp (not "path
// type not known"), FC when its HBA is zoned to the cluster's LIFs, and the
// LIF's current node (not home) decides ALUA.
func TestNVMeNamespaceLink(t *testing.T) {
	for _, tc := range []struct {
		name, eui, form string
	}{{"plain uuid", nsEUIPlain, "uuid"}, {"byte-swapped uuid", nsEUISwapped, "uuid byte-swapped"},
		{"bare id (NormNAA writes naa.<hex>)", "naa." + strings.TrimPrefix(nsEUIPlain, "eui."), "uuid, bare id"}} {
		t.Run(tc.name, func(t *testing.T) {
			s := estateWithMod(t, func(ex []*kuparashit.Export, inv *ontap.Inventory) {
				for _, e := range ex {
					if v, ok := e.VMs["db01"]; ok {
						v.NAAs = append(v.NAAs, tc.eui)
						e.VMs["db01"] = v
						h := e.ESX[v.Hostname]
						h.LUNs = append(h.LUNs, tc.eui)
						e.ESX[v.Hostname] = h
					}
				}
				inv.Namespaces = []ontap.Namespace{{Cluster: "ntap-11", SVM: "svm_san1", Volume: "vol_esx_01", Name: "ns_db01", Node: "ntap-11-02", UUID: nsUUID, NSID: "1", SizeBytes: 1 << 40}}
				// The LIF is homed on node 01 but now sits on node 02, the namespace's owner.
				inv.LIFs[0].Node = "ntap-11-02"
			})
			ctx := context.Background()
			rows, err := s.VMPath(ctx, "vc-a", "db01")
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			for _, r := range rows {
				if r.NAA != tc.eui || r.WWPN != esxHBA {
					continue
				}
				n++
				if r.Platform != "netapp" || r.NetApp == nil || !r.NetApp.NVMe || r.NetApp.LUN != "ns_db01" || r.NetApp.Node != "ntap-11-02" {
					t.Errorf("row %+v %+v", r, r.NetApp)
				}
				if r.Transport != TransportFC || strings.Contains(r.TransportWhy, "not known") {
					t.Errorf("transport %q (%s)", r.Transport, r.TransportWhy)
				}
				if len(r.Targets) != 1 || r.Targets[0].ALUA != ALUAOptimized || r.Targets[0].HomeNode != "ntap-11-01" || r.Targets[0].Node != "ntap-11-02" {
					t.Errorf("targets %+v", r.Targets)
				}
			}
			if n == 0 {
				t.Fatal("no namespace row")
			}
			var form string
			if err := s.db.QueryRow("SELECT form FROM ontap_namespaces").Scan(&form); err != nil || form != tc.form {
				t.Errorf("form %q, %v", form, err)
			}
			d, err := s.lun(ctx, tc.eui)
			if err != nil || d.NetApp == nil || !d.NetApp.NVMe {
				t.Errorf("device %+v, %v", d, err)
			}
			is, _, err := s.IssuesOf(ctx, 100, "nvme_namespaces")
			if err != nil || len(is) != 1 || !strings.Contains(is[0].Detail, "1 linked") || !strings.Contains(is[0].Detail, tc.form+" 1") {
				t.Errorf("issues %+v, %v", is, err)
			}
		})
	}
}

// A namespace no host lists keeps a row of its own; ESXi's eui.* device that
// no namespace claims stays "path type not known".
func TestNVMeNamespaceUnlinked(t *testing.T) {
	s := estateWithMod(t, func(ex []*kuparashit.Export, inv *ontap.Inventory) {
		inv.Namespaces = []ontap.Namespace{{Cluster: "ntap-11", SVM: "svm_san1", Volume: "vol_esx_01", Name: "ns_lonely", UUID: nsUUID}}
	})
	var kind string
	if err := s.db.QueryRow("SELECT l.kind FROM luns l JOIN ontap_luns o ON o.lun_id = l.id WHERE o.name = 'ns_lonely'").Scan(&kind); err != nil || kind != KindNoNAA {
		t.Errorf("kind %q, %v", kind, err)
	}
}

// transportOf for a namespace: FC when the HBA is zoned to the cluster's
// LIFs, NVMe/TCP when zones are read and none is, not known when only other
// arrays' ports are zoned; no WWPN is NVMe/TCP.
func TestNVMeTransport(t *testing.T) {
	na := &NALUN{Cluster: "c", NVMe: true}
	for _, tc := range []struct {
		name string
		r    PathRow
		want string
	}{
		{"zoned to LIFs", PathRow{Platform: "netapp", NetApp: na, WWPN: "w", Targets: []Target{{WWPN: "t"}}}, TransportFC},
		{"zones read, no LIF", PathRow{Platform: "netapp", NetApp: na, WWPN: "w", ZonesRead: true}, TransportIP},
		{"zones not read", PathRow{Platform: "netapp", NetApp: na, WWPN: "w"}, TransportFC},
		{"no HBA", PathRow{Platform: "netapp", NetApp: na}, TransportIP},
		{"other arrays only", PathRow{Platform: "netapp", NetApp: na, WWPN: "w", otherZoned: true}, TransportUnknown},
	} {
		if got, _ := transportOf(&tc.r, igroupView{}); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

// ALUA: the LIF's current node decides, home only when current is not known.
func TestALUACurrentNode(t *testing.T) {
	for _, tc := range []struct {
		name       string
		lun        string
		home, node string
		want       string
	}{
		{"home is the LUN's node", "n1", "n1", "", ALUAOptimized},
		{"failed over away", "n1", "n1", "n2", ALUANonOptimized},
		{"homed elsewhere, now here", "n1", "n2", "n1", ALUAOptimized},
		{"no node at all", "n1", "", "", ALUAUnknown},
		{"LUN node unknown", "", "n1", "n1", ALUAUnknown},
	} {
		r := PathRow{Platform: "netapp", NetApp: &NALUN{Node: tc.lun}, Targets: []Target{{HomeNode: tc.home, Node: tc.node}}}
		markALUA(&r)
		if got := r.Targets[0].ALUA; got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}
