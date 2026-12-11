package demo

import (
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// NVMe-oF hosts (docs/nvme-paths.md):
//   - the first WEB-PROD cluster reaches four PowerMax devices over NVMe/TCP
//     (two controllers per host, one per IP subnet). Two devices carry the
//     NGUID Unisphere gives on 10.5, two are found by device id and serial.
//     One host's second controller lost its path (ANA inaccessible).
//   - the NA-SQL cluster (ONTAP) reaches two namespaces over NVMe/FC on its
//     HBAs, one listed by ESXi as uuid.*, one as eui.*; the LIF on the node
//     that owns the namespace is optimized, the other non-optimized.
// A quarter of each cluster's VMs (every 4th by name) move their home
// datastore onto the NVMe datastores.

const (
	nvmeTCPCluster = "WEB-PROD"
	nvmeFCCluster  = "NA-SQL"
	nvmeNASubsys   = "ss_esx_nvme"
	nvmeNAVolume   = "vol_esx_nvme"
)

// NVMeTCPNQN is the PowerMax subsystem NQN of array (assumed form).
func NVMeTCPNQN(array string) string { return "nqn.1988-11.com.dell:powermax:00:" + array }

// NVMeNANQN is the ONTAP subsystem the NA-SQL hosts connect to.
const NVMeNANQN = "nqn.1992-08.com.netapp:sn.6e01a098c0de11ee8a88d039ea26e001:subsystem." + nvmeNASubsys

// pmaxNGUID is the NVMe id of a PowerMax device as SANset guesses its
// layout (topology/nvme.go): "0302" + ASCII "S"+id + "0000" + "9760" + serial digits.
func pmaxNGUID(array, dev string) string {
	return "0302" + hex.EncodeToString([]byte("S"+dev)) + "00009760" + array[4:]
}

// nvmeCases adds the NVMe hosts. Runs after ontapInventory.
func (e *Estate) nvmeCases() {
	e.nvmeTCPCase()
	e.nvmeFCCase()
}

// clusterHosts finds the export, sorted hosts and VMs of the first cluster named name.
func (e *Estate) clusterOf(name string) (*kuparashit.Export, []string, []string) {
	for _, x := range e.Exports {
		var hosts, vms []string
		for _, h := range sortedKeys(x.ESX) {
			if x.ESX[h].Cluster == name {
				hosts = append(hosts, h)
			}
		}
		if len(hosts) == 0 {
			continue
		}
		in := map[string]bool{}
		for _, h := range hosts {
			in[h] = true
		}
		for _, v := range sortedKeys(x.VMs) {
			if in[x.VMs[v].Hostname] {
				vms = append(vms, v)
			}
		}
		return x, hosts, vms
	}
	return nil, nil, nil
}

func (e *Estate) nvmeTCPCase() {
	x, hosts, vms := e.clusterOf(nvmeTCPCluster)
	if x == nil {
		return
	}
	array := ""
	for _, v := range e.VMs {
		if v.Cluster == nvmeTCPCluster && v.Array != "" && v.Array != MigOldArray { // not the array being emptied (migration.go)
			array = v.Array
			break
		}
	}
	var ai *unisphere.ArrayInventory
	for _, inv := range e.Inputs.PowerMax {
		for i := range inv.Arrays {
			if inv.Arrays[i].Array == array {
				ai = &inv.Arrays[i]
			}
		}
	}
	if ai == nil {
		return
	}
	var devs, dss []string
	for i := 0; i < 4; i++ {
		id := fmt.Sprintf("F%04X", 0x0A01+i)
		naa := pmaxNAA(array, id, fmt.Sprintf("naa.60000970000%s5330%s", array[len(array)-7:], strings.ToLower(fmt.Sprintf("%010X", 0xF0A01+i))))
		v := unisphere.Volume{ID: id, Name: fmt.Sprintf("NVT_%02d", i+1), NAA: naa, SizeBytes: 4 << 40, SGs: []string{"SG_WEB_NVME_TCP"}}
		if i < 2 {
			v.NGUID = pmaxNGUID(array, id)
		}
		ai.Volumes = append(ai.Volumes, v)
		dev := "eui." + pmaxNGUID(array, id)
		devs = append(devs, dev)
		name := v.Name
		x.DS[name] = datastore(dev, v.SizeBytes)
		dss = append(dss, name)
	}
	// The group's numbers (LUN page, device stats): an ordinary busy group.
	e.Groups = append(e.Groups, GroupInfo{Array: array, Name: "SG_WEB_NVME_TCP", Base: 0.5, IOPS: 4200})
	nqn := NVMeTCPNQN(array)
	for hi, h := range hosts {
		hh := x.ESX[h]
		hh.LUNs = append(hh.LUNs, devs...)
		for c, subnet := range []int{50, 51} {
			ana := kuparashit.ANAOptimized
			if hi == 0 && c == 1 {
				ana = kuparashit.ANAInaccessible
			}
			addr := fmt.Sprintf("10.%d.%d.11:4420", subnet, h32(array)%200+1)
			ctrl := kuparashit.NVMeCtrl{Adapter: "vmhba64", Transport: "tcp", SubNQN: nqn, Name: nqn + "#vmhba64#" + addr, Number: 256 + c, Address: addr}
			for n, d := range devs {
				ctrl.Namespaces = append(ctrl.Namespaces, kuparashit.NVMeNS{Device: d, NSID: n + 1, ANA: ana})
			}
			hh.NVMe = append(hh.NVMe, ctrl)
		}
		x.ESX[h] = hh
	}
	e.moveVMs(x, vms, dss)
}

func (e *Estate) nvmeFCCase() {
	x, hosts, vms := e.clusterOf(nvmeFCCluster)
	inv := e.Inputs.ONTAP
	if x == nil || inv == nil || len(e.naLIFs[0]) < 2 {
		return
	}
	inv.Volumes = append(inv.Volumes, ontap.Volume{Cluster: naCluster, SVM: naSVM, Name: nvmeNAVolume, Aggr: "aggr1_01", Node: naNodes[0], SizeBytes: 8 << 40})
	type ns struct{ dev, node string }
	var nss []ns
	var dss []string
	for i := 0; i < 2; i++ {
		u := fmt.Sprintf("%08x%08x%08x%08x", h32(fmt.Sprint("nvme-ns", i)), h32(fmt.Sprint("nvme-ns-b", i)), h32(fmt.Sprint("nvme-ns-c", i)), h32(fmt.Sprint("nvme-ns-d", i)))
		uuid := u[:8] + "-" + u[8:12] + "-" + u[12:16] + "-" + u[16:20] + "-" + u[20:]
		node := naNodes[i%2]
		inv.Namespaces = append(inv.Namespaces, ontap.Namespace{Cluster: naCluster, SVM: naSVM, Volume: nvmeNAVolume, Name: fmt.Sprintf("ns_esx_%02d", i+1),
			Node: node, UUID: uuid, NSID: fmt.Sprint(i + 1), Subsystem: nvmeNASubsys, SizeBytes: 2 << 40})
		// Harvest RestPerf's namespace object for it (WP8 F44: the LUN page read no array numbers).
		e.esxNS = append(e.esxNS, NANamespace{Cluster: naCluster, SVM: naSVM, Volume: nvmeNAVolume, Path: "/vol/" + nvmeNAVolume + "/" + fmt.Sprintf("ns_esx_%02d", i+1),
			Subsystem: nvmeNASubsys, Base: 0.35 + 0.2*float64(i), IOPS: 9000 + 4000*float64(i), Size: 2 << 40})
		dev := "eui." + u
		if i == 0 {
			dev = "uuid." + u // ESXi 8 lists some ONTAP namespaces by UUID
		}
		nss = append(nss, ns{dev, node})
		name := fmt.Sprintf("NVF_%02d", i+1)
		x.DS[name] = datastore(dev, 2<<40)
		dss = append(dss, name)
	}
	for _, h := range hosts {
		hh := x.ESX[h]
		for _, n := range nss {
			hh.LUNs = append(hh.LUNs, n.dev)
		}
		for k, w := range hh.PWWNs {
			f := k % 2
			adapter := fmt.Sprintf("vmhba%d", 66+k)
			for j, lif := range e.naLIFs[f] {
				ctrl := kuparashit.NVMeCtrl{Adapter: adapter, Transport: "fc", SubNQN: NVMeNANQN, Number: 300 + 10*k + j, Address: lif, HostWWPN: w,
					Name: NVMeNANQN + "#" + adapter + "#nn-0x" + strings.ReplaceAll(lif, ":", "") + ":pn-0x" + strings.ReplaceAll(lif, ":", "")}
				for n, s := range nss {
					ana := kuparashit.ANANonOptimized
					if naNodes[j%2] == s.node { // the LIF on the owning node
						ana = kuparashit.ANAOptimized
					}
					ctrl.Namespaces = append(ctrl.Namespaces, kuparashit.NVMeNS{Device: s.dev, NSID: n + 1, ANA: ana})
				}
				hh.NVMe = append(hh.NVMe, ctrl)
			}
		}
		x.ESX[h] = hh
	}
	e.moveVMs(x, vms, dss)
}

// moveVMs puts every 4th VM's home datastore on one of dss.
func (e *Estate) moveVMs(x *kuparashit.Export, vms, dss []string) {
	sort.Strings(vms)
	keep := map[string]bool{"web-018": true, "na-sql-01": true} // na-sql-01: the game days' NetApp VM // the VMs other cases tell stories about stay where they are
	for _, sc := range e.Scenarios {
		keep[sc.VM] = true
	}
	if mg := &e.mig; mg.split != "" { // the migration case's story VMs (migration.go)
		keep[mg.split], keep[mg.slow] = true, true
	}
	for i, v := range vms {
		if i%4 != 0 || keep[v] {
			continue
		}
		vm := x.VMs[v]
		ds := dss[(i/4)%len(dss)]
		if len(vm.Datastores) > 0 {
			vm.Datastores = append([]string{ds}, vm.Datastores...)
		}
		vm.Datastore = ds
		x.VMs[v] = vm
	}
}
