// Package demo builds a made-up estate shaped like the real one (names,
// counts, RDM-heavy database VMs, two fabrics, PowerMax storage groups) and a
// fake metrics store that answers the queries the API sends. It exists for
// screenshots, UI work and load tests; nothing in the chart uses it.
package demo

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/ucs"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
	"github.com/peleg2312/sanset/internal/topology"
)

// Scale sets the estate's size. Full is the real site.
type Scale struct {
	VCenters, Hosts, VMs int
}

var Full = Scale{VCenters: 14, Hosts: 2540, VMs: 36180}

// Estate is the generated inventory plus what the fake metrics need.
type Estate struct {
	Exports []*kuparashit.Export
	wear    [5]int // the optics forecast cases (WearingPorts); -1: none
	// DataDiskVC is the vCenter whose export lists every datastore of a VM.
	DataDiskVC string
	Inputs     topology.Inputs

	VMs    []VMInfo
	Groups []GroupInfo // PowerMax storage groups
	Ports  []PortInfo  // MDS ports in use
	SRPs   []SRPInfo
	FE     []FEInfo // PowerMax front-end ports
	Arrays []string
	// Scenarios names one VM per kind of slowness the diagnosis tells apart.
	Scenarios []Scenario
	MDS       []string
	Flows     []FlowInfo  // SAN Analytics IT flows (switches with analytics only)
	PFVols    []PFVolInfo // PowerFlex volumes (OpenShift CSI)
	// NANamespaces are Trident ontap-san volumes (OpenShift): NVMe namespaces and a few LUNs.
	NANamespaces []NANamespace
	// esxNS: the ESXi NVMe datastores' namespaces (nvme.go), for Harvest's namespace_* series only.
	esxNS []NANamespace
	// SRPHot is extra pool response time during the incident, per array (ms).
	SRPHot map[string]float64
	// WPHot is the array cache share held by write pending during the incident (%, 0 = normal).
	WPHot map[string]float64
	// RDFSHot is extra SRDF/S write time during the incident, per array/rdf_group (ms).
	RDFSHot map[string]float64
	// deep marks the PowerMax inside-the-array cases (cases_pmax_deep.go).
	deep pmaxDeepState
	// combo: when each combined case's series rise (cases_combo.go).
	combo comboState
	// PowerFlex and ONTAP devices of the diagnosis cases (cases.go).
	PFCaseVols []PFVolume
	PFPools    []PFPool
	NALuns     []NALun
	EMS        []EMSEvent                     // ONTAP EMS events Harvest exports (ems.go)
	mpHost     map[string]kuparashit.PathInfo // vc/host -> every LUN's record (a diagnosis case, multipath.go)
	mpPlanted  map[string]string              // multipath check -> the host planted to break it
	hbaMixed   string                         // "vc/cluster" whose hosts run two HBA driver/firmware versions
	NAVols     []NAVol                        // every ONTAP volume Harvest reports (sizes for right-sizing)
	ISLCase    [3]string                      // the busy ISL's switch, its greedy host and a slowed host (noisy neighbours)
	islPair    [2]string                      // the demo's only ISL: between these two fabric B switches (neighbours.go)
	npvDom     string                         // the UCS domain of the slow drainer behind its FI-A port-channel (npv.go)
	NPVCase    NPVCase                        // its slow-drain vHBA behind the FI uplink (npv.go)
	SmartCase  SmartCase                      // smart zoning and fcalias planted mistakes (smartzones.go)
	PortNorm   PortNorm                       // ports planted off their hour-of-week normal (portnorms.go)
	PCUneven   [3]string                      // the uneven port-channel: switch, port-channel, the member carrying the load (portchannel.go)
	FIs        []FIInfo                       // UCS fabric interconnects: uplink loads, errors, faults (fi.go)
	HostFab    map[string]*HostFabCase        // vc/host -> its host-side case's Aria numbers (cases_hostfab.go)
	VMConf     map[string]*VMConfCase         // vc/vm -> its VM configuration case (cases_vmconf.go)
	PathFault  map[string]PathFault           // initiator FCID -> aborts and write data delay on its paths (cases_hostfab.go)
	ZoneMask   map[string]string              // zoned vs masked check -> planted "vc/host array[ fabric X]" (zonemask.go)
	// Replication page: SRDF pairs, SnapMirror relationships, SnapVX counts.
	SRDF      []SRDFInfo
	Mirrors   []MirrorInfo
	PMaxSnaps []PMaxSnap
	// LogCases are the VMs whose cause only the host's syslog shows (events.go).
	LogCases []LogCase
	// Young names objects created recently: no samples 30 days ago (idle.go).
	Young map[string]bool

	pfInv      *powerflex.Inventory   // the ESXi PowerFlex system (datastores and case RDMs)
	pfSDC      map[string]string      // vc/host -> SDC id
	srpFull    map[string]bool        // arrays whose SRP the pmax-srp-full case fills (cases_arrays.go)
	naLIFs     [2][]string            // ONTAP FC LIF WWPNs per fabric
	naPortLIF  [2][2]string           // two more LIFs per fabric (lif_fc_x4, x5, home nodes 07 and 08) for the one-busy-port case alone
	naFabLIF   [2]string              // one more LIF per fabric, for the NetApp fabric case alone
	naFabMore  [][2]string            // LIF pairs of their own for the other array-side fabric cases (lif_fc_a21/b21 and up)
	naSmartLIF [2][]string            // smart zoning case: 8 LIFs per fabric in one zone with the HBA, on its own switch
	naSw       [2]string              // the switch per fabric the ONTAP LIFs log in on (that of the NA-SQL hosts)
	naMoreLIF  [2][]string            // the LIFs of naLIFsAt not in naLIFs (lif_fc_x6 and up)
	naLIFsAt   [2]map[string][]string // fabric -> switch -> the ESXi LIFs logged in there (naLIFs on naSw, a pair more on each other switch of its site)
	fab        map[string]*mds.Inventory
	swOf       map[string]string   // host WWPN -> switch it logs in to
	fiSite     map[string]int      // UCS domain -> site index
	fiSw       map[string]int      // UCS domain -> index of its switch among its site's switches (fiSwitch)
	fiHosts    map[string][]string // UCS domain -> its hosts (vc/host)

	// DegradedFlow: the flow whose path is slow on its own (pathlatency.go); -1 none.
	DegradedFlow int
	// mig: the migration and decommission case (migration.go).
	mig migState
	// naCaseVol: an ONTAP case's code ("throttle") -> its volume's neutral name.
	naCaseVol map[string]string
	// permMembers: the port-channel members (or array ports) carrying the permanent faults (permanent.go).
	permMembers []int
	// idleNAA: devices a VM has but sends no I/O (idle.go): no VM load on them (vmload.go).
	idleNAA map[string]bool
	// The noisy-neighbour case's VM sends this much more down one flow
	// (vc/vm, flow Key, HBA WWPN -> IOPS; vmload.go).
	vmExtra, flowExtra, hbaExtra map[string]float64
	// hostBad: vc/host -> seconds since it got the bad ESXi build (rollouts.go).
	hostBad map[string]float64
	// slowHBA: the host whose vmhba3 is slow (vc/host, esxhosts.go SlowHBAHost).
	slowHBA string
	// PVScenarios names one OpenShift PV per PV cause (cases_ocp.go).
	PVScenarios []PVScenario
	// ocpNodeLats: node-side await of the PVs' devices (cases_ocp.go).
	ocpNodeLats []ocpNodeLat
}

// FlowInfo is one initiator-to-target flow seen by SAN Analytics.
type FlowInfo struct {
	Switch, Fabric, Port string
	VSAN                 int
	Init, Tgt            string // FCIDs
	Array, Group, Key    string
	Hot                  float64 // extra ms now, from the storage group
	FabricMs             float64 // extra ms lost in the fabric (0 = none)
	PathMs               float64 // extra ms on this path only, steady (the degraded path, pathlatency.go)
	Drain                bool    // the slow-drain vHBA behind an FI uplink: slow ECT, I/Os held open (npv.go)
	IOPS                 float64
}

// analyticsSwitch: the first 3 switches of each fabric have SAN Analytics.
func analyticsSwitch(n string) bool { return n[len(n)-2:] <= "03" }

// VMInfo is one VM and the storage group behind its datastore.
type VMInfo struct {
	VC, Name, Cluster, Host string
	Array, Group            string // datastore device's array and storage group
	RDMs                    int
	Hot                     float64 // extra write latency now, ms (0 = normal)
	Base                    float64 // normal write latency, ms
	IOPS                    float64
	IOPSx                   float64 // IOPS multiplier during the incident (0 = 1): a noisy VM's own rise
	OIO, Ready              float64 // extra outstanding I/O and CPU ready % during the incident
	ReadFlat                bool    // reads stay normal during the incident
}

// GroupInfo is one storage group's normal and current latency.
type GroupInfo struct {
	Array, Name string
	Base, Hot   float64
	IOPS        float64
	Pattern     string  // "", "backup" (01:00-04:00), "boot" (07:30-09:00), "day"
	IOPSx       float64 // IOPS multiplier during the incident (0 = 1)
	Lead        float64 // seconds its IOPS rise starts before the incident (who changed first, docs/contention.md)
	IOLimit     float64 // % of time over its host I/O limit during the incident
	IOKB        float64 // average I/O size, KB (0 = 8-24 KB)
	ReadFlat    bool    // reads stay normal while writes slow (write pending, SRDF/S)
}

// FEInfo is one PowerMax front-end port and how busy it is.
type FEInfo struct {
	Array, ID, Director string
	Busy, Hot           float64 // % busy normally, extra % during the incident
	MBSurge             float64 // MB/s multiplier during the incident (0 = 1; portnorms.go)
}

// Scenario is one demo VM and what the diagnosis should find for it.
type Scenario struct {
	VC, VM, Cause, Story string
	// Rigor round: causes that must also be listed as contributors, and cases
	// that must be listed as side effects (never the main cause).
	Also, SideEffects []string
	// Decoys: busy findings that are not the cause (off the path, or busy
	// before the VM slowed); never the case nor a contributor (cases_combo.go).
	Decoys []string
	// Key is the case's own code ("na-throttle", "combo-drives",
	// "pmax-group#large-io"): Cause can be shared by several cases.
	Key string
	// Combo: one of the combined cases (cases_combo.go).
	Combo bool
}

// ScenarioVM is the VM of the case with this key (Scenario.Key, else its
// Cause), "" when the estate has none. Tests and docs find case VMs by it:
// the VMs keep their own neutral names.
func (e *Estate) ScenarioVM(key string) (vc, vm string) {
	for _, sc := range e.Scenarios {
		if sc.Key == key {
			return sc.VC, sc.VM
		}
	}
	for _, sc := range e.Scenarios {
		if sc.Cause == key {
			return sc.VC, sc.VM
		}
	}
	return "", ""
}

// PortInfo is one MDS port.
type PortInfo struct {
	Switch, Fabric, Port string
	Util                 float64 // 0..1
	CRC                  float64 // errors per hour now
	Down                 bool
	TxWait               float64 // fraction of time at zero Tx credits during the incident
	RxWait               float64 // fraction of time the switch held Rx credits back, during the incident
	Grow                 float64 // utilisation multiplier during the incident (0 = 1)
	CreditLoss           float64 // credit-loss recoveries in the last 24 h
	RxDBm                float64 // SFP Rx power 7 days ago (0 = no optic: port channels)
	RxDrop               float64 // dB lost since then, steadily
	Flaps, DownPolls     float64 // up/down changes and polls seen down in the last hour (flapping)
	HostPort             bool    // an ESXi HBA logs in here (rollouts.go: background path flaps)
	BadSince             float64 // seconds since its host got the bad ESXi build (0: it did not)
	// Slow wear over the last 45 days (docs/optics.md, Forecast), per day; 0 = steady.
	// With RxSlope, RxDBm is the reading now; with TxSlope or TempSlope the
	// optic's Tx (-5.6 dBm) or temperature (62 °C) now.
	RxSlope, TxSlope, TempSlope float64
	CRCRise                     float64 // CRC errors per hour now, grown from none 3 weeks ago
	Surge                       float64 // traffic multiplier during the incident (0 = 1; portnorms.go)
	Daily                       bool    // a daily backup around this time of day (portnorms.go)
	Discards                    float64 // timeout discards per hour now (cases_hostfab.go)
	// Link causes (cases_linkfab.go): resets an hour, FEC blocks corrected an
	// hour now and usually, uncorrected an hour, DIRL rate % (0: not limited).
	LinkResets, FECRate, FECNorm, FECBad, DIRL float64
}

// SRPInfo is one PowerMax pool for the capacity page.
type SRPInfo struct {
	Array, Name         string
	Total, Used, PerDay float64
	Subscribed          float64
}

// esxDemoLUNs: the most LUNs a demo host sees, under the ESXi near-maximum
// line (85% of 1,024 LUNs, of 4,096 paths at 4 paths a LUN), so only planted
// cases show esx_config_max_over/near.
const esxDemoLUNs = 800

type workload struct {
	cluster, vmPrefix, dsPrefix, sg string
	vmFmt                           string // printf with one int
	rdmMin, rdmMax                  int    // RDMs per VM (shared by groups of 2-4 VMs)
	hbas                            int    // HBAs per host (2 or 4)
	weight                          int
}

// The mix of clusters: most of the estate is VDI and general VMs; database
// clusters are few but carry 4 to 32 RDMs per VM (Oracle RAC, SAP HANA, SQL FCI).
var workloads = []workload{
	{"PROD-ORA", "ora-prod-db", "DS_ORA_", "SG_ORA_PROD", "ora-prod-db%02d", 8, 32, 4, 2},
	{"ORA-RAC", "ora-rac-", "DS_RAC_", "SG_ORA_RAC", "ora-rac-%02d", 12, 28, 4, 2},
	{"SAP-PROD", "sap-prd-", "DS_SAP_P", "SG_SAP_PRD", "sap-prd-%02d", 0, 6, 2, 6},
	{"HANA", "hana-prd-", "DS_HANA_", "SG_HANA_PRD", "hana-prd-%02d", 10, 24, 4, 1},
	{"SQL-PROD", "sql-prd-", "DS_SQL_", "SG_SQL_PRD", "sql-prd-%02d", 0, 8, 2, 6},
	{"EXCH", "exch-mbx", "DS_EXCH_", "SG_EXCH_02", "exch-mbx%02d", 0, 2, 2, 3},
	{"VDI-A", "vdi-a-", "DS_VDI_A", "SG_VDI_A", "vdi-a-%04d", 0, 0, 2, 30},
	{"VDI-B", "vdi-b-", "DS_VDI_B", "SG_VDI_B", "vdi-b-%04d", 0, 0, 2, 30},
	{"WEB-PROD", "web-", "DS_WEB_", "SG_WEB_PRD", "web-%03d", 0, 0, 2, 10},
	{"GEN", "app-", "DS_GEN_", "SG_GEN", "app-%04d", 0, 0, 2, 30},
	{"BACKUP", "bkp-", "DS_BACKUP_", "SG_BACKUP", "bkp-%03d", 0, 4, 2, 3},
	// Weight 0: one cluster each, so the weighted mix of the rest stays the same.
	{"NA-SQL", "na-sql-", "DS_NA_", "", "na-sql-%02d", 0, 3, 2, 0},
	{"PF-APP", "pf-app-", "DS_PF_", "", "pf-app-%03d", 0, 0, 2, 0},
}

// platformOf: clusters whose datastores (and RDMs) are not on PowerMax.
// NetApp LUNs are reached over FC through the ONTAP FC LIFs; PowerFlex
// volumes over IP by the ESXi SDC.
var platformOf = map[string]string{"NA-SQL": "netapp", "PF-APP": "powerflex"}

func h32(s string) uint32 { return fnvAdd(fnvOffset32, s) }

// FNV-1a (32-bit) by hand, the same numbers as hash/fnv's New32a without its
// two allocations per call: the fake metrics hash millions of keys per answer
// (wobble), which was most of the browser demo's time on Home and QoS.
const (
	fnvOffset32 = 2166136261
	fnvPrime32  = 16777619
)

func fnvAdd(h uint32, s string) uint32 {
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= fnvPrime32
	}
	return h
}

// fracH is frac(a + b + strconv.Itoa(n)) from the hash of a (fnvAdd(fnvOffset32, a)).
func fracH(ha uint32, b string, n int) float64 {
	return float64(fnvAddInt(fnvAdd(ha, b), int64(n))%10000) / 10000
}

// fnvAddInt is fnvAdd of strconv.FormatInt(n, 10).
func fnvAddInt(h uint32, n int64) uint32 {
	var b [24]byte
	for _, c := range strconv.AppendInt(b[:0], n, 10) {
		h ^= uint32(c)
		h *= fnvPrime32
	}
	return h
}

// frac is a stable pseudo-random number in [0,1) for a key.
func frac(s string) float64 { return float64(h32(s)%10000) / 10000 }

// Build makes the estate. It is deterministic for a given scale.
func Build(sc Scale) *Estate {
	e := &Estate{SRPHot: map[string]float64{}, WPHot: map[string]float64{}, RDFSHot: map[string]float64{}, fiSite: map[string]int{}, fiSw: map[string]int{}, fiHosts: map[string][]string{}}
	const perCluster = 16
	nClusters := (sc.Hosts + perCluster - 1) / perCluster
	totalWeight := 0
	for _, w := range workloads {
		totalWeight += w.weight
	}
	// 24 PowerMax arrays behind 5 Unisphere servers.
	for a := 0; a < 24; a++ {
		e.Arrays = append(e.Arrays, fmt.Sprintf("0001979%05d", 412+a*37))
	}
	invs := make([]*unisphere.Inventory, 5)
	arrIdx := map[string]*unisphere.ArrayInventory{}
	for i := range invs {
		invs[i] = &unisphere.Inventory{Source: fmt.Sprintf("unis%02d", i+1), Version: SourceVersion("unisphere", ""), Collected: time.Now()}
	}
	for a, id := range e.Arrays {
		invs[a%5].Arrays = append(invs[a%5].Arrays, unisphere.ArrayInventory{Array: id})
	}
	for _, inv := range invs {
		for i := range inv.Arrays {
			arrIdx[inv.Arrays[i].Array] = &inv.Arrays[i]
		}
	}
	// 12 switches, 6 per fabric; every array has 4 front-end ports per fabric.
	fab := map[string]*mds.Inventory{}
	var swNames [2][]string
	for f, fl := range []string{"a", "b"} {
		for i := 1; i <= 6; i++ {
			n := fmt.Sprintf("mds-%s-%02d", fl, i)
			fab[n] = &mds.Inventory{Switch: n, Fabric: strings.ToUpper(fl), ZonesRead: true, Collected: time.Now()}
			swNames[f] = append(swNames[f], n)
			e.MDS = append(e.MDS, n)
		}
	}
	portUsed := map[string]int{}
	nextPort := func(sw string) string {
		n := portUsed[sw]
		portUsed[sw]++
		mod := n/48 + 1
		if mod >= 9 { // module 9 holds the array ports
			mod++
		}
		return fmt.Sprintf("fc%d/%d", mod, n%48+1)
	}
	arrayPortN := map[string]int{}
	fcids := map[string]string{} // wwpn -> FCID
	swDomain := map[string]int{}
	for i, n := range e.MDS {
		swDomain[n] = i + 1
	}
	loginN := map[string]int{}
	portOf := map[string]int{} // wwpn -> index in e.Ports
	login := func(sw, wwpn string, vsan int) string {
		var p string
		target := strings.HasPrefix(wwpn, "50:") || strings.Contains(wwpn, ":00:a0:98:")
		if target { // array ports sit on the last module
			arrayPortN[sw]++
			p = fmt.Sprintf("fc9/%d", arrayPortN[sw])
		} else {
			p = nextPort(sw)
		}
		inv := fab[sw]
		inv.Ports = append(inv.Ports, mds.Port{Name: p, VSAN: vsan, State: "up", Mode: "F", Speed: "32G"})
		loginN[sw]++
		fcid := fmt.Sprintf("0x%02x%04x", swDomain[sw], loginN[sw])
		fcids[wwpn] = fcid
		inv.Logins = append(inv.Logins, mds.Login{Port: p, VSAN: vsan, FCID: fcid, WWPN: wwpn})
		if analyticsSwitch(sw) && !target {
			inv.AnalyticsPorts = append(inv.AnalyticsPorts, p)
		}
		e.Ports = append(e.Ports, PortInfo{Switch: sw, Fabric: inv.Fabric, Port: p})
		portOf[wwpn] = len(e.Ports) - 1
		return p
	}
	// loginOn logs a WWPN in on a port that exists (an F port-channel: the
	// FI uplinks' FLOGI and the vHBAs' FDISC, NPV).
	loginOn := func(sw, port, wwpn string, vsan int) {
		loginN[sw]++
		fcid := fmt.Sprintf("0x%02x%04x", swDomain[sw], loginN[sw])
		fcids[wwpn] = fcid
		fab[sw].Logins = append(fab[sw].Logins, mds.Login{Port: port, VSAN: vsan, FCID: fcid, WWPN: wwpn})
	}
	type fePort struct{ wwpn, sw, port string }
	arrayPorts := map[string][2][]fePort{} // array -> fabric -> ports
	for a, id := range e.Arrays {
		var pp [2][]fePort
		for f := 0; f < 2; f++ {
			for k := 0; k < 4; k++ {
				dir := "FA-" + []string{"1D", "2D", "3D", "4D"}[k]
				w := fmt.Sprintf("50:00:09:73:%02x:%02x:%02x:%02x", a, f, k, 4+f)
				ss := siteSwitches(swNames[f], e.siteIdx(id)) // its own site's fabric
				sw := ss[(a+k)%len(ss)]
				p := login(sw, w, 10+10*f)
				pid := fmt.Sprintf("%s:%d", dir, 4+f)
				arrIdx[id].Ports = append(arrIdx[id].Ports, unisphere.Port{ID: pid, WWPN: w})
				e.FE = append(e.FE, FEInfo{Array: id, ID: pid, Director: dir, Busy: 12 + 30*frac(pid+id)})
				pp[f] = append(pp[f], fePort{w, sw, p})
			}
		}
		arrayPorts[id] = pp
	}
	// No ISLs: an array of a three-switch site gets a second port on the two
	// switches its first four left with one (FA-2D:6/7, FA-3D:6/7), so every
	// host is zoned to two of its array's ports on its own switch.
	for a, id := range e.Arrays {
		pp := arrayPorts[id]
		for f := 0; f < 2; f++ {
			ss := siteSwitches(swNames[f], e.siteIdx(id))
			if len(ss) != 3 {
				continue
			}
			for k := 4; k < 6; k++ {
				dir := "FA-" + []string{"2D", "3D"}[k-4]
				w := fmt.Sprintf("50:00:09:73:%02x:%02x:%02x:%02x", a, f, k, 6+f)
				sw := ss[(a+k-3)%len(ss)]
				p := login(sw, w, 10+10*f)
				pid := fmt.Sprintf("%s:%d", dir, 6+f)
				arrIdx[id].Ports = append(arrIdx[id].Ports, unisphere.Port{ID: pid, WWPN: w})
				e.FE = append(e.FE, FEInfo{Array: id, ID: pid, Director: dir, Busy: 12 + 30*frac(pid+id)})
				pp[f] = append(pp[f], fePort{w, sw, p})
			}
		}
		arrayPorts[id] = pp
	}
	// UCS domains: one per 8 clusters.
	ucsDom := map[string]*ucs.Inventory{}

	devSeq := 0
	newDev := func(array, sg string, size int64, name string) string {
		devSeq++
		id := fmt.Sprintf("%05X", 0x00100+devSeq)
		naa := pmaxNAA(array, id, fmt.Sprintf("naa.60000970000%s5330%s", array[len(array)-7:], strings.ToLower(fmt.Sprintf("%010X", devSeq))))
		ai := arrIdx[array]
		ai.Volumes = append(ai.Volumes, unisphere.Volume{ID: id, Name: name, NAA: naa, SizeBytes: size, SGs: []string{sg}})
		return naa
	}
	e.pfInv = &powerflex.Inventory{Name: pfSystem, SystemID: pfSystemID, System: pfSystem, Version: SourceVersion("powerflex", pfSystem), Collected: time.Now()}
	e.pfSDC = map[string]string{}
	e.fab, e.swOf = fab, map[string]string{}
	type naZone struct {
		host, wwpn, sw string
		k, f           int
	}
	var naZones []naZone
	// newNA makes an ONTAP LUN; its NAA is 600a0980 + the hex of its serial.
	// vol: the FlexVol it sits in ("" = its own). Datastore LUNs share a volume six
	// at a time and a VM's RDMs share one, as on a real site (a volume QoS
	// policy is shared by every LUN in it: game days ask which one uses it up).
	newNA := func(name string, size int64, vol string) string {
		if vol == "" {
			vol = "vol_" + strings.ToLower(name)
		}
		l := NALun{Cluster: naCluster, SVM: naSVM, Volume: vol, LUN: strings.ToLower(name),
			Node: []string{"ntap-01-01", "ntap-01-02"}[h32(vol)%2], Serial: fmt.Sprintf("%x", fmt.Sprintf("80Kd%08X", h32(name))),
			Base: 0.3 + 0.5*frac(name), IOPS: 300 + 3000*frac(name+"i"), Delay: naNormalDelay}
		l.Aggr = "aggr1_" + strings.TrimPrefix(l.Node, naCluster+"-")
		l.Size = size
		e.NALuns = append(e.NALuns, l)
		return "naa.600a0980" + l.Serial
	}
	// newPF makes a PowerFlex volume in the ESXi pool; ESXi sees it as eui.<system id><volume id>.
	newPF := func(name string, size int64) string {
		if len(e.pfInv.Pools) == 0 {
			e.pfInv.Pools = append(e.pfInv.Pools, powerflex.Pool{ID: fmt.Sprintf("%016x", h32("SP_ESX")), Name: "SP_ESX"})
			e.PFPools = append(e.PFPools, PFPool{System: pfSystem, Name: "SP_ESX", IOPS: 40000})
		}
		vid := fmt.Sprintf("%08x%08x", h32("esx"), h32(name))
		e.pfInv.Volumes = append(e.pfInv.Volumes, powerflex.Volume{ID: vid, Name: "vol_" + strings.ToLower(name), SizeInKb: size >> 10, PoolID: e.pfInv.Pools[0].ID, VolumeType: "ThinProvisioned"})
		e.PFCaseVols = append(e.PFCaseVols, PFVolume{System: pfSystem, Pool: "SP_ESX", Name: "vol_" + strings.ToLower(name), Base: 0.5 + 0.6*frac(name), IOPS: 400 + 2500*frac(name+"i")})
		return "eui." + pfSystemID + vid
	}
	groups := map[string]*GroupInfo{}
	group := func(array, name string) *GroupInfo {
		k := array + "/" + name
		if g, ok := groups[k]; ok {
			return g
		}
		g := &GroupInfo{Array: array, Name: name, Base: 0.4 + 0.9*frac(k), IOPS: 800 + 30000*frac(k+"i")}
		groups[k] = g
		return g
	}

	vmCount := map[string]int{}
	hostSeq := 0
	// UCS domains: up to 8 clusters each (fewer in a small estate, so its
	// hosts still spread over its site's switches), never across sites (a new
	// domain starts at a site's first cluster).
	perDom := min(4, max(1, nClusters/12))
	domN, domClusters, domSite := 0, 0, -1
	siteDoms := map[int]int{}
	clusterSeq := map[string]int{}
	vmsLeft := sc.VMs
	for c := 0; c < nClusters; c++ {
		vcIdx := c * sc.VCenters / nClusters
		vc := vcName(vcIdx)
		var ex *kuparashit.Export
		if len(e.Exports) <= vcIdx {
			ex = &kuparashit.Export{VC: vc, ESX: map[string]kuparashit.Host{}, VMs: map[string]kuparashit.VM{}, DS: map[string]kuparashit.Datastore{}}
			e.Exports = append(e.Exports, ex)
		}
		ex = e.Exports[vcIdx]
		// Pick a workload by weight, stable per cluster index.
		pick := int(h32(fmt.Sprint("cl", c)) % uint32(totalWeight))
		if c < len(workloads) { // make sure every workload exists at least once
			pick = -1
		}
		w := workloads[0]
		if pick < 0 {
			w = workloads[c]
		} else {
			for _, x := range workloads {
				if pick < x.weight {
					w = x
					break
				}
				pick -= x.weight
			}
		}
		clusterSeq[w.cluster]++
		cluster := w.cluster
		if clusterSeq[w.cluster] > 1 {
			cluster = fmt.Sprintf("%s-%02d", w.cluster, clusterSeq[w.cluster])
		}
		array := e.arrayFor(c, vc) // one of its site's arrays (sites.go)
		if w.cluster == "PROD-ORA" || w.cluster == "ORA-RAC" {
			array = e.Arrays[0]
		}
		sg := w.sg
		if clusterSeq[w.cluster] > 1 {
			sg = fmt.Sprintf("%s_%02d", w.sg, clusterSeq[w.cluster])
		}
		plat := platformOf[w.cluster]
		var g *GroupInfo
		if plat == "" {
			g = group(array, sg)
		} else {
			array, g = "", &GroupInfo{}
		}
		// Datastores: 12 to 40 per cluster.
		nds := 12 + int(h32(cluster)%28)
		var dsNames, clusterLUNs []string
		for i := 1; i <= nds; i++ {
			name := fmt.Sprintf("%s%02d", w.dsPrefix, i)
			if clusterSeq[w.cluster] > 1 {
				name = fmt.Sprintf("%s%d_%02d", w.dsPrefix, clusterSeq[w.cluster], i)
			}
			size := int64(2+h32(name)%7) << 40
			var naa string
			switch plat {
			case "netapp":
				vol := fmt.Sprintf("vol_%s_g%d", strings.ToLower(strings.TrimSuffix(w.dsPrefix, "_")), (i-1)/6+1)
				if clusterSeq[w.cluster] > 1 {
					vol = fmt.Sprintf("vol_%s%d_g%d", strings.ToLower(strings.TrimSuffix(w.dsPrefix, "_")), clusterSeq[w.cluster], (i-1)/6+1)
				}
				naa = newNA(name, size, vol)
			case "powerflex":
				naa = newPF(name, size)
			default:
				naa = newDev(array, sg, size, name)
			}
			ds := datastore(naa, size)
			if c%5 != 4 { // most clusters keep their datastores in a datastore cluster (What if placement)
				ds.Cluster = "DSC-" + cluster
			}
			ex.DS[name] = ds
			dsNames = append(dsNames, name)
			clusterLUNs = append(clusterLUNs, naa)
		}
		// A few orphans per cluster: presented, used by nothing.
		for i := 0; i < int(h32(cluster+"o")%3) && plat == ""; i++ {
			clusterLUNs = append(clusterLUNs, newDev(array, sg, 500<<30, ""))
		}
		if s := vcSite(vc); domN == 0 || domClusters == perDom || s != domSite {
			domN, domClusters, domSite = domN+1, 0, s
		}
		domClusters++
		dom := fmt.Sprintf("ucs-dc%d", domN)
		if ucsDom[dom] == nil {
			ucsDom[dom] = &ucs.Inventory{Domain: dom, Source: "ucs-central", Version: "2.0(1q)", Collected: time.Now()}
			e.fiSite[dom] = vcSite(vc)
			e.fiSw[dom] = siteDoms[domSite] // the site's domains take its switches in turn
			siteDoms[domSite]++
			for _, side := range []string{"A", "B"} {
				for p := 1; p <= 8; p++ {
					ucsDom[dom].Uplinks = append(ucsDom[dom].Uplinks, ucs.Uplink{FI: side, Port: fmt.Sprintf("1/%d", 24+p), State: "up", PortChannel: map[string]string{"A": "10", "B": "20"}[side]})
				}
			}
			// Its FIs' F port-channels, before its hosts log in on them (fi.go).
			e.fiDomain(dom, ucsDom[dom], swNames, nextPort, loginOn)
		}
		// Hosts.
		var hosts []string
		for hn := 0; hn < perCluster && hostSeq < sc.Hosts; hn++ {
			hostSeq++
			name := fmt.Sprintf("esx-r%02d-%02d", hostSeq/16+1, hostSeq%16+1)
			var wwpns []string
			for k := 0; k < w.hbas; k++ {
				f := k % 2
				wwpn := fmt.Sprintf("20:00:00:25:b5:%02x:%02x:%02x", hostSeq/256, hostSeq%256, 0x10*f+k/2)
				wwpns = append(wwpns, wwpn)
				side := []string{"A", "B"}[f]
				ucsDom[dom].VHBAs = append(ucsDom[dom].VHBAs, ucs.VHBA{WWPN: wwpn, FI: side, Name: fmt.Sprintf("vmhba%d", k+2), Profile: "sp-" + name, Server: fmt.Sprintf("sys/chassis-%d/blade-%d", hn/8+1, hn%8+1)})
				// The vHBA's VSAN from its circuit (dcxVc vnet), the VSAN it logs in on.
				ucsDom[dom].VHBAs[len(ucsDom[dom].VHBAs)-1].VSAN, ucsDom[dom].VHBAs[len(ucsDom[dom].VHBAs)-1].VSANFrom = 10+10*f, "dcxVc vnet"
				if name == faultHost && f == 1 { // Fault: why it is logged out, its VSAN is not on the FI uplink (vhba_vsan_not_trunked)
					ucsDom[dom].VHBAs[len(ucsDom[dom].VHBAs)-1].VSAN = 30
				}
				// Fault: one host's fabric B HBA is logged out (single-fabric VMs).
				if name == faultHost && f == 1 {
					continue
				}
				// NPV: the vHBA's FDISC comes in on its FI's F port-channel
				// (no MDS port of its own), on the switch that port-channel
				// lands on: every zone keeps initiator and target on one switch.
				sw := e.fiSwitch(swNames[f], dom)
				hp := fmt.Sprintf("port-channel%d", 100+domNum(dom))
				loginOn(sw, hp, wwpn, 10+10*f)
				portOf[wwpn] = e.fiAt(dom, side).mdsPC
				e.swOf[wwpn] = sw
				// Fault: one HBA logged in but zoned nowhere.
				if name == unzonedHost && f == 0 {
					continue
				}
				if plat == "netapp" { // zoned to the ONTAP LIFs once they exist (below)
					naZones = append(naZones, naZone{name, wwpn, sw, k, f})
					continue
				}
				if plat == "powerflex" { // FC still zoned to the cluster's old array (boot LUNs, migration)
					array = e.arrayFor(c, vc)
				}
				// The array's ports on the host's switch (no ISLs: docs/demo.md):
				// two of them where it has more, taken in turn.
				var ap []fePort
				for _, x := range arrayPorts[array][f] {
					if x.sw == sw {
						ap = append(ap, x)
					}
				}
				if len(ap) == 0 { // no port on this switch (an array of another site): any of its fabric
					ap = arrayPorts[array][f]
				}
				if len(ap) > 2 {
					t := (hostSeq + k/2) % (len(ap) / 2)
					ap = ap[t*2 : t*2+2]
				}
				members := []string{wwpn}
				for _, x := range ap {
					members = append(members, x.wwpn)
				}
				fab[sw].Zones = append(fab[sw].Zones, mds.Zone{VSAN: 10 + 10*f, Zoneset: "zs_" + strings.ToLower(fab[sw].Fabric),
					Name:    fmt.Sprintf("z_%s_hba%d_%s", name, k, array[len(array)-4:]),
					Members: members})
				if analyticsSwitch(sw) {
					for _, tp := range ap {
						key := wwpn + tp.wwpn
						e.Flows = append(e.Flows, FlowInfo{Switch: sw, Fabric: fab[sw].Fabric, Port: hp, VSAN: 10 + 10*f,
							Init: fcids[wwpn], Tgt: fcids[tp.wwpn], Array: array, Group: g.Name, Key: key, IOPS: 150 + 900*frac(key+"io")})
					}
				}
			}
			if plat == "powerflex" {
				array = ""
				key := vc + "/" + name
				e.pfSDC[key] = fmt.Sprintf("%016x", h32(key))
				e.pfInv.SDCs = append(e.pfInv.SDCs, powerflex.SDC{ID: e.pfSDC[key], Name: name, IP: fmt.Sprintf("10.40.%d.%d", h32(key)%250, h32(key+"i")%250), OS: "ESXi", State: "Connected", Version: sdcVersion(pfSystem)})
			}
			ex.ESX[name] = kuparashit.Host{PWWNs: wwpns, LUNs: append([]string(nil), clusterLUNs...), Cluster: cluster, FI: dom, VC: vc}
			e.fiHosts[dom] = append(e.fiHosts[dom], vc+"/"+name)
			hosts = append(hosts, name)
		}
		if len(hosts) == 0 {
			break
		}
		// VMs: spread what is left over the clusters left.
		clustersLeft := nClusters - c
		n := vmsLeft / clustersLeft
		vmsLeft -= n
		// RDM sets shared by 2 to 4 VMs (RAC nodes, failover clusters).
		var rdmSet []string
		shareLeft := 0
		for i := 0; i < n; i++ {
			vmCount[w.vmPrefix]++
			vmName := fmt.Sprintf(w.vmFmt, vmCount[w.vmPrefix])
			host := hosts[i%len(hosts)]
			ds := dsNames[i%len(dsNames)]
			vm := kuparashit.VM{Hostname: host, Datastore: ds}
			if w.rdmMax > 0 {
				if shareLeft == 0 {
					k := w.rdmMin + int(h32(vmName)%uint32(w.rdmMax-w.rdmMin+1))
					rdmSet = nil
					// A set shared by several VMs is named after all of them
					// (na-sql-01-03_rdm01): named after the first alone, the
					// third VM's page read "na-sql-01_rdm01" as if it were another VM's disk.
					share := 1 + int(h32(vmName+"s")%3)
					setName := vmName
					if last := min(i+share, n) - 1; last > i {
						setName = vmName + "-" + strings.TrimPrefix(fmt.Sprintf(w.vmFmt, vmCount[w.vmPrefix]+last-i), w.vmPrefix)
					}
					// A host sees at most esxDemoLUNs LUNs (under 85% of the ESXi
					// maximum of 1,024): past it the cluster's next VMs get no
					// RDMs, as a site would put them on another cluster.
					if len(ex.ESX[hosts[0]].LUNs)+k > esxDemoLUNs {
						k = 0
					}
					for j := 0; j < k; j++ {
						size, rname := int64(100+h32(vmName+fmt.Sprint(j))%900)<<30, fmt.Sprintf("%s_rdm%02d", setName, j+1)
						if plat == "netapp" {
							rdmSet = append(rdmSet, newNA(rname, size, "vol_"+strings.ToLower(setName)+"_rdm"))
							continue
						}
						rsg := sg + "_RDM"
						group(array, rsg)
						rdmSet = append(rdmSet, newDev(array, rsg, size, rname))
					}
					shareLeft = share
					// The new devices must be visible to every host in the cluster.
					for _, hn := range hosts {
						hh := ex.ESX[hn]
						hh.LUNs = append(hh.LUNs, rdmSet...)
						ex.ESX[hn] = hh
					}
				}
				shareLeft--
				vm.NAAs = rdmSet
			}
			ex.VMs[vmName] = vm
			e.VMs = append(e.VMs, VMInfo{VC: vc, Name: vmName, Cluster: cluster, Host: host, Array: array, Group: g.Name, RDMs: len(vm.NAAs),
				Base: 0.6 + 1.2*frac(vmName), IOPS: 40 + 3000*frac(vmName+"i")*frac(vmName+"j")})
		}
	}
	// Fault: a stale RDM that no host sees.
	if ex := e.Exports[len(e.Exports)-1]; len(ex.ESX) > 0 {
		host := sortedKeys(ex.ESX)[0]
		ds := sortedKeys(ex.DS)[0]
		ex.VMs["legacy-app01"] = kuparashit.VM{Hostname: host, Datastore: ds, NAAs: []string{"naa.60000970000197900412533030303030"}}
		e.VMs = append(e.VMs, VMInfo{VC: ex.VC, Name: "legacy-app01", Base: 1.1, IOPS: 60})
	}
	e.DataDiskVC = dataDisks(e)
	// ONTAP FC LIFs: two per fabric, logged in after every other port so the
	// rest of the fabric keeps its ports and FCIDs. All on the switch the
	// NetApp hosts (NA-SQL) log in on, so their zones need no ISL; the ONTAP
	// diagnosis cases pick hosts on it too (e.naSw, cases.go).
	for f := 0; f < 2; f++ {
		e.naSw[f] = swNames[f][0]
		for _, z := range naZones {
			if z.f == f {
				e.naSw[f] = z.sw
				break
			}
		}
		for k := 0; k < 2; k++ {
			wwpn := fmt.Sprintf("20:%02x:00:a0:98:6e:%02x:%02x", 1+k, 0x10*f, 0x40+k)
			login(e.naSw[f], wwpn, 10+10*f)
			e.naLIFs[f] = append(e.naLIFs[f], wwpn)
		}
		for k := 0; k < 2; k++ {
			e.naPortLIF[f][k] = fmt.Sprintf("20:%02x:00:a0:98:6e:%02x:%02x", 4+k, 0x10*f, 0x44+k)
			login(e.naSw[f], e.naPortLIF[f][k], 10+10*f)
		}
		e.naFabLIF[f] = fmt.Sprintf("20:03:00:a0:98:6e:%02x:42", 0x10*f)
		login(e.naSw[f], e.naFabLIF[f], 10+10*f)
		// The cluster is cabled to every switch of its site (no ISLs): a
		// pair of LIFs on each other one, for the ONTAP cases' hosts there.
		e.naLIFsAt[f] = map[string][]string{e.naSw[f]: e.naLIFs[f]}
		j := 0
		for si := range Sites {
			ss := siteSwitches(swNames[f], si)
			if !slices.Contains(ss, e.naSw[f]) {
				continue
			}
			for _, sw := range ss {
				if sw == e.naSw[f] {
					continue
				}
				for k := 0; k < 2; k++ {
					wwpn := fmt.Sprintf("20:%02x:00:a0:98:6e:%02x:%02x", 6+j, 0x10*f, 0x46+j)
					login(sw, wwpn, 10+10*f)
					e.naLIFsAt[f][sw] = append(e.naLIFsAt[f][sw], wwpn)
					e.naMoreLIF[f] = append(e.naMoreLIF[f], wwpn)
					j++
				}
			}
		}
	}
	for _, z := range naZones {
		e.zoneNetApp(z.host, z.wwpn, z.sw, z.k, z.f)
	}
	// PowerFlex datastores are mapped to every SDC of their cluster.
	sdcs := make([]string, 0, len(e.pfInv.SDCs))
	for _, x := range e.pfInv.SDCs {
		sdcs = append(sdcs, x.ID)
	}
	for i := range e.pfInv.Volumes {
		e.pfInv.Volumes[i].SDCs = sdcs
	}
	// OpenShift after every VMware device, so their NAAs stay the same.
	e.openShift(sc, newDev, group)
	e.ocpNodeCases() // node paths, multipath, attachments and the PV causes (cases_ocp.go)
	for _, inv := range invs {
		e.Inputs.PowerMax = append(e.Inputs.PowerMax, inv)
	}
	// No ISL mesh: the site has none (FIs in NPV, every zone on one switch).
	// One pair is kept for the busy-ISL noisy-neighbour case alone
	// (neighbours.go, docs/demo.md): mds-b-01 and mds-b-02, joined by
	// port-channel1 and port-channel2, "show topology" read on every switch.
	e.islPair = [2]string{swNames[1][0], swNames[1][1]}
	// maof has no ISLs, as at Gilad's site: with fn's hosts in the estate the
	// pair is fn's fabric B switches (small test estates have no fn hosts).
	if fnHosts := slices.Contains(slices.Collect(maps.Values(e.fiSite)), 1); fnHosts && len(swNames[1]) >= 5 {
		e.islPair = [2]string{swNames[1][3], swNames[1][4]}
	}
	for j, n := range e.islPair {
		peer := e.islPair[1-j]
		for i := 1; i <= 2; i++ {
			pc := fmt.Sprintf("port-channel%d", i)
			fab[n].Ports = append(fab[n].Ports, mds.Port{Name: pc, VSAN: 1, State: "up", Mode: "E", Speed: "128G"})
			e.Ports = append(e.Ports, PortInfo{Switch: n, Fabric: fab[n].Fabric, Port: pc})
			e.addPCMembers(fab[n], pc, i)
			fab[n].ISLs = append(fab[n].ISLs, mds.ISLPeer{Port: pc, VSAN: 20, PeerPort: pc, PeerDomain: swDomain[peer], PeerName: peer})
		}
	}
	for _, n := range e.MDS {
		fab[n].ISLsRead = true
	}
	fiPinned(ucsDom)
	for _, n := range e.MDS {
		if !analyticsSwitch(n) {
			fab[n].AnalyticsNote = "SAN Analytics is not enabled (the switch refused the analytics query)"
		}
		e.Inputs.Fabric = append(e.Inputs.Fabric, fab[n])
	}
	for _, k := range sortedKeys(ucsDom) {
		e.Inputs.UCS = append(e.Inputs.UCS, ucsDom[k])
	}
	for _, k := range sortedKeys(groups) {
		e.Groups = append(e.Groups, *groups[k])
	}
	e.hotspots(portOf)
	e.fiCases(portOf)
	e.permanentFaults() // the background port faults, off every case's FI (permanent.go)
	e.slowHBA = e.pickSlowHBA()
	e.npvDrainCase() // a slow drainer behind one free domain's FI-A port-channel, picked last (npv.go)
	e.pcMemberLoad()
	e.versions(portOf)
	e.netappVolumes()
	e.netappHealthCases() // LUN volumes that fill, an overcommitted aggregate (netapp_health.go)
	e.replication()
	e.idleVolumes()
	e.reclaimCases()
	e.migrationCase() // migration tracker and decommission check (migration.go)
	e.ontapInventory()
	e.pmaxMasking()   // masking views, port and initiator groups (pmax_masking.go)
	e.zoneMaskCases() // zoned vs masked health check cases (zonemask.go)
	e.smartZones()    // smart zoning roles, fcalias names and their planted mistakes (smartzones.go)
	e.emsCases()
	e.fillMultipath()
	e.Inputs.EMS = e.EMSEvents(time.Now())
	e.pfNodes()
	e.finCase()
	e.portNormCases() // ports off their hour-of-week normal (portnorms.go)
	e.nvmeCases()     // NVMe/TCP to PowerMax and NVMe/FC to ONTAP (nvme.go)
	e.dellGapCases()  // masking, SRDF modes, PowerFlex MDM/SDS/disk states (dellgaps.go)
	e.pfRiskCases()   // PowerFlex pool settings, SDS maintenance type, SRDF/Metro witness (cases_pflex_risk.go)
	e.vsphereFacts()
	e.dupFLOGICase() // one vHBA WWPN on two domains' port-channels (pcdup.go)
	for _, a := range e.Arrays {
		t := float64(400+int(h32(a)%600)) * (1 << 40)
		used := t * (0.45 + 0.45*frac(a+"u"))
		e.SRPs = append(e.SRPs, SRPInfo{Array: a, Name: "SRP_1", Total: t, Used: used, Subscribed: used * (1.3 + frac(a+"s")), PerDay: t * 0.0008 * (0.2 + 2*frac(a+"g"))})
	}
	// The pmax-srp-full case's array (cases_arrays.go).
	e.fillSRPs()

	e.configs(time.Now()) // after the zones: the configs list them
	e.Inputs.Sites = SiteRules()
	return e
}

const (
	faultHost   = "esx-r07-15" // fabric B HBA logged out
	unzonedHost = "esx-r12-03" // fabric A HBA in no zone
)

// hotspots sets the incidents the screenshots show: one storage group at its
// write-pending limit (its VMs slow), a second one slower than normal, the
// nightly backup and VDI boot patterns, a CRC-error port and some busy ports.
func (e *Estate) hotspots(portOf map[string]int) {
	// The Oracle groups are slow because the array's front end is saturated by
	// an RMAN backup on the RAC group next to them; SQL is held back by its
	// host I/O limit.
	hot := map[string]float64{"SG_ORA_PROD": 9.7, "SG_ORA_PROD_RDM": 6.2, "SG_SQL_PRD_RDM": 4.6, "SG_ORA_RAC": 2.4, "SG_OCP_PROD02": 5.8}
	ora := e.Arrays[0]
	for i := range e.Groups {
		g := &e.Groups[i]
		if v, ok := hot[g.Name]; ok {
			g.Hot = v
		} else if g.Array == ora {
			g.Hot = 1.2 // everything on the saturated array is a little slower
		}
		switch g.Name {
		case "SG_ORA_RAC":
			g.IOPSx, g.IOPS = 3.2, max(g.IOPS, 9000)
			g.Lead = 600 // the RMAN backup starts 10 minutes before its neighbours slow down
		case "SG_SQL_PRD_RDM":
			g.IOLimit = 48
		}
		switch {
		case strings.HasPrefix(g.Name, "SG_BACKUP"):
			g.Pattern = "backup"
		case strings.HasPrefix(g.Name, "SG_VDI"):
			g.Pattern = "boot"
		case strings.HasPrefix(g.Name, "SG_WEB"):
			g.Pattern = "day"
		}
	}
	gHot := map[string]float64{}
	for _, g := range e.Groups {
		gHot[g.Array+"/"+g.Name] = g.Hot
	}
	for i := range e.VMs {
		v := &e.VMs[i]
		// A VM on a slow group sees the group's latency plus a little host time.
		if h := gHot[v.Array+"/"+v.Group]; h > 0 {
			v.Hot = h + 0.2 + 0.6*frac(v.Name+"h")
		}
		if h := gHot[v.Array+"/"+v.Group+"_RDM"]; h > 0 && v.RDMs > 0 {
			v.Hot = max(v.Hot, h+0.2+0.6*frac(v.Name+"r"))
		}
	}
	for i := range e.FE {
		if e.FE[i].Array == ora {
			e.FE[i].Hot = 50 + 15*frac(e.FE[i].ID)
		}
	}
	fiPort := map[int]bool{} // the FIs' F port-channels and members: their load is the FI's (fiNormal)
	for _, fi := range e.FIs {
		fiPort[fi.mdsPC] = true
		for _, u := range fi.Ports {
			fiPort[u.mds] = true
		}
	}
	for i := range e.Ports {
		p := &e.Ports[i]
		p.Util = 0.05 + 0.5*frac(p.Switch+p.Port)
		if fiPort[i] {
			continue
		}
		if frac(p.Switch+p.Port+"busy") > 0.985 {
			p.Util = 0.72 + 0.2*frac(p.Port)
		}
		if p.Util >= 0.85 {
			p.TxWait = 0.06 // near line rate: frames queue for credits
		}
	}
	e.fiNormal()
	vmIdx := map[string]int{}
	for i, v := range e.VMs {
		vmIdx[v.Name] = i
	}
	exp := map[string]*kuparashit.Export{}
	for _, x := range e.Exports {
		exp[x.VC] = x
	}
	add := func(vm, cause, story string) *VMInfo {
		i, ok := vmIdx[vm]
		if !ok {
			return nil
		}
		v := &e.VMs[i]
		e.Scenarios = append(e.Scenarios, Scenario{VC: v.VC, VM: vm, Cause: cause, Story: story})
		return v
	}
	add("ora-prod-db71", "pmax-fe-director", "Array front end saturated by the RMAN backup on SG_ORA_RAC")
	for _, v := range e.VMs {
		if v.Group == "SG_SQL_PRD" && v.RDMs > 0 {
			add(v.Name, "pmax-io-limit", "Storage group held back by its host I/O limit")
			break
		}
	}
	// Host or guest: one VM is slow and nothing on its SAN path is.
	if v := add("web-017", "host-guest", "Delay inside the host or guest; the SAN is clean"); v != nil {
		v.Hot = 11
	}
	add("vdi-a-0014", "clean", "Healthy")
	for i := range e.Ports {
		if p := &e.Ports[i]; strings.HasPrefix(p.Port, "fc") {
			p.RxDBm = -2.2 - 2.5*frac(p.Switch+p.Port+"rx")
		}
	}
	// One VM per root cause the diagnosis tells apart.
	flowHot := e.cases(portOf)
	e.islCase(portOf)
	for _, g := range e.Groups {
		gHot[g.Array+"/"+g.Name] = g.Hot
	}
	// Flows: the array's slowness shows on its groups' flows; flows through a
	// congested or erroring host port lose time in the fabric instead.
	bad := map[string]bool{}
	for _, p := range e.Ports {
		if p.Util >= 0.85 || p.CRC > 0 {
			bad[p.Switch+"|"+p.Port] = true
		}
	}
	// A flow that loses time on its own (the random draw below) is a
	// background fault: never on a case host's HBAs.
	caseInit := map[string]bool{}
	fcidOf := map[string]string{}
	for _, inv := range e.Inputs.Fabric {
		for _, l := range inv.Logins {
			fcidOf[l.WWPN] = l.FCID
		}
	}
	for _, sc := range e.Scenarios {
		if i, ok := vmIdx[sc.VM]; ok && e.VMs[i].VC == sc.VC {
			if x := exp[sc.VC]; x != nil {
				for _, w := range x.ESX[e.VMs[i].Host].PWWNs {
					caseInit[fcidOf[w]] = true
				}
			}
		}
	}
	for i := range e.Flows {
		f := &e.Flows[i]
		f.Hot = max(gHot[f.Array+"/"+f.Group], gHot[f.Array+"/"+f.Group+"_RDM"])
		if bad[f.Switch+"|"+f.Port] || frac(f.Key+"fab") > 0.996 && !caseInit[f.Init] {
			f.FabricMs = 5 + 7*frac(f.Key+"fm")
		}
		if x, ok := flowHot[f.Init]; ok {
			f.Hot, f.FabricMs = x[0], x[1]
		}
	}
	e.degradePath()
}

// zoneNetApp zones one host HBA with the ONTAP LIFs of its fabric.
func (e *Estate) zoneNetApp(host, wwpn, sw string, k, f int) {
	e.zoneLIFs(host, wwpn, sw, k, f, e.naLIFsAt[f][sw])
}

// loginTarget logs an array port (an ONTAP LIF) in on sw after the estate is built:
// next fc9/ port, next FCID, a port with its own load.
func (e *Estate) loginTarget(sw, wwpn string, vsan int, portOf map[string]int) {
	inv := e.fab[sw]
	n := 0
	for _, p := range inv.Ports {
		if strings.HasPrefix(p.Name, "fc9/") {
			n++
		}
	}
	dom := 1
	for i, m := range e.MDS {
		if m == sw {
			dom = i + 1
		}
	}
	p := fmt.Sprintf("fc9/%d", n+1)
	inv.Ports = append(inv.Ports, mds.Port{Name: p, VSAN: vsan, State: "up", Mode: "F", Speed: "32G"})
	inv.Logins = append(inv.Logins, mds.Login{Port: p, VSAN: vsan, FCID: fmt.Sprintf("0x%02x%04x", dom, 0x8000+len(inv.Logins)), WWPN: wwpn})
	e.Ports = append(e.Ports, PortInfo{Switch: sw, Fabric: inv.Fabric, Port: p, Util: 0.15 + 0.45*frac(wwpn)})
	portOf[wwpn] = len(e.Ports) - 1
}

// zoneLIFs zones one host HBA to the given ONTAP LIFs.
func (e *Estate) zoneLIFs(host, wwpn, sw string, k, f int, lifs []string) {
	inv := e.fab[sw]
	if inv == nil || len(lifs) == 0 || lifs[0] == "" {
		return
	}
	inv.Zones = append(inv.Zones, mds.Zone{VSAN: 10 + 10*f, Zoneset: "zs_" + strings.ToLower(inv.Fabric),
		Name: fmt.Sprintf("z_%s_hba%d_%s", host, k, naCluster), Members: append([]string{wwpn}, lifs...)})
}

func vcName(i int) string {
	names := []string{"vcsa-prod-01", "vcsa-prod-02", "vcsa-prod-03", "vcsa-prod-04", "vcsa-vdi-01", "vcsa-vdi-02", "vcsa-sap-01",
		"vcsa-db-01", "vcsa-db-02", "vcsa-gen-01", "vcsa-gen-02", "vcsa-web-01", "vcsa-dmz-01", "vcsa-dr-01"}
	if i < len(names) {
		return names[i]
	}
	return fmt.Sprintf("vcsa-%02d", i)
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// datastore builds a Datastore through JSON (its size type is unexported).
func datastore(naa string, size int64) kuparashit.Datastore {
	var d kuparashit.Datastore
	_ = json.Unmarshal([]byte(fmt.Sprintf(`{"naa":%q,"size":%d}`, naa, size)), &d)
	return d
}

// WearingPorts are the demo's optics forecast cases (docs/optics.md,
// Forecast), as indexes into Ports: Rx falling slowly (warning in about a
// month), Rx falling faster (warning in two weeks), Tx wearing out, an optic
// warming up, and a port whose CRC errors grow week over week. -1: none.
func (e *Estate) WearingPorts() (rxSlow, rxFast, tx, temp, crc int) {
	return e.wear[0], e.wear[1], e.wear[2], e.wear[3], e.wear[4]
}

// pmaxNAA is the NAA PowerMax gives device id of array (its serial, "53" and
// the device id's characters: device 014D6 ends ...3031344436), as the
// collector derives it, so a device id and its NAA read as the same device.
// fallback when the array or id does not fit that form.
func pmaxNAA(array, id, fallback string) string {
	if n := unisphere.DeriveNAA(array, id); n != "" {
		return n
	}
	return fallback
}
