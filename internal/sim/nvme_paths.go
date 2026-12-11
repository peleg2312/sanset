package sim

import (
	"encoding/hex"
	"fmt"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// NVMe-oF paths of the fake ESXi hosts (docs/nvme-paths.md).
//
//   - NVMe/FC to ONTAP: the hosts of clusters with NetApp namespaces (nvme.go)
//     list one controller per HBA and LIF of that fabric; the LIFs on the
//     namespace's node are optimized (AO), the others not (ANO).
//   - NVMe/TCP to PowerMax: one cluster in nvmeTCPEvery reaches its PowerMax
//     datastores over NVMe/TCP: ESXi lists them as eui.<NGUID>, two
//     controllers per host (one per IP subnet). A Unisphere server that
//     answers as 10.5 gives the NGUID with the volume; on the others SANset
//     finds the device by its id and serial inside the NGUID. The first host
//     of each such cluster has lost its second controller (ANA inaccessible).

const nvmeTCPEvery = 20

// NVMeTCPNQN is the PowerMax subsystem NQN of array a (assumed form).
func NVMeTCPNQN(a int) string { return "nqn.1988-11.com.dell:powermax:00:" + ArrayID(a) }

// PmaxNGUID is the NGUID of device id on array a as the sim builds it
// ("0302" + ASCII "S"+id + "0000" + "9760" + serial digits, topology/nvme.go).
func PmaxNGUID(a int, id string) string {
	return "0302" + hex.EncodeToString([]byte("S"+id)) + "00009760" + ArrayID(a)[4:]
}

// addNVMeTCP picks the NVMe/TCP clusters and their datastore devices.
func (e *Estate) addNVMeTCP(clusters []string) {
	e.NVMeTCP, e.nvmeTCPCl = map[string]string{}, map[string]bool{}
	byNAA := map[string]*Device{}
	for _, d := range e.Devices {
		byNAA[d.NAA] = d
	}
	for c, cl := range clusters {
		if c%nvmeTCPEvery != 3 || c%netappEvery == netappEvery/2 {
			continue
		}
		e.nvmeTCPCl[cl] = true
		for _, dss := range e.DS {
			for _, d := range dss {
				if dev := byNAA[d.NAA]; dev != nil && d.Cluster == "DSC-"+cl {
					e.NVMeTCP[d.NAA] = PmaxNGUID(dev.Array, dev.ID)
				}
			}
		}
	}
}

// nvmeIDs is a host's device list with its NVMe/TCP devices as ESXi lists them.
func (e *Estate) nvmeIDs(luns []string) []string {
	out := make([]string, len(luns))
	for i, n := range luns {
		out[i] = n
		if g, ok := e.NVMeTCP[n]; ok {
			out[i] = "eui." + g
		}
	}
	return out
}

// kupNVMe is one controller as a site script may export it.
type kupNVMe struct {
	Adapter    string      `json:"Adapter"`
	Transport  string      `json:"Transport Type"`
	NQN        string      `json:"Subsystem NQN"`
	Name       string      `json:"Name"`
	Number     int         `json:"Controller Number"`
	Address    string      `json:"Transport Address,omitempty"`
	HostWWPN   string      `json:"Host WWPN,omitempty"`
	Namespaces []kupNVMeNS `json:"Attached Namespaces"`
}

type kupNVMeNS struct {
	Device string `json:"Device Name"`
	NSID   int    `json:"Namespace ID"`
	ANA    string `json:"ANA State"`
}

// kupNVMe is host h's controllers (nil: no NVMe).
func (e *Estate) kupNVMe(h *Host) []kupNVMe {
	var out []kupNVMe
	if e.nvmeTCPCl[h.Cluster] {
		var nss []string
		for _, n := range h.LUNs {
			if g, ok := e.NVMeTCP[n]; ok {
				nss = append(nss, "eui."+g)
			}
		}
		first := len(e.Hosts) > 0
		for _, x := range e.Hosts {
			if x.Cluster == h.Cluster {
				first = x == h
				break
			}
		}
		for c, subnet := range []int{60, 61} {
			addr := fmt.Sprintf("10.%d.%d.11:4420", subnet, h.Array+1)
			nqn := NVMeTCPNQN(h.Array)
			k := kupNVMe{Adapter: "vmhba64", Transport: "TCP", NQN: nqn, Name: nqn + "#vmhba64#" + addr, Number: 256 + c, Address: addr}
			ana := "AO"
			if first && c == 1 {
				ana = "INACCESSIBLE"
			}
			for i, d := range nss {
				k.Namespaces = append(k.Namespaces, kupNVMeNS{Device: d, NSID: i + 1, ANA: ana})
			}
			out = append(out, k)
		}
	}
	for _, ci := range e.naClusters[h.Cluster] {
		nss := e.namespacesOf(ci)
		if len(nss) == 0 {
			continue
		}
		nqn := fmt.Sprintf("nqn.1992-08.com.netapp:sn.%032x:subsystem.%s", ci+1, nss[0].Subsystem)
		for f := 0; f < 2; f++ {
			adapter := fmt.Sprintf("vmhba%d", 66+f)
			for k := 0; k < LIFsPerFabric; k++ {
				lif := NetAppLIF(ci, f, k)
				_, node, _ := NetAppLIFName(ci, f, k)
				x := kupNVMe{Adapter: adapter, Transport: "FC", NQN: nqn, Number: 300 + 10*f + k, HostWWPN: h.HBA[f],
					Name: nqn + "#" + adapter + "#nn-0x" + kuparashitHex(lif) + ":pn-0x" + kuparashitHex(lif)}
				for _, n := range nss {
					ana := "ANO"
					if n.Node == node {
						ana = "AO"
					}
					x.Namespaces = append(x.Namespaces, kupNVMeNS{Device: n.EUI(), NSID: n.NSID, ANA: ana})
				}
				out = append(out, x)
			}
		}
	}
	return out
}

// kuparashitHex is a WWPN as 16 hex digits.
func kuparashitHex(w string) string {
	n := kuparashit.NormWWPN(w)
	b := make([]byte, 0, 16)
	for i := 0; i < len(n); i++ {
		if n[i] != ':' {
			b = append(b, n[i])
		}
	}
	return string(b)
}
