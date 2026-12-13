// Package sim builds a synthetic estate at the site's full scale and serves it
// through fake versions of every source API (Aria, Unisphere, MDS NX-API,
// PowerFlex, UCS Central, OpenShift), so the real collectors, topology build
// and API can be run end to end without the site. Development only: nothing
// here is part of the chart or the air-gap bundle.
package sim

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/fingerprint"
)

// Scale sets the size of the estate. Full is the site (CLAUDE.md).
type Scale struct {
	VCenters, Hosts, VMs     int
	HostsPerCluster          int
	DatastoresPerCluster     int
	RDMVMs                   int // VMs with many RDMs
	MinRDMs, MaxRDMs         int
	OrphanLUNs               int // LUNs hosts see that nothing uses
	Arrays, Unispheres       int
	Switches                 int // MDS, half per fabric
	PortsPerSwitch           int
	UCSDomains               int
	PowerFlex, PFVolumes     int // systems, volumes per system
	OCPClusters, PVsPerOCP   int
	ONTAPClusters, ONTAPLUNs int // Harvest exporters, LUNs over all of them
	SingleFabricHosts        int // hosts whose fabric-B HBA is not logged in
	Arias                    int
	FEPortsPerArray, SRPs    int
	LatencyHotSGsPerArray    int // storage groups with high latency
	SlowArrayEveryNthCluster int
	VAST, VASTVolumes        int // VAST Data clusters, block volumes per cluster (vast.go)
	VASTPVCs                 int // OpenShift PVs per VAST cluster, block and NFS each (vast.go; 0 in Small: its tests count PVs)
}

// Full is the site's size.
var Full = Scale{
	VCenters: 14, Hosts: 2540, VMs: 36180, HostsPerCluster: 16, DatastoresPerCluster: 60,
	RDMVMs: 1100, MinRDMs: 20, MaxRDMs: 60, OrphanLUNs: 2500,
	Arrays: 24, Unispheres: 5, Switches: 12, PortsPerSwitch: 528, UCSDomains: 16,
	PowerFlex: 20, PFVolumes: 300, OCPClusters: 4, PVsPerOCP: 3100,
	SingleFabricHosts: 6, Arias: 2, ONTAPClusters: 18, ONTAPLUNs: 24000, FEPortsPerArray: 16, SRPs: 1, LatencyHotSGsPerArray: 12,
	VAST: 3, VASTVolumes: 2000, VASTPVCs: 30,
}

// Double is twice the site (sites grow): 72k VMs, 5,080 hosts, 48 arrays,
// 24 switches of 1,000 ports. For capacity checks (sansim -scale 2x).
var Double = Scale{
	VCenters: 28, Hosts: 5080, VMs: 72360, HostsPerCluster: 16, DatastoresPerCluster: 60,
	RDMVMs: 2200, MinRDMs: 20, MaxRDMs: 60, OrphanLUNs: 5000,
	Arrays: 48, Unispheres: 10, Switches: 24, PortsPerSwitch: 1000, UCSDomains: 32,
	PowerFlex: 40, PFVolumes: 300, OCPClusters: 8, PVsPerOCP: 3100,
	SingleFabricHosts: 6, Arias: 4, ONTAPClusters: 36, ONTAPLUNs: 48000, FEPortsPerArray: 16, SRPs: 1, LatencyHotSGsPerArray: 12,
	VAST: 6, VASTVolumes: 2000, VASTPVCs: 30,
}

// Small is for unit tests.
var Small = Scale{
	VCenters: 2, Hosts: 40, VMs: 400, HostsPerCluster: 8, DatastoresPerCluster: 6,
	RDMVMs: 10, MinRDMs: 20, MaxRDMs: 30, OrphanLUNs: 20,
	Arrays: 3, Unispheres: 2, Switches: 4, PortsPerSwitch: 48, UCSDomains: 2,
	PowerFlex: 2, PFVolumes: 20, OCPClusters: 1, PVsPerOCP: 30,
	SingleFabricHosts: 1, Arias: 1, ONTAPClusters: 2, ONTAPLUNs: 120, FEPortsPerArray: 4, SRPs: 1, LatencyHotSGsPerArray: 1,
	VAST: 3, VASTVolumes: 30,
}

// Host is one ESXi host.
type Host struct {
	VC, Name, Cluster string
	HBA               [2]string // fabric A, fabric B
	Array             int
	LUNs              []string
	UCSDomain         int
	Blade             string
}

// VM is one virtual machine.
type VM struct {
	VC, Name, Host, Datastore string
	DataDS                    []string // data disks on other datastores; only vc01's export lists them (roadmap #19)
	RDMs                      []string
	Array                     int
}

// Device is one PowerMax device.
type Device struct {
	Array     int
	ID        string
	NAA       string
	SizeBytes int64
	SGs       []string
}

// Estate is the whole synthetic site.
type Estate struct {
	Scale   Scale
	Hosts   []*Host
	VMs     []*VM
	DS      map[string][]dsInfo // vc -> datastores
	Devices []*Device           // every PowerMax device
	ByArray [][]*Device
	SGs     []map[string]int // array -> storage group -> device count
	HotSGs  []map[string]bool
	comboP  *comboPlan // the combo fault's arrays and groups (faults_combo.go)
	// Workload fingerprint plants (fingerprints.go), built once.
	fpOnce   sync.Once
	fpModels map[int]map[string]fingerprint.Workload
	ArrayIDs []string
	FEPorts  [][]string // array -> FA port WWPNs
	// NetApp: ONTAP FC LIFs per fabric, and the hosts zoned to them (clusters with NetApp LUNs).
	NetAppLIFs  [2][]string
	NetAppHosts map[string]bool
	naClusters  map[string][]int // ESXi cluster -> ONTAP clusters its NetApp LUNs are on
	NetAppLUNs  []string         // serials of the ONTAP LUNs ESXi sees (Harvest serves them, harvest.go)
	VASTs       []SimVAST        // VAST Data clusters (vast.go)
	NetAppNS    []SimNS          // NVMe namespaces ESXi sees as eui.* datastores (Harvest's namespace_labels, nvme.go)
	Bad         BadDay           // MakeBadDay (badday.go)
	faults      map[string]bool  // SetFaults (faults.go)
	rollOnce    sync.Once        // rollHBAs is built once (faults.go)
	rollHBAs    map[string]bool
	started     time.Time // when SetFaults ran: time-based faults count from here
	// Clash: VMs that share their name with a VM in another vCenter (about
	// 1%), keyed vc/name: true is the slow one of the pair, false the
	// healthy one (Aria latency, whatever their storage group does).
	Clash map[string]bool
	// ONTAPRestVersion is the ONTAP version the REST fakes report (ontaprest.go): "" means 9.14 (counter tables); 9.8-9.10 serve statistics only.
	ONTAPRestVersion string
	// StaleRDMs are VMs (vc/name) with an RDM no host sees; Conflicts are
	// devices that are both a datastore and an RDM (staleAndConflicts).
	StaleRDMs, Conflicts []string
	// TwoOwners are the deliberate volumes with two owners (placeOCP).
	TwoOwners []OwnerCase
	// PFNoBulk makes every PowerFlex gateway answer 404 to the bulk
	// statistics query, like gateways that only take the per-type form.
	PFNoBulk bool
	// PFGen2 makes PowerFlex systems answer like 5.x (Gen2, erasure coding,
	// /dtapi metrics): "" none, "some" one in three (pflex-03, -06, ...), "all".
	PFGen2 string
	// MDSReleases makes the switches answer NX-API the way the NX-OS
	// releases at the site differ (mdsrelease.go): "" all as the parsers
	// assume (9.2-like), "mixed" (switch 0, 4, ... 9.4; 1, 5, ... 8.4; 2, 6, ... 9.2; 3, 7, ... 8.2),
	// or one of "8.2", "8.4", "9.2", "9.4" for every switch.
	MDSReleases string
	// MDSDual runs both fabrics on one switch, one VSAN each (mdsdual.go):
	// "" none, "mixed" every third pair (mds-ab02, -ab05, ... carry fabric A
	// in VSAN 10 and fabric B in VSAN 20; the other switches stay one fabric
	// each), "all" every pair. The B switch of a merged pair is not served.
	MDSDual string
	// HarvestVersion makes the fake Harvest exporters serve that Harvest
	// release's metric and label shapes ("24.05"; "" = 26.11): faults_harvest3.go.
	HarvestVersion string
	// MDSSlow: "some" (switch 2, 6, ...) or "all" switches answer a joined
	// NX-API call slowly (mdsSlowJoined), like the site's busy directors.
	MDSSlow string
	// UniVersion makes Unisphere servers answer as 10.5 (bulk performance
	// read, FPIN notifications; uni105.go): "" none, "some" (servers 2, 4),
	// "10.5" or "all" every server.
	UniVersion string
	// PFESXi are the ESXi hosts that run the SDC of each PowerFlex system
	// (system -> hosts, SDC id PFESXiSDCID(system, i)).
	PFESXi [][]*Host

	nextDev []int       // last device number per array
	ocpDev  [][]*Device // cluster -> PV -> PowerMax device (placeOCP)
	ocpPF   [][]pfRef   // cluster -> PV -> PowerFlex volume

	// NVMe/TCP to PowerMax (nvme_paths.go).
	NVMeTCP   map[string]string // PowerMax datastore device NAA -> NGUID
	nvmeTCPCl map[string]bool   // ESXi clusters whose PowerMax datastores are NVMe/TCP
}

// newDev adds a PowerMax device on array a in the given storage groups.
func (e *Estate) newDev(a int, size int64, sgs ...string) *Device {
	e.nextDev[a]++
	d := &Device{Array: a, ID: fmt.Sprintf("%05X", e.nextDev[a]), NAA: naa(a, e.nextDev[a]), SizeBytes: size, SGs: sgs}
	for _, sg := range sgs {
		e.SGs[a][sg]++
	}
	e.Devices = append(e.Devices, d)
	e.ByArray[a] = append(e.ByArray[a], d)
	return d
}

// LIFsPerFabric is how many FC LIFs one ONTAP cluster has on each fabric:
// two on each node of the HA pair (nodes 01 and 02), as sites zone them
// (a zone holds 4 LIFs, 2 per node). LIF k is on node k/2+1.
const LIFsPerFabric = 4

// NetAppLIF is the WWPN of FC LIF k (0..LIFsPerFabric-1) of ONTAP cluster c on fabric f.
func NetAppLIF(c, f, k int) string {
	return fmt.Sprintf("20:%02x:00:a0:98:5a:%02x:%02x", 1+k, 0x10*f, 0x40+k+LIFsPerFabric*c)
}

// NetAppLIFName is the LIF's name in ONTAP and its home port: lif_fc_a1 on
// 0e and lif_fc_a2 on 0g for fabric A (0f and 0h for B), both on node 01;
// lif_fc_a3 and a4 on node 02.
func NetAppLIFName(c, f, k int) (name, node, port string) {
	return fmt.Sprintf("lif_fc_%c%d", 'a'+f, k+1), fmt.Sprintf("%s-%02d", ONTAPName(c), k/2+1), [2][2]string{{"0e", "0g"}, {"0f", "0h"}}[f][k%2]
}

// FEZone says which front-end ports of its array host h is zoned to on each
// fabric: ports 2k+f for k in [t, t+n), 2 to 4 of them, each on its own
// director (sites zone an HBA to 2-4 ports of an array, never just one).
func (e *Estate) FEZone(h *Host) (t, n int) {
	nfa := len(e.FEPorts[h.Array]) / 2
	if nfa < 2 {
		return 0, nfa
	}
	t = fnvIdx(h.Name, nfa-1)
	return t, min(2+fnvIdx(h.Name+"#fe", 3), nfa-t)
}

// NetAppClusterIdx lists the ONTAP clusters whose LUNs ESXi cluster cl sees:
// the hosts of cl are zoned to those clusters' LIFs (and to no others).
func (e *Estate) NetAppClusterIdx(cl string) []int { return e.naClusters[cl] }

func appendUniq(l []int, x int) []int {
	for _, v := range l {
		if v == x {
			return l
		}
	}
	return append(l, x)
}

// NetAppNAA is the device id ESXi shows for an ONTAP LUN: 600a0980 and the
// hex of its 12-character serial.
func NetAppNAA(serial string) string { return "naa.600a0980" + hex.EncodeToString([]byte(serial)) }

// netappEvery: one cluster in this many has NetApp datastores and RDMs next to its PowerMax ones.
const netappEvery = 10

type dsInfo struct {
	Name, NAA, Cluster string
	Size               int64
	Extents            []string // a VMFS on several devices: every one, head (NAA) first
	NotSAN             string   // vSAN: what kuparashit gives instead of a device
	NoNAA              string   // NFS: nfsEmpty (naa "") or nfsMissing (no naa key), as at the site
}

const (
	nfsEmpty   = "empty"
	nfsMissing = "missing"
)

// naa is a PowerMax device's NAA as ESXi shows it: 60000970, the 12-digit
// serial, "53", then the 5-character device id in ASCII hex.
func naa(array, dev int) string {
	return "naa.60000970" + ArrayID(array) + "53" + hex.EncodeToString([]byte(fmt.Sprintf("%05X", dev)))
}

// PFSystemID and PFVolumeID are the ids PowerFlex system idx and its volume v report.
func PFSystemID(idx int) string    { return fmt.Sprintf("7b2f7c3a%08x", idx+1) }
func PFVolumeID(idx, v int) string { return fmt.Sprintf("4a1b%04x%08x", idx, v+1) }

// PFESXiSDCID is the SDC id of the i-th ESXi host using PowerFlex system idx.
// Each such host also sees the SDC's own size-0 device eui.<system id><SDC id>.
func PFESXiSDCID(idx, i int) string { return fmt.Sprintf("e5c1%04x%08x", idx, i+1) }

// Names that repeat across storage systems, as they do at the site: storage
// group names across arrays, PowerFlex volume names across systems (and ONTAP
// SVM, volume, LUN and aggregate names across clusters, see ONTAPVolumes).
// Each clash pairs a hot object with a calm one of the same name, so a
// number keyed by name alone shows up as the wrong one.
const (
	SharedSG       = "SG_SHARED_APP" // on arrays 0 and 1; hot on array 0 only
	SharedPFVolume = "app-shared-01" // volume 0 of two PowerFlex systems (PFClashSystems)
)

// PFClashSystems are the two PowerFlex systems whose first volume is named
// SharedPFVolume: at full scale systems 2 (rebuilding on a bad day) and 3.
func (e *Estate) PFClashSystems() (int, int) {
	a := max(0, min(2, e.Scale.PowerFlex-2))
	return a, a + 1
}

// PFVolumeName is the name of volume v of PowerFlex system idx.
func (e *Estate) PFVolumeName(idx, v int) string {
	if a, b := e.PFClashSystems(); v == 0 && (idx == a || idx == b) {
		return SharedPFVolume
	}
	return fmt.Sprintf("pf%02d-vol%04d", idx+1, v+1)
}

// sharedSGHot keeps the storage group clash: hot on array 0, calm on array 1.
func (e *Estate) sharedSGHot() {
	if len(e.HotSGs) > 1 {
		e.HotSGs[0][SharedSG], e.HotSGs[1][SharedSG] = true, false
	}
}

// islPortChannels is how many ISL port channels every simulated switch has.
const islPortChannels = 2

// pfOnESXi is how many volumes of each PowerFlex system are datastores on ESXi.
const pfOnESXi = 10

// ArrayID is the 12-digit PowerMax serial of array i.
func ArrayID(i int) string { return fmt.Sprintf("0001200000%02d", i+1) }

// New generates the estate. The same scale and seed give the same estate.
func New(s Scale, seed uint64) *Estate {
	r := rand.New(rand.NewPCG(seed, 7))
	e := &Estate{Scale: s, DS: map[string][]dsInfo{}, NetAppHosts: map[string]bool{}, naClusters: map[string][]int{}}
	// Two FC LIFs per ONTAP cluster per fabric (Harvest's fc_lif_labels names
	// each one: NetAppLIF). Cluster 0's are the ones earlier estates had.
	for c := 0; c < max(s.ONTAPClusters, 1); c++ {
		for f := 0; f < 2; f++ {
			for k := 0; k < LIFsPerFabric; k++ {
				e.NetAppLIFs[f] = append(e.NetAppLIFs[f], NetAppLIF(c, f, k))
			}
		}
	}
	e.ByArray = make([][]*Device, s.Arrays)
	e.SGs = make([]map[string]int, s.Arrays)
	e.HotSGs = make([]map[string]bool, s.Arrays)
	for a := 0; a < s.Arrays; a++ {
		e.ArrayIDs = append(e.ArrayIDs, ArrayID(a))
		e.SGs[a], e.HotSGs[a] = map[string]int{}, map[string]bool{}
		var ports []string
		for p := 0; p < s.FEPortsPerArray; p++ {
			ports = append(ports, fmt.Sprintf("50:00:09:73:00:%02x:%02x:00", a, p))
		}
		e.FEPorts = append(e.FEPorts, ports)
	}
	e.nextDev = make([]int, s.Arrays)
	newDev := e.newDev

	// Hosts in clusters; a cluster lives in one vCenter and on one array.
	clusterLUNs := map[string][]string{}
	clusterHosts := map[string][]*Host{}
	var clusters []string
	for h := 0; h < s.Hosts; h++ {
		c := h / s.HostsPerCluster
		vc := fmt.Sprintf("vc%02d", c%s.VCenters+1)
		cl := fmt.Sprintf("CL-%03d", c+1)
		host := &Host{VC: vc, Name: fmt.Sprintf("esx%04d.corp.local", h+1), Cluster: cl, Array: c % s.Arrays,
			HBA:       [2]string{fmt.Sprintf("20:00:00:25:b5:0a:%02x:%02x", h/256, h%256), fmt.Sprintf("20:00:00:25:b5:0b:%02x:%02x", h/256, h%256)},
			UCSDomain: h * s.UCSDomains / s.Hosts, Blade: fmt.Sprintf("chassis-%d/blade-%d", h%160/8+1, h%8+1)}
		e.Hosts = append(e.Hosts, host)
		if _, ok := clusterHosts[cl]; !ok {
			clusters = append(clusters, cl)
		}
		clusterHosts[cl] = append(clusterHosts[cl], host)
	}
	// Datastores per cluster.
	for _, cl := range clusters {
		hs := clusterHosts[cl]
		a := hs[0].Array
		for d := 0; d < s.DatastoresPerCluster; d++ {
			size := int64(2+r.IntN(15)) << 40
			dev := newDev(a, size, "SG_"+cl)
			e.DS[hs[0].VC] = append(e.DS[hs[0].VC], dsInfo{Name: fmt.Sprintf("%s-DS%03d", cl, d+1), NAA: dev.NAA, Cluster: "DSC-" + cl, Size: size})
			clusterLUNs[cl] = append(clusterLUNs[cl], dev.NAA)
		}
	}
	// Some PowerFlex volumes are datastores too; the SDC shows them as eui.<system><volume>.
	// The first pfOnESXi/2 of them carry VMs, the rest are RDMs.
	pfRDMs := map[string][]string{}
	e.PFESXi = make([][]*Host, s.PowerFlex)
	for p := 0; p < s.PowerFlex && len(clusters) > 0; p++ {
		cl := clusters[(p*7)%len(clusters)]
		hs := clusterHosts[cl]
		e.PFESXi[p] = hs
		for v := 0; v < pfOnESXi && v < s.PFVolumes; v++ {
			id := "eui." + PFSystemID(p) + PFVolumeID(p, v)
			clusterLUNs[cl] = append(clusterLUNs[cl], id)
			if v >= pfOnESXi/2 {
				pfRDMs[cl] = append(pfRDMs[cl], id)
				continue
			}
			e.DS[hs[0].VC] = append(e.DS[hs[0].VC], dsInfo{Name: fmt.Sprintf("%s-PF%02d-%02d", cl, p+1, v+1), NAA: id, Cluster: "DSC-" + cl + "-PF", Size: 100 << 30})
		}
	}
	// NetApp: one cluster in netappEvery gets ONTAP datastores and RDMs over FC.
	naRDMs := map[string][]string{}
	for c, cl := range clusters {
		if c%netappEvery != netappEvery/2 {
			continue
		}
		hs := clusterHosts[cl]
		for d := 0; d < 4; d++ {
			sn := fmt.Sprintf("80Ks%04d%04d", c, d)
			id := NetAppNAA(sn)
			e.naClusters[cl] = appendUniq(e.naClusters[cl], len(e.NetAppLUNs)%max(s.ONTAPClusters, 1))
			e.NetAppLUNs = append(e.NetAppLUNs, sn)
			e.DS[hs[0].VC] = append(e.DS[hs[0].VC], dsInfo{Name: fmt.Sprintf("%s-NA%02d", cl, d+1), NAA: id, Cluster: "DSC-" + cl + "-NA", Size: 4 << 40})
			clusterLUNs[cl] = append(clusterLUNs[cl], id)
		}
		for d := 0; d < 6; d++ {
			sn := fmt.Sprintf("80Kr%04d%04d", c, d)
			id := NetAppNAA(sn)
			e.naClusters[cl] = appendUniq(e.naClusters[cl], len(e.NetAppLUNs)%max(s.ONTAPClusters, 1))
			e.NetAppLUNs = append(e.NetAppLUNs, sn)
			naRDMs[cl] = append(naRDMs[cl], id)
			clusterLUNs[cl] = append(clusterLUNs[cl], id)
		}
		e.addNetAppNamespaces(cl, c, hs[0].VC, clusterLUNs)
		for _, h := range hs {
			e.NetAppHosts[h.Name] = true
		}
	}
	// A few hot storage groups per array (latency).
	for a := 0; a < s.Arrays; a++ {
		sgs := make([]string, 0, len(e.SGs[a]))
		for sg := range e.SGs[a] {
			sgs = append(sgs, sg)
		}
		sort.Strings(sgs)
		for i := 0; i < s.LatencyHotSGsPerArray && i < len(sgs); i++ {
			e.HotSGs[a][sgs[r.IntN(len(sgs))]] = true
		}
	}
	// VMs, round robin over hosts; some carry many RDMs.
	rdmEvery := max(1, s.VMs/max(1, s.RDMVMs))
	for v := 0; v < s.VMs; v++ {
		h := e.Hosts[v%len(e.Hosts)]
		dss := e.DS[h.VC]
		var mine, other []dsInfo
		for _, d := range dss {
			if d.Cluster == "DSC-"+h.Cluster {
				mine = append(mine, d)
			} else if d.Cluster == "DSC-"+h.Cluster+"-PF" || d.Cluster == "DSC-"+h.Cluster+"-NA" {
				other = append(other, d)
			}
		}
		pickDS := mine[r.IntN(len(mine))].Name
		if len(other) > 0 && v%3 == 0 { // a third of the VMs in such a cluster live on PowerFlex or NetApp
			pickDS = other[(v/3)%len(other)].Name
		}
		vm := &VM{VC: h.VC, Name: fmt.Sprintf("vm%05d", v+1), Host: h.Name, Datastore: pickDS, Array: h.Array}
		if h.VC == "vc01" && v%7 == 2 && len(mine) > 1 { // a data disk on a second datastore
			second := mine[(v/7)%len(mine)].Name
			if second == pickDS {
				second = mine[(v/7+1)%len(mine)].Name
			}
			vm.DataDS = []string{second}
		}
		if x := append(pfRDMs[h.Cluster], naRDMs[h.Cluster]...); len(x) > 0 && v%5 == 1 { // and some have RDMs there
			vm.RDMs = append(vm.RDMs, x[(v/5)%len(x)], x[(v/5+1)%len(x)])
		}
		if v%rdmEvery == 0 && v/rdmEvery < s.RDMVMs {
			vm.Name = fmt.Sprintf("db%05d", v+1)
			n := s.MinRDMs + r.IntN(s.MaxRDMs-s.MinRDMs+1)
			sg := "SG_" + vm.Name + "_RDM"
			for i := 0; i < n; i++ {
				dev := newDev(h.Array, int64(50+r.IntN(950))<<30, sg)
				vm.RDMs = append(vm.RDMs, dev.NAA)
				clusterLUNs[h.Cluster] = append(clusterLUNs[h.Cluster], dev.NAA)
			}
		}
		e.VMs = append(e.VMs, vm)
	}
	e.makeClashes()
	// Orphan LUNs: presented to a cluster, used by nothing.
	for i := 0; i < s.OrphanLUNs; i++ {
		cl := clusters[i%len(clusters)]
		dev := newDev(clusterHosts[cl][0].Array, 100<<30, "SG_"+cl)
		clusterLUNs[cl] = append(clusterLUNs[cl], dev.NAA)
	}
	// The storage group clash: the same name on arrays 0 and 1, two RDMs on
	// the first VM of a cluster on each (after the random picks, so the rest
	// of the estate is what it was without it).
	for a := 0; a < 2 && a < s.Arrays; a++ {
		for _, cl := range clusters {
			if clusterHosts[cl][0].Array != a {
				continue
			}
			var vm *VM
			for _, v := range e.VMs {
				if v.Host == clusterHosts[cl][0].Name {
					vm = v
					break
				}
			}
			for i := 0; i < 2; i++ {
				dev := newDev(a, 200<<30, SharedSG)
				clusterLUNs[cl] = append(clusterLUNs[cl], dev.NAA)
				if vm != nil {
					vm.RDMs = append(vm.RDMs, dev.NAA)
				}
			}
			break
		}
	}
	e.sharedSGHot()
	// Unmapped devices (in no storage group) and devices in a spare group.
	for a := 0; a < s.Arrays; a++ {
		for i := 0; i < 40; i++ {
			newDev(a, 10<<30)
		}
	}
	// Datastores on one device in two vCenters (clusters c and c+Arrays share
	// an array, not a vCenter). The first is a used datastore of c, mounted
	// empty in the other vCenter: removing the empty copy would cut c off.
	// The second is a new device, a datastore in both with no VMs: one
	// reclaim candidate, sized once.
	for k := 0; k < 2 && k+s.Arrays < len(clusters); k++ {
		a, b := clusters[k], clusters[k+s.Arrays]
		ha, hb := clusterHosts[a][0], clusterHosts[b][0]
		if ha.VC == hb.VC {
			continue
		}
		var d dsInfo
		if k == 0 {
			for _, x := range e.DS[ha.VC] {
				if x.Cluster == "DSC-"+a {
					d = x
					break
				}
			}
		} else {
			dev := newDev(ha.Array, 2<<40, "SG_"+a)
			d = dsInfo{Name: a + "-SHARED", NAA: dev.NAA, Cluster: "DSC-" + a + "-SH", Size: 2 << 40}
			e.DS[ha.VC] = append(e.DS[ha.VC], d)
			clusterLUNs[a] = append(clusterLUNs[a], d.NAA)
		}
		e.DS[hb.VC] = append(e.DS[hb.VC], dsInfo{Name: d.Name + "-" + ha.VC, NAA: d.NAA, Cluster: "DSC-" + b + "-SH", Size: d.Size})
		clusterLUNs[b] = append(clusterLUNs[b], d.NAA)
	}
	e.staleAndConflicts()
	e.oddDatastores(clusters, clusterHosts, clusterLUNs)
	e.addVAST(clusters, clusterHosts, clusterLUNs)
	e.addNVMeTCP(clusters) // NVMe/TCP to PowerMax (nvme_paths.go)
	for _, h := range e.Hosts {
		h.LUNs = clusterLUNs[h.Cluster]
	}
	// The ESXi SDC's control device, as esxcli lists it on each SDC host
	// (no volume: SANset must not make it a LUN).
	for p, hs := range e.PFESXi {
		for i, h := range hs {
			h.LUNs = append(slices.Clip(h.LUNs), "eui."+PFSystemID(p)+PFESXiSDCID(p, i))
		}
	}
	e.placeOCP()
	return e
}

// oddDatastores adds, in the first cluster of vc01, the datastores that are
// not one SAN device: a VMFS on two extents that a few VMs have a data
// disk on, an NFS datastore (naa "") some VMs live on, an idle NFS
// datastore (no naa key) and a vSAN datastore with one VM's data disk. Draws no
// random numbers; runs after the rest so other devices keep their ids.
func (e *Estate) oddDatastores(clusters []string, clusterHosts map[string][]*Host, clusterLUNs map[string][]string) {
	cl := ""
	for _, c := range clusters {
		if clusterHosts[c][0].VC == "vc01" {
			cl = c
			break
		}
	}
	if cl == "" {
		return
	}
	h := clusterHosts[cl][0]
	head, ext := e.newDev(h.Array, 1<<40, "SG_"+cl), e.newDev(h.Array, 1<<40, "SG_"+cl)
	clusterLUNs[cl] = append(clusterLUNs[cl], head.NAA, ext.NAA)
	span := dsInfo{Name: cl + "-SPAN01", NAA: head.NAA, Extents: []string{head.NAA, ext.NAA}, Cluster: "DSC-" + cl, Size: 2 << 40}
	// NFS as at the site: naa empty, or no naa key at all.
	nfs := dsInfo{Name: cl + "-NFS01", Cluster: "DSC-" + cl + "-NFS", NoNAA: nfsEmpty, Size: 8 << 40}
	idle := dsInfo{Name: cl + "-NFS-ISO", Cluster: "DSC-" + cl + "-NFS", NoNAA: nfsMissing, Size: 1 << 40}
	vsan := dsInfo{Name: cl + "-VSAN", Cluster: "", NotSAN: "vsan:52" + PFSystemID(0), Size: 20 << 40}
	e.DS[h.VC] = append(e.DS[h.VC], span, nfs, idle, vsan)
	k := 0
	for _, v := range e.VMs {
		if v.VC != h.VC || !strings.HasPrefix(v.Name, "vm") || e.Clash[v.VC+"/"+v.Name] || !onCluster(clusterHosts[cl], v.Host) {
			continue
		}
		switch k {
		case 0, 1: // a data disk on the spanned VMFS
			v.DataDS = append(v.DataDS, span.Name)
		case 2, 3: // lives on NFS
			if len(v.RDMs) == 0 && len(v.DataDS) == 0 {
				v.Datastore = nfs.Name
			}
		case 4: // a data disk on vSAN
			v.DataDS = append(v.DataDS, vsan.Name)
		}
		k++
		if k > 4 {
			return
		}
	}
}

func onCluster(hs []*Host, name string) bool {
	for _, h := range hs {
		if h.Name == name {
			return true
		}
	}
	return false
}

// staleAndConflicts adds the kuparashit data problems a site has: three
// VMs keep an RDM to a device no host sees any more (unmasked, in no storage
// group), and two datastores in use are also an RDM of another VM of the
// same cluster. VMs with a clash name or their own RDM group are left alone.
// Draws no random numbers.
func (e *Estate) staleAndConflicts() {
	host := map[string]*Host{}
	for _, h := range e.Hosts {
		host[h.Name] = h
	}
	plain := func(v *VM) bool {
		_, clash := e.Clash[v.VC+"/"+v.Name]
		return !clash && !strings.HasPrefix(v.Name, "db") && len(v.RDMs) == 0 && len(v.DataDS) == 0 && strings.Contains(v.Datastore, "-DS")
	}
	n := len(e.VMs)
	for k := 0; k < 3; k++ {
		for i := (k + 1) * n / 5; i < n; i++ {
			if v := e.VMs[i]; plain(v) {
				d := e.newDev(host[v.Host].Array, 50<<30)
				v.RDMs = append(v.RDMs, d.NAA)
				e.StaleRDMs = append(e.StaleRDMs, v.VC+"/"+v.Name)
				break
			}
		}
	}
	for k := 0; k < 2; k++ {
		for i := (2*k + 1) * n / 7; i+1 < n; i++ {
			v := e.VMs[i]
			if !plain(v) {
				continue
			}
			// Another plain VM on the same cluster takes v's datastore as an RDM.
			var naa string
			for _, d := range e.DS[v.VC] {
				if d.Name == v.Datastore {
					naa = d.NAA
				}
			}
			var o *VM
			for _, w := range e.VMs[i+1:] {
				if w.VC == v.VC && host[w.Host].Cluster == host[v.Host].Cluster && w.Datastore != v.Datastore && plain(w) {
					o = w
					break
				}
			}
			if naa == "" || o == nil {
				continue
			}
			o.RDMs = append(o.RDMs, naa)
			e.Conflicts = append(e.Conflicts, naa)
			break
		}
	}
}

// makeClashes renames about 1% of the VMs: in every second vCenter (vc02,
// vc04...) some VMs take the name of a VM in the vCenter before it. The
// renamed one is slow in Aria, the other healthy, so a test can prove the
// two are never mixed. VMs with their own RDM storage group keep their names
// (the group is named after the VM). Deterministic, draws no random numbers.
func (e *Estate) makeClashes() {
	e.Clash = map[string]bool{}
	want := e.Scale.VMs / 100
	pairs := e.Scale.VCenters / 2
	if want == 0 || pairs == 0 {
		return
	}
	byVC := map[string][]*VM{}
	for _, v := range e.VMs {
		if !strings.HasPrefix(v.Name, "db") {
			byVC[v.VC] = append(byVC[v.VC], v)
		}
	}
	per := (want + pairs - 1) / pairs
	for k := 1; k < e.Scale.VCenters; k += 2 {
		cur, prev := byVC[fmt.Sprintf("vc%02d", k+1)], byVC[fmt.Sprintf("vc%02d", k)]
		n := min(per, len(cur), len(prev))
		if n == 0 {
			continue
		}
		stride := min(len(cur), len(prev)) / n
		for i := 0; i < n; i++ {
			v, o := cur[i*stride], prev[i*stride]
			v.Name = o.Name
			e.Clash[v.VC+"/"+v.Name] = true
			e.Clash[o.VC+"/"+o.Name] = false
		}
	}
}

type kupHost struct {
	PWWNs   []string `json:"pwwns"`
	LUNs    []string `json:"luns"`
	Cluster string   `json:"cluster"`
	FI      string   `json:"fi"`
	URL     string   `json:"url"`
	VC      string   `json:"vc"`
	// Multipath records and HBA details (docs/multipath.md), only in vc01's
	// export, under other key names than the canonical ones, so the parser's
	// tolerance is exercised.
	LUNsDetail  map[string]kupMP `json:"luns_detail,omitempty"`
	HBADriver   string           `json:"hba_driver,omitempty"`
	HBAFirmware string           `json:"hba_firmware,omitempty"`
	HBAModel    string           `json:"hba_model,omitempty"`
	// Build: the optional ESXi version field (docs/rollouts.md).
	Build string `json:"build,omitempty"`
	// NVMe: the NVMe-oF controllers (docs/nvme-paths.md), under the
	// esxcli-like key names a site script may use (nvme_paths.go).
	NVMe []kupNVMe `json:"NVMe Controllers,omitempty"`
}

type kupMP struct {
	PathPolicy string   `json:"path_policy"`
	IOPSLimit  int      `json:"iops_limit,omitempty"`
	SATP       string   `json:"satp"`
	DQLen      int      `json:"dqlen"`
	PathStates []string `json:"path_states"`
}

// MPBadHosts are the hosts whose multipath records break one check each
// (check -> "vc/host"): vc01's hosts 2 to 7.
func (e *Estate) MPBadHosts() map[string]string {
	out := map[string]string{}
	checks := []string{"mp_not_rr", "mp_rr_iops", "mp_satp", "mp_paths_down", "mp_paths_uneven", "mp_queue_depth"}
	i := 0
	for _, h := range e.Hosts {
		if h.VC != "vc01" {
			continue
		}
		i++
		if i >= 2 && i-2 < len(checks) {
			out[checks[i-2]] = h.VC + "/" + h.Name
		}
	}
	return out
}

// HBAOldHost is the vc01 host ("vc01/name") whose HBA runs an older driver
// and firmware than its cluster peers (check hba_mixed_cluster): vc01's
// 9th host, after the multipath plants.
func (e *Estate) HBAOldHost() (host, cluster string) {
	i := 0
	for _, h := range e.Hosts {
		if h.VC != "vc01" {
			continue
		}
		if i++; i == 9 {
			return h.VC + "/" + h.Name, h.VC + "/" + h.Cluster
		}
	}
	return "", ""
}

// kupMultipath is one host's records: Round Robin, IOPS 1, SYMM, DQLEN 64
// and one active path per HBA and zoned target (pmax per PowerMax LUN, na
// per NetApp LUN), except on the planted bad hosts.
func kupMultipath(luns []string, bad string, pmax, na int) map[string]kupMP {
	out := make(map[string]kupMP, len(luns))
	for i, n := range luns {
		paths := pmax
		m := kupMP{PathPolicy: "VMW_PSP_RR", IOPSLimit: 1, SATP: "VMW_SATP_SYMM", DQLen: 64}
		if strings.HasPrefix(n, "naa.600a0980") {
			m.SATP, m.IOPSLimit, paths = "VMW_SATP_ALUA", 1000, na
		} else if !strings.HasPrefix(n, "naa.6000097") {
			continue // PowerFlex through the SDC
		}
		m.PathStates = make([]string, paths)
		for j := range m.PathStates {
			m.PathStates[j] = "active"
		}
		if i < 8 {
			switch bad {
			case "mp_not_rr":
				m.PathPolicy, m.IOPSLimit = "MRU", 0
			case "mp_rr_iops":
				m.IOPSLimit = 1000
			case "mp_satp":
				m.SATP = "VMW_SATP_DEFAULT_AA"
			case "mp_paths_down":
				m.PathStates[paths-1], m.PathStates[paths-2] = "dead", "dead"
			case "mp_paths_uneven":
				m.PathStates = m.PathStates[:paths/2]
			case "mp_queue_depth":
				m.DQLen = 16
			}
		}
		out[n] = m
	}
	return out
}

type kupVM struct {
	Hostname  string `json:"hostname"`
	Datastore any    `json:"datastore"` // a name, or a list (home first) when the VM has data disks elsewhere
	NAAs      any    `json:"naas"`
	URL       string `json:"url"`
}

type kupDS struct {
	NAA     any    `json:"naa,omitempty"` // a device, a list (a VMFS on extents), "" or absent (NFS), a vSAN id
	Cluster string `json:"cluster"`
	Size    any    `json:"size"` // "1.65TB" like the real kuparashit; see kupSize
	URL     string `json:"url"`
}

// kupSize writes a datastore size the way the real kuparashit does: a
// string with a binary unit and two decimals, no space ("1.65TB", seen on
// site FN). vc01 adds a space ("1.65 TB") and vc02 keeps plain bytes, so the
// parser's other accepted forms stay exercised.
func kupSize(vc string, b int64) any {
	if vc == "vc02" {
		return b
	}
	sp := ""
	if vc == "vc01" {
		sp = " "
	}
	if b >= 1<<40 {
		return fmt.Sprintf("%.2f%sTB", float64(b)/(1<<40), sp)
	}
	return fmt.Sprintf("%.2f%sGB", float64(b)/(1<<30), sp)
}

type kupExport struct {
	VC  string             `json:"vc"`
	ESX map[string]kupHost `json:"esx"`
	VMs map[string]kupVM   `json:"vms"`
	DS  map[string]kupDS   `json:"ds"`
}

// kupExports is the estate as kuparashit sees it, by vCenter.
func (e *Estate) kupExports() map[string]*kupExport {
	type host = kupHost
	type vm = kupVM
	type ds = kupDS
	type export = kupExport
	out := map[string]*export{}
	get := func(vc string) *export {
		if out[vc] == nil {
			out[vc] = &export{VC: vc, ESX: map[string]host{}, VMs: map[string]vm{}, DS: map[string]ds{}}
		}
		return out[vc]
	}
	bad := map[string]string{}
	for check, hk := range e.MPBadHosts() {
		bad[hk] = check
	}
	oldHBA, _ := e.HBAOldHost()
	for _, h := range e.Hosts {
		build := simESXi
		if e.rolloutHost(h) {
			build = simESXiNew
		}
		x := host{PWWNs: []string{h.HBA[0], h.HBA[1]}, LUNs: h.LUNs, Cluster: h.Cluster,
			FI: fmt.Sprintf("ucs-%02d", h.UCSDomain+1), URL: "https://" + h.VC + "/host/" + h.Name, VC: h.VC,
			Build: build, HBADriver: simHBADriver}
		if h.VC == "vc01" {
			_, nfe := e.FEZone(h)
			x.LUNsDetail = kupMultipath(h.LUNs, bad[h.VC+"/"+h.Name], 2*nfe, 2*LIFsPerFabric)
			x.HBADriver, x.HBAFirmware, x.HBAModel = "nfnic 5.0.0.43", "5.2(3c)", "Cisco VIC 1440"
			if h.VC+"/"+h.Name == oldHBA {
				x.HBADriver, x.HBAFirmware = "nfnic 5.0.0.37", "5.2(1a)"
			}
		}
		x.NVMe = e.kupNVMe(h)
		if e.nvmeTCPCl[h.Cluster] {
			x.LUNs = e.nvmeIDs(h.LUNs)
		}
		get(h.VC).ESX[h.Name] = x
	}
	for vc, dss := range e.DS {
		for _, d := range dss {
			var naa any = d.NAA
			if g, ok := e.NVMeTCP[d.NAA]; ok {
				naa = "eui." + g
			}
			switch {
			case len(d.Extents) > 1:
				naa = d.Extents
			case d.NotSAN != "":
				naa = d.NotSAN
			case d.NoNAA == nfsEmpty:
				naa = ""
			case d.NoNAA == nfsMissing:
				naa = nil
			}
			get(vc).DS[d.Name] = ds{NAA: naa, Cluster: d.Cluster, Size: kupSize(vc, d.Size), URL: "https://" + vc + "/ds/" + d.Name}
		}
	}
	for _, v := range e.VMs {
		var naas any = "not found"
		if len(v.RDMs) > 0 {
			naas = v.RDMs
		}
		var dss any = v.Datastore
		if v.VC == "vc01" { // vc01's export uses the list form for every VM
			dss = append([]string{v.Datastore}, v.DataDS...)
		}
		get(v.VC).VMs[v.Name] = vm{Hostname: v.Host, Datastore: dss, NAAs: naas, URL: "https://" + v.VC + "/vm/" + v.Name}
	}
	for vc, x := range out {
		out[vc] = e.spellKup(vc, x) // id-spellings (spellings.go)
	}
	return out
}

// WriteExports writes one kuparashit export per vCenter into dir, in the
// layout the kuparashit server produces.
func (e *Estate) WriteExports(dir string) error {
	out := e.kupExports()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for vc, x := range out {
		b, err := json.Marshal(x)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, vc+".json"), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// SizeOf returns a datastore's size (kuparashit "size" field).
func (e *Estate) SizeOf(vc, ds string) int64 {
	for _, d := range e.DS[vc] {
		if d.Name == ds {
			return d.Size
		}
	}
	return 0
}
