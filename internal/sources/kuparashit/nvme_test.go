package kuparashit

import (
	"slices"
	"testing"
)

const (
	pmNQN  = "nqn.1988-11.com.dell:powermax:00:000120000005"
	naNQN  = "nqn.1992-08.com.netapp:sn.89bb1a28a89a11ed8a88d039ea263f93:subsystem.ss_esx"
	pmEUI  = "eui.0302533030313042000097600005a0b1"
	naUUID = "uuid.f4f14337c3ad4a639edf0e21de8b88bf"
)

func TestNVMeForms(t *testing.T) {
	for _, c := range []struct {
		name, host string
		want       []NVMeCtrl
	}{
		{name: "vCenter form: tcp, nsid, ana",
			host: `{"pwwns":[],"nvme":[{"adapter":"vmhba65","transport":"tcp","subnqn":"` + pmNQN + `","name":"` + pmNQN + `#vmhba65#10.10.5.21:4420","number":259,"address":"10.10.5.21:4420",
				"namespaces":[{"device":"` + pmEUI + `","nsid":12,"ana":"optimized"}]}]}`,
			want: []NVMeCtrl{{Adapter: "vmhba65", Transport: "tcp", SubNQN: pmNQN, Name: pmNQN + "#vmhba65#10.10.5.21:4420", Number: 259, Address: "10.10.5.21:4420",
				Namespaces: []NVMeNS{{Device: pmEUI, NSID: 12, ANA: ANAOptimized}}}}},
		{name: "esxcli name only, FC address, ANA as ESXi path config, other keys",
			host: `{"NVMe_Controllers":{"` + naNQN + `#vmhba66#nn-0x204b00a098xxxxxx:pn-0x2050d039ea263f93":{"Controller Number":"260","Host WWPN":"20:00:00:25:b5:0a:00:01",
				"Attached_Namespaces":[{"Device Name":"` + naUUID + `","Namespace ID":"1","Path Config":"{ANA_GRP_id=6,ANA_GRP_state=ANO,health=UP}"}]}}}`,
			want: []NVMeCtrl{{Adapter: "vmhba66", Transport: "fc", SubNQN: naNQN, Name: naNQN + "#vmhba66#nn-0x204b00a098xxxxxx:pn-0x2050d039ea263f93", Number: 260,
				Address: "20:50:d0:39:ea:26:3f:93", HostWWPN: "20:00:00:25:b5:0a:00:01", Namespaces: []NVMeNS{{Device: naUUID, NSID: 1, ANA: ANANonOptimized}}}}},
		{name: "namespaces as plain ids, ana on the controller",
			host: `{"nvme":[{"hba":"vmhba64","trtype":"TCP","nqn":"` + pmNQN + `","traddr":"10.10.6.21:4420","state":"active unoptimized","ns":["` + pmEUI + `"]}]}`,
			want: []NVMeCtrl{{Adapter: "vmhba64", Transport: "tcp", SubNQN: pmNQN, Number: -1, Address: "10.10.6.21:4420",
				Namespaces: []NVMeNS{{Device: pmEUI, NSID: -1, ANA: ANANonOptimized}}}}},
		{name: "no nvme", host: `{"luns":[]}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, err := Parse([]byte(`{"vc":"vc1","esx":{"h1":`+c.host+`},"vms":{},"ds":{}}`), "")
			if err != nil {
				t.Fatal(err)
			}
			h := e.ESX["h1"]
			if len(h.NVMe) != len(c.want) {
				t.Fatalf("got %+v", h.NVMe)
			}
			for i, w := range c.want {
				g := h.NVMe[i]
				if g.Adapter != w.Adapter || g.Transport != w.Transport || g.SubNQN != w.SubNQN || g.Name != w.Name || g.Number != w.Number ||
					g.Address != w.Address || g.HostWWPN != w.HostWWPN || !slices.Equal(g.Namespaces, w.Namespaces) {
					t.Errorf("ctrl %d:\n got %+v\nwant %+v", i, g, w)
				}
				for _, n := range w.Namespaces { // a namespace is a device the host sees
					if !slices.Contains(h.LUNs, n.Device) {
						t.Errorf("LUNs %v lack %s", h.LUNs, n.Device)
					}
				}
			}
		})
	}
}

func TestNormANA(t *testing.T) {
	for in, want := range map[string]string{"AO": ANAOptimized, "Optimized": ANAOptimized, "active": ANAOptimized, "ANO": ANANonOptimized,
		"active unoptimized": ANANonOptimized, "Non-Optimized": ANANonOptimized, "INACCESSIBLE": ANAInaccessible, "dead": ANAInaccessible,
		"PL": ANALost, "{ANA_GRP_id=6,ANA_GRP_state=AO,health=UP}": ANAOptimized, "": "", "weird": ""} {
		if got := NormANA(in); got != want {
			t.Errorf("NormANA(%q) = %q, want %q", in, got, want)
		}
	}
}
