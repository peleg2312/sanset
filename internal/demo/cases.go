package demo

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

// One demo VM per root cause the "Why is it slow" panel tells apart, on top
// of the original scenarios in hotspots. A picked VM keeps its own name, so
// nothing on the pages gives the cause away; e.Scenarios maps VM to cause
// (Scenario.Key is the case's own code) and docs/diagnosis.md lists them.
//
// Every case gets a VM no other case touches: host cases and switch-port
// cases a host of their own, array-wide cases an array of their own, storage
// group cases a group of their own.

// PFVolume is a PowerFlex volume a demo VM uses as an RDM.
type PFVolume struct {
	System, Pool, Name string
	Case               string // the diagnosis case's code (pf-volume, ...); "" outside the cases
	Base, Hot, IOPS    float64
	ReadFlat           bool // reads stay normal while writes slow (SDS-to-SDS network)
}

// PFPool is a PowerFlex storage pool with its rebuild and rebalance state.
type PFPool struct {
	System, Name                  string
	RebuildMBs, RebalanceMBs, Deg float64 // MB/s, MB/s, GB
	IOPS, IOPSx                   float64
	SlowSDS                       string  // SDS with a slow disk ("" = none)
	SlowMs                        float64 // that disk's extra latency
	SDSBase                       int     // its SDSs are sds-(SDSBase+1) to sds-(SDSBase+6) (pfnodes.go)
}

// NALun is an ONTAP LUN a demo VM uses as an RDM, as Harvest reports it.
type NALun struct {
	Cluster, SVM, Volume, LUN, Node, Aggr, Serial string
	Size                                          int64 // bytes (0: 500 GiB)
	Base, Hot, IOPS, IOPSx, RemotePct             float64
	Delay                                         map[string]float64 // delay center -> share of latency
	Partial                                       float64            // % of writes not 4 KB aligned during the incident
	FcpFull                                       float64            // FC target port 0e over its command limit, per second
	HotLIF                                        bool               // zoned to four LIFs of its own, the second of fabric B busy (lif_fc_b5), the others fine
	OwnLIF                                        bool               // zoned to its own LIF pair (fabric cases), on a host of its own
	SmartZone                                     bool               // smart zoning: each HBA in one zone with 8 LIFs on its own switch (4 on the LUN's node)
	Deep                                          string             // inside-the-node fault (cases_ontap_deep.go): the cause code without na-
	QoSMax                                        float64            // a fixed QoS policy's max IOPS on its volume (netapp_obj.go); -1: set from its IOPS
	FabPair                                       int                // with OwnLIF: a LIF pair of its own (e.naFabMore), 0: the shared fabric-case pair
}

// The neighbour volumes on the aggregate case's aggregate (aggr2_04): the
// batch volume that grew, and the two that slowed beside it.
const (
	naAggrNoisyVol = "vol_etl_01"
	naAggrDBVol    = "vol_crm_01"
	naAggrWebVol   = "vol_cms_01"
)

const (
	pfSystem   = "pflex-01"
	pfSystemID = "5f3a00c1d2e4b601"
	naCluster  = "ntap-01"
	naSVM      = "svm_esx"
)

// Harvest delay-center names (qos_detail resource) and the case each one makes.
var naDelayCases = []struct{ code, resource string }{
	{"throttle", "Throttle"}, {"qosmin", "QoS Min"}, {"disk", "Disk"}, {"suspend", "Suspend"},
	{"nvlog", "NVLog Mirroring"}, {"cluster", "Cluster"}, {"network", "Network"}, {"data", "Backend"},
	{"frontend", "Frontend"}, {"sync", "SM Sync"}, {"cloud", "Cloud"},
}

// The usual split of an ONTAP LUN's latency when nothing stands out.
var naNormalDelay = map[string]float64{"Network": 0.12, "Frontend": 0.1, "Backend": 0.25, "Disk": 0.28, "NVLog Mirroring": 0.15, "Cluster": 0.1}

type picker struct {
	e                     *Estate
	exp                   map[string]*kuparashit.Export
	portOf                map[string]int
	usedHost              map[string]bool
	shared                map[string]int
	usedArray, usedGroup  map[string]bool
	reservedArr, reserved map[string]bool // arrays and groups some case changes
	hostVMs               map[string][]int
	fcid                  map[string]string // wwpn -> FCID
	targets               map[string][]string
	flowHot               map[string][2]float64       // initiator FCID -> extra array ms, extra fabric ms
	onSw                  func(sw string, f int) bool // when set: the switches the host's HBAs may log in on (fabric f)
	// NPV: a fault "on the host's switch port" sits on its FI's F
	// port-channel, shared by every host of the UCS domain. Such a case
	// (fiFault set while it picks) takes a domain no other case uses, and
	// no later case picks a VM there.
	fiFault  bool
	domUsed  map[string]bool      // UCS domains with a case VM
	faultDom map[string]bool      // UCS domains whose FI carries a case's fault
	fiResv   map[string]bool      // UCS domains kept for the fiFault cases
	noisyTgt map[string]bool      // array ports (WWPN) a noisy neighbour fills: no later case is zoned to them
	accept   func(v *VMInfo) bool // when set: one more test a VM must pass
	skip     func(v *VMInfo) bool // when set: VMs a case may not take (cases_vmconf.go)
}

func (e *Estate) cases(portOf map[string]int) map[string][2]float64 {
	p := &picker{e: e, exp: map[string]*kuparashit.Export{}, portOf: portOf,
		usedHost: map[string]bool{}, shared: map[string]int{}, usedArray: map[string]bool{}, usedGroup: map[string]bool{},
		reservedArr: map[string]bool{e.Arrays[0]: true}, reserved: map[string]bool{},
		hostVMs: map[string][]int{}, fcid: map[string]string{}, targets: map[string][]string{}, flowHot: map[string][2]float64{},
		domUsed: map[string]bool{}, faultDom: map[string]bool{}, fiResv: map[string]bool{}, noisyTgt: map[string]bool{}}
	for _, x := range e.Exports {
		p.exp[x.VC] = x
	}
	for i, v := range e.VMs {
		p.hostVMs[v.VC+"/"+v.Host] = append(p.hostVMs[v.VC+"/"+v.Host], i)
	}
	for _, inv := range e.Inputs.Fabric {
		for _, l := range inv.Logins {
			p.fcid[l.WWPN] = l.FCID
		}
		for _, z := range inv.Zones {
			if len(z.Members) > 1 {
				p.targets[z.Members[0]] = append(p.targets[z.Members[0]], z.Members[1:]...)
			}
		}
	}
	// The original scenarios keep their hosts and groups to themselves.
	for _, sc := range e.Scenarios {
		for _, v := range e.VMs {
			if v.Name == sc.VM && v.VC == sc.VC {
				p.usedHost[v.VC+"/"+v.Host] = true
				p.reserved[v.Array+"/"+v.Group] = true
				p.domUsed[p.dom(&v)] = true
			}
		}
	}
	for _, g := range e.Groups {
		if g.Hot > 0 || g.IOLimit > 0 || g.Pattern != "" {
			p.reserved[g.Array+"/"+g.Name] = true
		}
	}
	// The fault host's UCS domain holds the permanent port faults (its FI-A
	// port-channel flaps, permanent.go): no case there.
	if d := e.faultHostDom(); d != "" {
		p.faultDom[d] = true
	}
	// Keep a few UCS domains for the cases on an FI's port-channel (each
	// needs a domain of its own): the last ones with general-purpose VMs.
	if doms := sortedKeys(e.fiHosts); len(doms) >= 8 {
		has := map[string]bool{}
		arrs := map[string]map[string]bool{} // domain -> the arrays of its VMs
		homes := map[string]int{}            // array -> domains with VMs on it
		for _, v := range e.VMs {
			d := p.dom(&v)
			if candidate(v.Name) && v.RDMs == 0 && v.Array != "" && v.Array != e.Arrays[0] {
				has[d] = true
			}
			if arrs[d] == nil {
				arrs[d] = map[string]bool{}
			}
			if v.Array != "" && !arrs[d][v.Array] {
				arrs[d][v.Array] = true
				homes[v.Array]++
			}
		}
		// A domain is kept only if every array it uses stays reachable in
		// another domain: the array-wide cases need them all.
		spare := func(d string) bool {
			for a := range arrs[d] {
				if homes[a] < 2 {
					return false
				}
			}
			return true
		}
		sort.Slice(doms, func(i, j int) bool { return domNum(doms[i]) > domNum(doms[j]) })
		n := 0
		for _, d := range doms {
			if has[d] && !p.domUsed[d] {
				n++
			}
		}
		// A third of the free ones, at most 5; at least 2 in a small estate
		// (the browser demo's 420 hosts), so the bad optic case has one too.
		keep := min(5, max(n/3, min(2, n)))
		// The small estate's extra domains are not taken from the domains
		// with general VMs on a PowerMax array whose VMs use 4 storage
		// groups or more: the game day "Nowhere to write" (pm-full-cache)
		// needs a quiet VM there (the 3 other groups are its root's
		// choices), and an FI fault case puts every VM of its domain on a
		// troubled path, where no simulated game may run. In the 400-host
		// game-day estate the second domain was the last such home.
		third := min(5, n/3)
		if n >= 20 { // the full estate: two more for the link cases on an FI's port-channel (cases_linkfab.go)
			keep, third = keep+2, third+2
		}
		gameHome := e.gameHomeDoms(p.dom)
		for _, d := range doms {
			if len(p.fiResv) >= third && gameHome[d] {
				continue
			}
			if len(p.fiResv) < keep && has[d] && !p.domUsed[d] && spare(d) {
				p.fiResv[d] = true
				for a := range arrs[d] {
					homes[a]--
				}
			}
		}
	}
	fe := map[string]int{} // array port WWPN -> index in e.FE
	for _, inv := range e.Inputs.PowerMax {
		for _, a := range inv.Arrays {
			for _, pt := range a.Ports {
				for i, f := range e.FE {
					if f.Array == a.Array && f.ID == pt.ID {
						fe[pt.WWPN] = i
					}
				}
			}
		}
	}
	group := func(v *VMInfo) *GroupInfo {
		for i := range e.Groups {
			if e.Groups[i].Array == v.Array && e.Groups[i].Name == v.Group {
				return &e.Groups[i]
			}
		}
		return nil
	}

	// PowerMax: array-wide first, so the other cases stay off those arrays.
	if v := p.pick("pmax-fe-port", "Front-end port past its limit while its director is not", "array", false); v != nil {
		for _, w := range p.targets[p.hbas(v)[1]] { // a fabric B target: the director's busy % comes from fabric A ports
			if i, ok := fe[w]; ok {
				e.FE[i].Hot = 62
				break
			}
		}
		group(v).Hot = 4.6
		v.Hot = 5.6
		// One port of the VM's several busy, the others fine: the per-port cause names it (portperf.go).
		e.Scenarios[len(e.Scenarios)-1].Cause = "port-one-of-n"
	}
	if v := p.pick("pmax-pool", "Array back end (pool) slow", "array", false); v != nil {
		e.SRPHot[v.Array] = 4.2
		group(v).Hot = 4.8
		v.Hot = 5.6
	}
	if v := p.pick("fab-slow-drain-array", "Slow drain on the switch port facing the array", "array", false); v != nil {
		if pi, ok := portOf[p.targets[p.hbas(v)[0]][0]]; ok {
			e.Ports[pi].TxWait = 0.14
		}
		v.Hot = 6.5
	}
	if v := p.pick("pmax-group-load", "Storage group slow because its own IOPS grew", "group", false); v != nil {
		g := group(v)
		g.Hot, g.IOPSx = 4.8, 2.6
		v.Hot = 5.6
	}
	if v := p.pick("pmax-group", "Storage group slow alone (snapshots, one hot LUN)", "group", false); v != nil {
		group(v).Hot = 5.3
		v.Hot = 5.8
	}
	if v := p.pick("pmax-few-devices", "A few LUNs slow while the group average is normal (SAN Analytics)", "host", true); v != nil {
		for _, w := range p.hbas(v) {
			p.flowHot[p.fcid[w]] = [2]float64{6.5, 0}
		}
		v.Hot = 7.4
	}

	// Fabric, host side: the whole host suffers.
	hostSlow := func(v *VMInfo, ms float64) {
		for _, i := range p.hostVMs[v.VC+"/"+v.Host] {
			e.VMs[i].Hot = ms + 2*frac(e.VMs[i].Name)
		}
	}
	// The host's fabric A switch-side hop: its FI's F port-channel (NPV).
	hostPC := func(v *VMInfo) int {
		if pi, ok := portOf[p.hbas(v)[0]]; ok {
			return pi
		}
		return -1
	}
	if v := p.pick("fab-between", "Time lost between host and array that no port shows (ISLs)", "host", true); v != nil {
		for _, w := range p.hbas(v) {
			p.flowHot[p.fcid[w]] = [2]float64{0, 6}
		}
		hostSlow(v, 6.5)
	}

	// Host.
	if v := p.pick("host-wide", "Many VMs on one host slow, SAN clean (host HBA, driver, queues)", "host", false); v != nil {
		hostSlow(v, 6)
	}
	if v := p.pick("host-queue", "VM queues more I/O than its virtual disks take", "host", false); v != nil {
		v.Hot, v.OIO = 9, 96
	}
	if v := p.pick("host-cpu", "VM waits for CPU (CPU ready)", "host", false); v != nil {
		v.Hot, v.Ready = 7, 14
	}
	if v := p.pick("host-psp-not-rr", "Host sends the VM's LUN I/O down one path (MRU, not Round Robin)", "host", false); v != nil {
		v.Hot = 6.5
		if e.mpHost == nil {
			e.mpHost = map[string]kuparashit.PathInfo{}
		}
		e.mpHost[v.VC+"/"+v.Host] = mpMRU
	}
	// Peer outlier (docs/outliers.md): a host with two VMs left on it, both
	// slow, while the 15 other hosts on the same storage group are fine. Too
	// few VMs to say "many on this host", but against its peers it stands out.
	if v := p.pick("host-peer-outlier", "Host far slower than the other hosts on the same storage group", "host", false); v != nil {
		p.peerOutlier(v)
	}

	// PowerFlex: one pool per case, one volume per VM.
	pf := e.pfInv
	if pf == nil {
		pf = &powerflex.Inventory{Name: pfSystem, SystemID: pfSystemID, System: pfSystem, Version: SourceVersion("powerflex", pfSystem), Collected: time.Now()}
	}
	sdc := e.pfSDC
	if sdc == nil {
		sdc = map[string]string{}
	}
	pfCase := func(code, story string, pool PFPool, hot float64) *VMInfo {
		v := p.pick(code, story, "shared", false)
		if v == nil {
			return nil
		}
		pool.System = pfSystem
		pool.Name = fmt.Sprintf("SP_%02d", len(e.PFPools)+1) // neutral: SP_02 and up (SP_ESX is the first)
		pool.IOPS = 20000 + 30000*frac(code)
		e.PFPools = append(e.PFPools, pool)
		pid := fmt.Sprintf("%016x", h32(pool.Name))
		pf.Pools = append(pf.Pools, powerflex.Pool{ID: pid, Name: pool.Name})
		vid := fmt.Sprintf("%08x%08x", h32(code), h32(v.Name))
		vol := PFVolume{System: pfSystem, Pool: pool.Name, Case: code, Name: "vol_" + v.Name, Base: 0.5 + 0.5*frac(v.Name), Hot: hot, IOPS: 800 + 2000*frac(vid)}
		e.PFCaseVols = append(e.PFCaseVols, vol)
		key := v.VC + "/" + v.Host
		if sdc[key] == "" {
			sdc[key] = fmt.Sprintf("%016x", h32(key))
			pf.SDCs = append(pf.SDCs, powerflex.SDC{ID: sdc[key], Name: v.Host, IP: fmt.Sprintf("10.40.%d.%d", h32(key)%250, h32(key+"i")%250), OS: "ESXi", State: "Connected", Version: sdcVersion(pfSystem)})
		}
		pf.Volumes = append(pf.Volumes, powerflex.Volume{ID: vid, Name: vol.Name, SizeInKb: 2 << 30, PoolID: pid, VolumeType: "ThinProvisioned", SDCs: []string{sdc[key]}})
		p.addRDM(v, "eui."+pfSystemID+vid)
		v.Hot = hot + 0.4
		return v
	}
	pfCase("pf-rebuild", "PowerFlex rebuilding after a disk or node failure", PFPool{RebuildMBs: 180, Deg: 420}, 7.5)
	pfCase("pf-degraded", "PowerFlex pool degraded, rebuild not running", PFPool{Deg: 900}, 5.5)
	pfCase("pf-rebalance", "PowerFlex rebalancing after a node was added", PFPool{RebalanceMBs: 340}, 5)
	pfCase("pf-disk", "One slow disk in a PowerFlex pool", PFPool{SlowSDS: "sds-03", SlowMs: 36}, 8)
	pfCase("pf-pool-load", "PowerFlex pool busier than usual", PFPool{IOPSx: 2.5}, 5)
	pfCase("pf-volume", "PowerFlex volume slow, pool and disks fine (SDC-SDS network, SDS CPU)", PFPool{}, 6)
	if v := pfCase("pf-sds-network", "PowerFlex writes slow, reads normal: the SDS-to-SDS (mirror) network", PFPool{}, 5.5); v != nil {
		e.PFCaseVols[len(e.PFCaseVols)-1].ReadFlat = true
		v.ReadFlat = true
	}
	// PowerFlex settings and maintenance (cases_pflex_risk.go): a volume at its
	// host's mapping limit, a rebuild with no limit on its I/O, an SDS in
	// instant maintenance (its pool moves to a domain of its own there).
	pfCase("pf-volume-limit", "PowerFlex volume held at its mapping's IOPS limit for its host", PFPool{}, 6)
	pfCase("pf-rebuild-unthrottled", "PowerFlex rebuild with its I/O priority left at unlimited", PFPool{RebuildMBs: 220, Deg: 300}, 7.5)
	pfCase("pf-sds-maintenance", "PowerFlex SDS of the pool in instant maintenance", PFPool{}, 6)
	// Per-SDC I/O limits (docs/powerflex.md "Volume limits per host"): the
	// slow-volume case's host is capped at its usual IOPS (near limit
	// on the VM page), the slow-disk case's host has room; the rest send no
	// limit fields (not known), as some gateway versions do.
	// By case code: the pools carry neutral names (SP_02 and up).
	pfLimit := func(code string, iopsX, mbpsX float64) {
		for _, cv := range e.PFCaseVols {
			if cv.Case != code {
				continue
			}
			for i := range pf.Volumes {
				if v := &pf.Volumes[i]; v.Name == cv.Name && len(v.SDCs) == 1 {
					iops, mbps := int64(math.Round(cv.IOPS*iopsX/100))*100, int64(math.Ceil(cv.IOPS/64*mbpsX))
					v.Limits = map[string]powerflex.SDCLimit{v.SDCs[0]: {IOPS: &iops, MBps: &mbps}}
				}
			}
		}
	}
	pfLimit("pf-volume", 10, 10) // room: since pf-volume-limit, a volume at its cap is that cause
	pfLimit("pf-disk", 10, 10)
	pfLimit("pf-volume-limit", 0.85, 10) // the volume runs at its cap
	if len(pf.Volumes) > 0 {
		e.Inputs.PowerFlex = append(e.Inputs.PowerFlex, pf)
	}

	// ONTAP: one volume and LUN per case.
	naZoned := map[string]bool{}
	naSeq := 0
	e.naCaseVol = map[string]string{}
	naCase := func(code, story string, l NALun) *VMInfo {
		scope := "shared"
		if l.OwnLIF || l.HotLIF || l.SmartZone {
			scope = "host"
		}
		// The host must log in where its LIFs do (no ISLs): the case LIFs on
		// naSw, the shared ones on every switch of the cluster's site.
		p.onSw = func(sw string, f int) bool {
			if l.OwnLIF || l.HotLIF {
				return sw == e.naSw[f]
			}
			return l.SmartZone || len(e.naLIFsAt[f][sw]) > 0
		}
		v := p.pick("na-"+code, story, scope, false)
		p.onSw = nil
		if v == nil {
			return nil
		}
		l.Cluster, l.SVM = naCluster, naSVM
		// Neutral names, numbered in the order the cases are made (vol_esx_31
		// and up): the code stays in e.Scenarios.
		naSeq++
		l.Volume, l.LUN = fmt.Sprintf("vol_esx_%02d", 30+naSeq), fmt.Sprintf("esx_%02d_01", 30+naSeq)
		e.naCaseVol[code] = l.Volume
		if l.Node == "" {
			l.Node = []string{"ntap-01-01", "ntap-01-02"}[h32(code)%2]
		}
		l.Aggr = "aggr1_" + strings.TrimPrefix(l.Node, naCluster+"-")
		if code == "aggr" {
			l.Aggr = "aggr2_" + strings.TrimPrefix(l.Node, naCluster+"-")
		}
		if code == "lun-load" { // its own growth is a busy volume: kept off the other cases' aggregate
			l.Aggr = "aggr3_" + strings.TrimPrefix(l.Node, naCluster+"-")
		}
		l.Serial = fmt.Sprintf("%x", fmt.Sprintf("80Kq%08X", h32(code)))
		l.Base, l.IOPS = 0.3+0.4*frac(code), 1500+4000*frac(code+"i")
		if l.QoSMax < 0 { // the policy holds it well under its usual load
			l.QoSMax = math.Round(l.IOPS*0.45/100) * 100
		}
		if l.Delay == nil {
			l.Delay = naNormalDelay
		}
		e.NALuns = append(e.NALuns, l)
		p.addRDM(v, "naa.600a0980"+l.Serial)
		if l.SmartZone { // one zone per HBA: the HBA and 8 LIFs, all logged in on the HBA's switch
			for k, w := range p.hbas(v) {
				f := k % 2
				if len(e.naSmartLIF[f]) == 0 {
					for j := 0; j < 8; j++ {
						lw := fmt.Sprintf("20:%02x:00:a0:98:6e:%02x:%02x", 0x10+j, 0x10*f, 0x50+j)
						e.loginTarget(e.swOf[w], lw, 10+10*f, portOf)
						e.naSmartLIF[f] = append(e.naSmartLIF[f], lw)
					}
				}
				e.zoneLIFs(v.Host, w, e.swOf[w], k, f, e.naSmartLIF[f])
			}
		} else if l.HotLIF { // four LIFs of its own, one busy
			for k, w := range p.hbas(v) {
				e.zoneLIFs(v.Host, w, e.swOf[w], k, k%2, e.naPortLIF[k%2][:])
			}
		} else if l.OwnLIF && l.FabPair > 0 { // a pair of its own, logged in now on the HBAs' switches
			pair := [2]string{}
			for k, w := range p.hbas(v) {
				f := k % 2
				if pair[f] == "" {
					pair[f] = fmt.Sprintf("20:%02x:00:a0:98:6e:%02x:%02x", 0x30+l.FabPair, 0x10*f, 0x60+l.FabPair)
					e.loginTarget(e.swOf[w], pair[f], 10+10*f, portOf)
				}
				e.zoneLIFs(v.Host, w, e.swOf[w], k, f, pair[f:f+1])
			}
			e.naFabMore = append(e.naFabMore, pair)
		} else if l.OwnLIF { // its own LIFs, so a fault on their switch ports touches this VM only
			for k, w := range p.hbas(v) {
				e.zoneLIFs(v.Host, w, e.swOf[w], k, k%2, e.naFabLIF[k%2:k%2+1])
			}
		} else if hk := v.VC + "/" + v.Host; !naZoned[hk] { // the host reaches the LUN through the ONTAP LIFs
			naZoned[hk] = true
			for k, w := range p.hbas(v) {
				e.zoneNetApp(v.Host, w, e.swOf[w], k, k%2)
			}
		}
		v.Hot = l.Hot + 0.4
		return v
	}
	for _, dc := range naDelayCases {
		d := map[string]float64{dc.resource: 0.75}
		for k, x := range naNormalDelay {
			if k != dc.resource {
				d[k] = x * 0.25 / 1.0
			}
		}
		l := NALun{Hot: 5.5 + 2*frac(dc.code), Delay: d}
		if dc.code == "throttle" {
			l.QoSMax = -1
		}
		naCase(dc.code, "ONTAP spends the time in "+dc.resource, l)
	}
	naCase("node", "ONTAP node past its optimal point (headroom)", NALun{Hot: 6, Node: "ntap-01-03"})
	if naCase("aggr", "ONTAP aggregate past its optimal point (headroom)", NALun{Hot: 5.5, Node: "ntap-01-04"}) != nil {
		sc := &e.Scenarios[len(e.Scenarios)-1]
		sc.Cause, sc.SideEffects = "na-neighbour", []string{"na-aggr"} // the jump fills the aggregate
	}
	// Noisy neighbours on that aggregate: a batch volume grew 4x into it and
	// a database and a web volume slowed beside it (no VM on either: the page reads
	// Harvest only). The volume pages show the batch volume's jump, so the VM's
	// answer is that neighbour, with the aggregate past its optimal point beside it.
	for _, x := range []struct {
		code, name string
		hot, iops  float64
		x          float64
	}{{"aggr_batch", "etl_01", 0, 3500, 4}, {"aggr_db", "crm_01", 6, 1800, 0}, {"aggr_web", "cms_01", 7, 900, 0}} {
		e.NALuns = append(e.NALuns, NALun{Cluster: naCluster, SVM: naSVM, Volume: "vol_" + x.name, LUN: x.name + "_01", Node: "ntap-01-04", Aggr: "aggr2_04",
			Serial: fmt.Sprintf("%x", fmt.Sprintf("80Kq%08X", h32(x.code))), Base: 0.4, Hot: x.hot, IOPS: x.iops, IOPSx: x.x, Delay: naNormalDelay})
	}
	naCase("indirect", "I/O to the ONTAP node that does not own the LUN (ALUA)", NALun{Hot: 5, RemotePct: 45})
	naCase("lun-load", "ONTAP LUN slow because its own IOPS grew", NALun{Hot: 5, IOPSx: 2.6})
	naCase("lun", "ONTAP LUN slow, node and aggregate fine", NALun{Hot: 5.5})
	// No delay-center data for the volume (Harvest WorkloadDetail off).
	naCase("lun-nodetail", "ONTAP LUN slow, no delay-center data from Harvest", NALun{Hot: 5.5, Delay: map[string]float64{}})
	naCase("fcp-port", "ONTAP FC target port out of command slots (queue full)", NALun{Hot: 5.5, Node: "ntap-01-05", FcpFull: 40})
	naCase("misaligned", "ONTAP LUN gets writes not aligned to 4 KB", NALun{Hot: 5, Partial: 45})
	// Its volume filled up when the incident started: ONTAP logged wafl.vol.full (EMS, ems.go).
	naCase("ems-space", "NetApp volume full: ONTAP logged wafl.vol.full (EMS)", NALun{Hot: 6, Node: "ntap-01-06"})
	// NetApp over the fabric: slow drain on the switch port facing an ONTAP
	// LIF. ONTAP's own split puts the time in "network"; the switch port names it.
	netDelay := map[string]float64{"Network": 0.75, "Frontend": 0.05, "Backend": 0.05, "Disk": 0.1}
	if v := naCase("fab-slow-drain", "Slow drain on the switch port facing a NetApp LIF", NALun{Hot: 5.5, Delay: netDelay, OwnLIF: true}); v != nil {
		if pi, ok := p.portOf[e.naFabLIF[0]]; ok {
			e.Ports[pi].TxWait = 0.14
		}
		e.Scenarios[len(e.Scenarios)-1].Cause = "fab-slow-drain-array"
		v.Hot = 6.5
	}
	// The switch port toward a host is its FI's shared port-channel (NPV),
	// so a link near line rate or a bad optic that is the fabric's own sits
	// on a port facing the array: here an ONTAP LIF pair of the case's own
	// (lif_fc_a21/b21 and up), so no other VM meets it.
	// The time is lost in the fabric, before ONTAP sees the command: the
	// LUN answers at its normal, the VM waits. (SAN Analytics sees only the
	// VM's PowerMax flows here: they stay normal.)
	if v := naCase("fab-overload", "Switch port facing a NetApp LIF near line rate", NALun{OwnLIF: true, FabPair: 1}); v != nil {
		if pi, ok := p.portOf[e.naFabMore[len(e.naFabMore)-1][0]]; ok {
			e.Ports[pi].Util, e.Ports[pi].TxWait = 0.95, 0.06
		}

		sc := &e.Scenarios[len(e.Scenarios)-1]
		sc.Cause, sc.Key = "fab-overload", "fab-overload"
		v.Hot = 6
	}
	if v := naCase("fab-crc", "Bit errors (bad optic or cable) on the switch port facing a NetApp LIF", NALun{OwnLIF: true, FabPair: 2}); v != nil {
		if pi, ok := p.portOf[e.naFabMore[len(e.naFabMore)-1][0]]; ok {
			e.Ports[pi].CRC, e.Ports[pi].RxDBm = 420, -11.6 // the optic's Rx is under its warning level
		}
		sc := &e.Scenarios[len(e.Scenarios)-1]
		sc.Cause, sc.Key = "fab-crc", "fab-crc"
		v.Hot = 6
	}
	// One of the LUN's four target LIFs is busy and slow, the other three are fine (portperf.go).
	if v := naCase("lif-one", "One of four NetApp LIFs busy (lif_fc_b5), the others fine", NALun{Hot: 5.5, HotLIF: true, Node: "ntap-01-07"}); v != nil {
		e.Scenarios[len(e.Scenarios)-1].Cause = "port-one-of-n"
		v.Hot = 6
	}
	// Smart zoning: each HBA zoned to 8 LIFs at once, on the same switch; 4 sit on the LUN's node.
	// It plants no fault (a path-grid case): the VM reads healthy.
	if naCase("smart-zone", "Smart zoning: each HBA zoned to 8 NetApp LIFs on its own switch", NALun{SmartZone: true, Node: "ntap-01-01"}) != nil {
		e.Scenarios[len(e.Scenarios)-1].Cause = "clean"
	}
	e.ontapDeepCases(naCase) // inside the ONTAP node, each on a node of its own (cases_ontap_deep.go)
	// The noisy volumes (the aggregate case's and the deep neighbour's) are a batch
	// VM's RDM, on the case VM's host, so the volume and aggregate pages and the
	// suspects can name the VM behind the jump.
	inCase := map[string]bool{}
	for _, sc := range e.Scenarios {
		inCase[sc.VC+"/"+sc.VM] = true
	}
	for _, x := range [][2]string{{naDeepNoisyVol, "na-neighbour"}, {naAggrNoisyVol, "na-aggr"}} {
		vol, key := x[0], x[1]
		vc, caseVM := e.ScenarioVM(key)
		var cv *VMInfo
		for i := range e.VMs {
			if e.VMs[i].VC == vc && e.VMs[i].Name == caseVM {
				cv = &e.VMs[i]
			}
		}
		for _, l := range e.NALuns {
			if l.Volume != vol || cv == nil {
				continue
			}
			for i := range e.VMs {
				if w := &e.VMs[i]; w != cv && w.VC == cv.VC && w.Host == cv.Host && w.RDMs == 0 && w.Hot == 0 && !inCase[w.VC+"/"+w.Name] {
					p.addRDM(w, "naa.600a0980"+l.Serial)
					w.IOPS, w.IOPSx = max(w.IOPS, 1500), 4 // its jump is the volume's
					break
				}
			}
		}
	}
	// Picked last, so the cases above keep the VMs, hosts and ports they had.
	if v := p.pick("pmax-group#large-io", "Storage group slow alone, with large I/O (256 KB)", "group", false); v != nil {
		g := group(v)
		g.Hot, g.IOKB = 4.6, 256
		v.Hot = 5.2
	}
	// Picked after the rest: write pending takes a whole array, which the
	// small browser demo has few of. Only writes wait: reads stay normal in the group and the VM.
	if v := p.pick("pmax-write-pending", "Array cache near its write-pending limit: writes delayed, reads normal", "array", false); v != nil {
		e.WPHot[v.Array] = 82
		g := group(v)
		g.Hot, g.ReadFlat = 4.8, true
		v.Hot, v.ReadFlat = 5.6, true
	}
	if v := p.pick("pmax-srdf-sync", "SRDF/S: every write waits for the remote array", "group", false); v != nil {
		g := group(v)
		g.Hot, g.ReadFlat = 4.6, true
		v.Hot, v.ReadFlat = 5.4, true
		remote := e.Arrays[len(e.Arrays)-1]
		e.SRDF = append(e.SRDF, SRDFInfo{Array: v.Array, SG: v.Group, Remote: remote, Group: 11, Label: "APP_SYNC", Mode: "Synchronous", State: "Synchronized"})
		e.RDFSHot[v.Array+"/11"] = 4.2
	}
	p.pmaxDeepCases(group) // PowerMax inside the array (cases_pmax_deep.go)
	// ESXi log (syslog, events.go): the SAN counters look clean; only the
	// host's vmkernel log shows QUEUE FULL from the array, or dying paths.
	for _, c := range []struct{ code, story string }{
		{"host-queue-full", "The array answers QUEUE FULL; only the host's log shows it"},
		{"path-dead-events", "Paths to the VM's LUN die; only the host's log shows it"},
	} {
		if v := p.pick(c.code, c.story, "host", false); v != nil {
			v.Hot = 6.5
			x := p.exp[v.VC]
			e.LogCases = append(e.LogCases, LogCase{Cause: c.code, VC: v.VC, VM: v.Name, Host: v.Host, NAA: x.DS[x.VMs[v.Name].Datastore].NAA})
		}
	}
	// On the FI's F port-channel (NPV): each takes a UCS domain no other
	// case uses (p.fiResv keeps a few for them).
	// Slow drain toward the host: the FI's F port-channel waits for credits
	// on every member (the FI's buffers fill behind the slow vHBA); only the
	// VMs on that host are slow and the array is fine.
	p.fiFault = true
	if v := p.pick("fab-slow-drain-host", "Slow drain on the switch ports facing the host's FI", "host", false); v != nil {
		if pi := hostPC(v); pi >= 0 {
			e.onMembers(pi, true, func(m *PortInfo, _ *FIPort) { m.TxWait = 0.17 })
			// The switch's buffers fill with frames for the slow host: it
			// holds credits back from the array ports (victims,
			// docs/congestion.md; no ISL to spread to on fabric A).
			sw, n := e.Ports[pi].Switch, 0
			for j := range e.Ports {
				q := &e.Ports[j]
				if q.Switch == sw && strings.HasPrefix(q.Port, "fc9/") && n < 2 {
					q.RxWait = 0.04
					n++
				}
			}
		}
		hostSlow(v, 6)
	}
	// Bit errors on a member of the FI's port-channel, counted at the MDS
	// end: in NPV that link is an FI uplink, so the verdict is the FI's
	// (fi-port-errors, read at the MDS end; fi.go plants the FI-end one).
	if v := p.pick("fi-port-errors#mds", "CRC errors at the MDS end of one FI uplink (bad optic or cable)", "host", false); v != nil {
		if pi := hostPC(v); pi >= 0 {
			// The MDS optic's Rx is under its warning level; the FI end is clean.
			e.onMembers(pi, false, func(m *PortInfo, _ *FIPort) { m.CRC, m.RxDBm = 420, -11.6 })
			// Retries after dropped frames: its flows lose a steady 9 ms in the
			// fabric (not left to the per-flow draw of the busy-port flows).
			p.flowHot[p.fcid[p.hbas(v)[0]]] = [2]float64{0, 9}
		}
		hostSlow(v, 6)
	}
	if v := p.pick("fab-credit-loss", "Buffer credits lost on one member of the FI's port-channel toward the host", "host", false); v != nil {
		if pi := hostPC(v); pi >= 0 {
			e.onMembers(pi, false, func(m *PortInfo, _ *FIPort) { m.CreditLoss = 3 })
		}
		hostSlow(v, 7)
	}
	p.fiFault = false
	p.esxLogCases()  // ESXi log, host side (cases_esxlog.go)
	p.hostFabCases() // host and fabric depth (cases_hostfab.go), picked last
	// Several causes at once, side effects and decoys (cases_combo.go), after all the rest.
	p.comboCases(group, naCase)
	p.vmConfCases() // VM configuration from vCenter: snapshot, disk IOPS limit, swapping, full datastore (cases_vmconf.go)
	// Array state (cases_arrays.go): a takeover, a full aggregate or SRP, an SDC cut off from the MDM.
	p.arraysCases(pf, sdc, group, naCase)
	p.fabPathCases() // timeout discards, path aborts, write data delay (cases_hostfab.go), after the combos so they keep their VMs
	p.linkFabCases() // link resets, FEC, DIRL on an FI's port-channel (cases_linkfab.go)
	return p.flowHot
}

// dom is the UCS domain of the VM's host.
func (p *picker) dom(v *VMInfo) string { return p.exp[v.VC].ESX[v.Host].FI }

// LogCase is a demo VM whose cause shows only in its host's syslog.
type LogCase struct{ Cause, VC, VM, Host, NAA string }

// hbas are the host's WWPNs, fabric A first.
func (p *picker) hbas(v *VMInfo) []string {
	return p.exp[v.VC].ESX[v.Host].PWWNs
}

// addRDM gives the VM a raw device mapping that its host sees.
func (p *picker) addRDM(v *VMInfo, naa string) {
	x := p.exp[v.VC]
	vm := x.VMs[v.Name]
	vm.NAAs = append(vm.NAAs, naa)
	x.VMs[v.Name] = vm
	h := x.ESX[v.Host]
	h.LUNs = append(h.LUNs, naa)
	x.ESX[v.Host] = h
	v.RDMs++
}

// pick finds a general-purpose VM for a case and records the scenario
// (the VM keeps its name). scope is what the case changes: "array" (the whole
// array), "group" (its storage group), "host" (its host and switch ports) or
// "shared" (only devices of its own, so it may share a host with one other case).
//
// UCS domains: the cases crowd into the domains that already hold one (the
// first pass), so whole domains stay free for the FI cases, the cases on an
// FI's port-channel (fiFault: picked from the last VMs back) and the
// permanent port faults (permanent.go).
func (p *picker) pick(code, story, scope string, analytics bool) *VMInfo {
	e := p.e
	order := make([]int, len(e.VMs))
	for i := range order {
		order[i] = i
		if p.fiFault {
			order[i] = len(e.VMs) - 1 - i
		}
	}
	// Passes: an ordinary case first in a domain (and on an array) that
	// holds one already; a case on an FI's port-channel first in a domain
	// kept for those, on an array a case uses. The array-wide cases need
	// the arrays no case touches.
	for pass := 0; pass < 3; pass++ {
		if v := p.pickIn(code, story, scope, analytics, order, pass); v != nil {
			return v
		}
	}
	return nil
}

func (p *picker) pickIn(code, story, scope string, analytics bool, order []int, pass int) *VMInfo {
	e := p.e
	for _, i := range order {
		v := &e.VMs[i]
		hk := v.VC + "/" + v.Host
		gk := v.Array + "/" + v.Group
		d := p.dom(v)
		if p.fiResv[d] && !p.fiFault || p.accept != nil && !p.accept(v) || p.skip != nil && p.skip(v) {
			continue
		}
		oldArr := scope == "array" || p.usedArray[v.Array]
		switch {
		case p.fiFault && pass == 0 && (!p.fiResv[d] || !oldArr),
			p.fiFault && pass == 1 && !p.fiResv[d] && len(p.fiResv) > 0,
			!p.fiFault && pass == 0 && (!p.domUsed[d] || !oldArr),
			!p.fiFault && pass == 1 && (!oldArr || len(p.domUsed) == 0),
			!p.fiFault && pass == 2 && oldArr && len(p.domUsed) > 0:
			continue
		}
		if !candidate(v.Name) || v.RDMs > 0 || v.Hot > 0 || v.Host == faultHost || v.Host == unzonedHost ||
			p.usedHost[hk] || p.reserved[gk] || p.reservedArr[v.Array] {
			continue
		}
		// Shared hosts take two cases; three for the ONTAP cases (each its own
		// LUN and volume), which must find hosts on the switches the ONTAP
		// LIFs log in on (no ISLs: one site's hosts only).
		limit := 2
		if p.onSw != nil {
			limit = 3
		}
		if scope == "shared" && p.shared[hk] >= limit || scope != "shared" && p.shared[hk] > 0 {
			continue
		}
		if (scope == "array" && p.usedArray[v.Array]) || (scope == "group" && p.usedGroup[gk]) {
			continue
		}
		dom := p.dom(v)
		if p.faultDom[dom] || p.fiFault && p.domUsed[dom] {
			continue
		}
		ok := true
		for k, w := range p.hbas(v) {
			pi, in := p.portOf[w]
			if !in || len(p.targets[w]) == 0 {
				ok = false
				break
			}
			pt := e.Ports[pi]
			if !e.portQuiet(pi) {
				ok = false
			}
			if p.onSw != nil && !p.onSw(pt.Switch, k%2) {
				ok = false
			}
			if analytics && k == 0 && !analyticsSwitch(pt.Switch) {
				ok = false
			}
			for _, t := range p.targets[w] {
				if ti, in := p.portOf[t]; in && (e.Ports[ti].TxWait > 0 || e.Ports[ti].Util >= 0.7 || e.Ports[ti].CRC > 0) || p.noisyTgt[t] {
					ok = false
				}
			}
		}
		if !ok {
			continue
		}
		switch scope {
		case "array":
			p.reservedArr[v.Array] = true
		case "group":
			p.reserved[gk] = true
		}
		if scope == "shared" {
			p.shared[hk]++
		} else {
			p.usedHost[hk] = true
		}
		p.usedArray[v.Array], p.usedGroup[gk] = true, true
		p.domUsed[dom] = true
		if p.fiFault {
			p.faultDom[dom] = true
		}
		// The VM keeps its own name: a case VM looks like any other, and the
		// code stays in e.Scenarios (the private map, docs/demo.md).
		cause, _, _ := strings.Cut(code, "#") // "case#variant": a second VM for the same verdict
		e.Scenarios = append(e.Scenarios, Scenario{VC: v.VC, VM: v.Name, Cause: cause, Story: story, Key: code})
		return v
	}
	return nil
}

// candidate: general-purpose VMs whose groups have no daily pattern and no
// incident of their own (not the database, VDI, web or backup clusters).
func candidate(name string) bool {
	for _, p := range []string{"app-", "exch-mbx", "sap-prd-", "sql-prd-"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// peerOutlier keeps the picked VM and one other on its host, moves the rest
// to another host of the cluster no case uses, and slows the two.
func (p *picker) peerOutlier(v *VMInfo) {
	e, x := p.e, p.exp[v.VC]
	hk := v.VC + "/" + v.Host
	to := ""
	for _, hn := range sortedNames(x.ESX) {
		if hn != v.Host && x.ESX[hn].Cluster == x.ESX[v.Host].Cluster && hn != faultHost && hn != unzonedHost && !p.usedHost[v.VC+"/"+hn] && p.shared[v.VC+"/"+hn] == 0 {
			to = hn
			break
		}
	}
	if to == "" {
		return
	}
	p.usedHost[v.VC+"/"+to] = true
	tk := v.VC + "/" + to
	kept := 0
	var stay []int
	for _, i := range p.hostVMs[hk] {
		w := &e.VMs[i]
		if w == v || kept < 1 && w.RDMs == 0 && w.Hot == 0 {
			if w != v {
				kept++
			}
			stay = append(stay, i)
			w.Hot = 6.5 + 1.5*frac(w.Name+"po")
			continue
		}
		vm := x.VMs[w.Name]
		vm.Hostname = to
		x.VMs[w.Name] = vm
		w.Host = to
		p.hostVMs[tk] = append(p.hostVMs[tk], i)
	}
	p.hostVMs[hk] = stay
}

// gameHomeDoms: the UCS domains with a general VM (candidate, no RDMs) on a
// PowerMax array whose VMs use 4 storage groups or more (their datastores
// and RDMs): where the game day "Nowhere to write" finds a VM whose array
// offers 3 other groups as the root's choices (gameday root kind array-sg).
func (e *Estate) gameHomeDoms(dom func(*VMInfo) string) map[string]bool {
	sgOf := map[string]string{} // naa -> array/first group
	for _, inv := range e.Inputs.PowerMax {
		for _, a := range inv.Arrays {
			for _, v := range a.Volumes {
				if len(v.SGs) > 0 {
					sgOf[v.NAA] = a.Array + "/" + v.SGs[0]
				}
			}
		}
	}
	used := map[string]map[string]bool{} // array -> groups its VMs use
	for _, x := range e.Exports {
		for _, vm := range x.VMs {
			for _, naa := range append([]string{x.DS[vm.Datastore].NAA}, vm.NAAs...) {
				if g := sgOf[naa]; g != "" {
					a, _, _ := strings.Cut(g, "/")
					if used[a] == nil {
						used[a] = map[string]bool{}
					}
					used[a][g] = true
				}
			}
		}
	}
	out := map[string]bool{}
	for i := range e.VMs {
		v := &e.VMs[i]
		if candidate(v.Name) && v.RDMs == 0 && v.Array != "" && len(used[v.Array]) >= 4 {
			out[dom(v)] = true
		}
	}
	return out
}
