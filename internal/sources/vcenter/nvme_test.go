package vcenter

import (
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// A host's NVMe topology is exported in kuparashit's nvme form: address from
// the controller name, the FC adapter's WWPN, ANA from the device's paths
// through the controller (FC by target port, TCP by the address in the path
// name), and every namespace is a device the host sees.
func TestExportNVMe(t *testing.T) {
	const (
		nqnNA = "nqn.1992-08.com.netapp:sn.89bb1a28a89a11ed8a88d039ea263f93:subsystem.ss_esx"
		nqnPM = "nqn.1988-11.com.dell:powermax:00:000120000005"
		nsNA  = "uuid.f4f14337c3ad4a639edf0e21de8b88bf"
		nsPM  = "eui.0302533030413031000097600005a0b1"
	)
	inv := newInventory()
	inv.Hosts["host-1"] = &Host{MOID: "host-1", Name: "esx1", storageRead: true,
		HBAs: []HBA{{Key: "key-vim.host.FibreChannelHba-vmhba66", Device: "vmhba66", PWWN: "20:00:00:25:b5:0a:00:01"}},
		LUNs: []LUN{{Key: "k1", Canonical: nsNA}, {Key: "k2", Canonical: nsPM}},
		MP: []MPLun{
			{LUNKey: "k1", Paths: []Path{
				{PathEnds: &PathEnds{State: "active", Adapter: "key-vim.host.FibreChannelHba-vmhba66", TargetWWPN: "20:50:d0:39:ea:26:3f:93"}},
				{PathEnds: &PathEnds{State: "standby", Adapter: "key-vim.host.FibreChannelHba-vmhba66", TargetWWPN: "20:51:d0:39:ea:26:3f:93"}}}},
			{LUNKey: "k2", Paths: []Path{
				{PathEnds: &PathEnds{State: "active", Adapter: "key-vim.host.TcpHba-vmhba65"}, Name: "tcp.vmnic2:00-tcp.10.10.5.21:4420-" + nsPM},
				{PathEnds: &PathEnds{State: "dead", Adapter: "key-vim.host.TcpHba-vmhba65"}, Name: "tcp.vmnic2:00-tcp.10.10.5.22:4420-" + nsPM}}}},
		NVMe: []NVMeCtrl{
			{Adapter: "key-vim.host.FibreChannelHba-vmhba66", Transport: "fibreChannel", SubNQN: nqnNA, Number: 260,
				Name: nqnNA + "#vmhba66#nn-0x2040d039ea263f93:pn-0x2051d039ea263f93", NS: []NVMeNS{{Name: nsNA, ID: 1}}},
			{Adapter: "key-vim.host.TcpHba-vmhba65", Transport: "tcp", SubNQN: nqnPM, Number: 259,
				Name: nqnPM + "#vmhba65#10.10.5.22:4420", NS: []NVMeNS{{Name: nsPM, ID: 12}}},
		}}
	b, err := Export(inv, "vc1", "", "")
	if err != nil {
		t.Fatal(err)
	}
	e, err := kuparashit.Parse(b, "vc1")
	if err != nil {
		t.Fatal(err)
	}
	h := e.ESX["esx1"]
	if len(h.NVMe) != 2 {
		t.Fatalf("nvme %+v", h.NVMe)
	}
	fc, tcp := h.NVMe[0], h.NVMe[1]
	if fc.Transport != "fc" || fc.Adapter != "vmhba66" || fc.HostWWPN != "20:00:00:25:b5:0a:00:01" || fc.Address != "20:51:d0:39:ea:26:3f:93" ||
		len(fc.Namespaces) != 1 || fc.Namespaces[0].ANA != kuparashit.ANANonOptimized || fc.Namespaces[0].NSID != 1 {
		t.Errorf("fc %+v", fc)
	}
	if tcp.Transport != "tcp" || tcp.Adapter != "vmhba65" || tcp.Address != "10.10.5.22:4420" || tcp.HostWWPN != "" ||
		len(tcp.Namespaces) != 1 || tcp.Namespaces[0].ANA != kuparashit.ANAInaccessible || tcp.Namespaces[0].Device != nsPM {
		t.Errorf("tcp %+v", tcp)
	}
	for _, d := range []string{nsNA, nsPM} {
		found := false
		for _, l := range h.LUNs {
			found = found || l == d
		}
		if !found {
			t.Errorf("LUNs %v lack %s", h.LUNs, d)
		}
	}
	if !apiAtLeast("8.0.3.0", 7) || apiAtLeast("6.7.3", 7) || apiAtLeast("", 7) {
		t.Error("apiAtLeast")
	}
}
