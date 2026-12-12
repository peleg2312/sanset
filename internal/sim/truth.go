package sim

import (
	"fmt"
	"sort"
	"strings"
)

// Planted is what the simulator planted on one VM's path: whether Aria shows
// it slow and which "Why is it slow" causes (docs/diagnosis.md cause codes)
// a correct diagnosis may name for it. The ground truth for the diagnosis
// accuracy test (internal/api/truth_test.go, docs/simulation.md).
type Planted struct {
	Slow bool
	// Class is the planted cause in a word (the report groups by it):
	// pmax-director, pmax-pool, pmax-group, pf-rebuild, na-aggr,
	// slow-drain, peer-outlier, clash, host; "" for a healthy VM.
	Class string
	// Want are the cause codes a correct diagnosis may give, best first.
	Want []string
	// Home are the Home root-cause kinds (rootcause.go) the VM may go under.
	Home []string
}

// Truth classes, also the rows of the accuracy report.
const (
	TruthPmaxDirector = "pmax-director" // hot group on a busy array, the host zoned to a busy director
	TruthPmaxPool     = "pmax-pool"     // hot group on a busy array, the host's directors fine: the slow SRP
	TruthPmaxGroup    = "pmax-group"    // hot group, nothing else on the array
	TruthPFRebuild    = "pf-rebuild"    // a volume on a rebuilding PowerFlex system
	TruthNAAggr       = "na-aggr"       // a LUN on a hot ONTAP aggregate
	TruthSlowDrain    = "slow-drain"    // a host HBA port that withholds credits
	TruthPeerOutlier  = "peer-outlier"  // the planted peer-outlier host
	TruthHost         = "host"          // slow in Aria, nothing planted on its SAN path
	TruthVAST         = "vast-volume"   // a VAST block volume the cluster answers slowly
)

// vmFacts is what is planted on one VM's own path.
type vmFacts struct {
	hotSG, onBusy, dirBusy, pfReb, naHot, drain, vastSlow bool
}

// pathFacts works out, for every VM (in e.VMs order), what is planted on
// its own storage and host ports. hotVMs (what Aria shows slow) and
// PlantedCauses both read it, so the truth and the latency agree.
func (e *Estate) pathFacts() []vmFacts {
	dev := map[string]*Device{}
	for _, d := range e.Devices {
		dev[d.NAA] = d
	}
	for _, ds := range e.ByArray {
		for _, d := range ds {
			dev[d.NAA] = d
		}
	}
	ds := map[string]dsInfo{} // vc/name
	for vc, list := range e.DS {
		for _, d := range list {
			ds[vc+"/"+d.Name] = d
		}
	}
	// ONTAP: device -> cluster, aggregate.
	naOf := map[string][2]string{}
	for c := 0; c < e.Scale.ONTAPClusters; c++ {
		for _, v := range e.ONTAPVolumes(c) {
			for _, l := range v.LUNs {
				naOf[NetAppNAA(l.Serial)] = [2]string{v.Cluster, v.Aggr}
			}
		}
	}
	pfOf := map[string]int{}
	for p := 0; p < e.Scale.PowerFlex; p++ {
		for v := 1; v < pfOnESXi && v < e.Scale.PFVolumes; v++ {
			// Volume 0 is mapped to no SDC (PowerFlex: no I/O, a planted
			// reclaim case), so its numbers never show a rebuild.
			pfOf["eui."+PFSystemID(p)+PFVolumeID(p, v)] = p
		}
	}
	// Slow VAST volumes, in every form the hosts print the id.
	vastSlow := map[string]bool{}
	for _, x := range e.VASTs {
		for _, v := range x.Vols {
			if v.Slow {
				vastSlow["eui."+v.NGUID], vastSlow["eui."+swapEUI(v.NGUID)] = true, true
			}
		}
	}
	// Host HBAs on a slow-drain switch port.
	drain := map[string]bool{}
	if e.Bad.On {
		for i := 0; i < e.Scale.Switches && e.Scale.Switches >= 2; i++ {
			name, _ := e.SwitchName(i)
			for _, p := range e.switchPorts(i) {
				if p.virt && e.slowDrain(name, p.name) {
					drain[p.wwpn] = true
				}
			}
		}
	}
	hosts := map[string]*Host{}
	for _, h := range e.Hosts {
		hosts[h.Name] = h
	}
	out := make([]vmFacts, len(e.VMs))
	for i, v := range e.VMs {
		var f vmFacts
		var naas []string
		for _, n := range append([]string{v.Datastore}, v.DataDS...) {
			if d, ok := ds[v.VC+"/"+n]; ok {
				naas = append(naas, d.NAA)
				naas = append(naas, d.Extents...)
			}
		}
		naas = append(naas, v.RDMs...)
		fc := false // some disk over FC: PowerFlex goes over IP and never meets a switch port
		for _, n := range naas {
			_, onNA := naOf[n]
			fc = fc || onNA
			if d, ok := dev[n]; ok {
				fc = true
				for _, sg := range d.SGs {
					if e.HotSGs[d.Array][sg] {
						f.hotSG = true
						f.onBusy = f.onBusy || e.busyArray(d.Array)
					}
				}
			}
			if s, ok := pfOf[n]; ok && e.rebuilding(s) {
				f.pfReb = true
			}
			f.vastSlow = f.vastSlow || vastSlow[n]
			if x, ok := naOf[n]; ok && e.hotAggr(x[0], x[1]) {
				f.naHot = true
			}
		}
		if h := hosts[v.Host]; h != nil {
			f.drain = fc && (drain[h.HBA[0]] || drain[h.HBA[1]])
			if e.Scale.FEPortsPerArray >= 4 {
				// zoneset: the host is zoned to FE ports 2t+f and 2(t+1)+f, directors FA-(t+1)D and FA-(t+2)D.
				t, n := e.FEZone(h)
				var ds []int
				for k := 1; k <= n; k++ {
					ds = append(ds, t+k)
				}
				for _, d := range ds {
					id := fmt.Sprintf("FA-%dD", d)
					f.dirBusy = f.dirBusy || fnvIdx(id[:min(len(id), 5)], 2) == 0
				}
			}
		}
		out[i] = f
	}
	return out
}

// PlantedCauses returns the planted cause of every VM, keyed vc/name.
func (e *Estate) PlantedCauses() map[string]Planted {
	hot := e.hotVMs()
	facts := e.pathFacts()
	po := e.PeerOutlierHost()
	// Host-side plants that coincide with others on some hosts: the
	// syslog sample's QUEUE FULL (first host) and dead path (second host),
	// and vc01's multipath records with one path policy (MPBadHosts). Each
	// is a real finding on the path, so a verdict naming it is right too.
	hostAlso := map[string][]string{}
	if len(e.Hosts) > 1 {
		hostAlso[e.Hosts[0].Name] = append(hostAlso[e.Hosts[0].Name], "host-queue-full")
		hostAlso[e.Hosts[1].Name] = append(hostAlso[e.Hosts[1].Name], "path-dead-events")
	}
	for _, p := range e.esxLogPlants() { // ESXi log faults (faults_esxlog.go)
		hostAlso[p.host] = append(hostAlso[p.host], p.fault)
	}
	if hk, ok := e.MPBadHosts()["mp_not_rr"]; ok {
		_, h, _ := strings.Cut(hk, "/")
		hostAlso[h] = append(hostAlso[h], "host-psp-not-rr")
	}
	out := make(map[string]Planted, len(e.VMs))
	for i, v := range e.VMs {
		f := facts[i]
		p := Planted{Slow: hot[AriaID(v)]}
		switch {
		case f.hotSG && f.onBusy && f.dirBusy:
			p.Class, p.Want, p.Home = TruthPmaxDirector, []string{"pmax-fe-director", "pmax-fe-port"}, []string{"director"}
		case f.hotSG && f.onBusy:
			p.Class, p.Want, p.Home = TruthPmaxPool, []string{"pmax-pool"}, []string{"director", "array", "group"}
		case f.hotSG:
			p.Class, p.Want, p.Home = TruthPmaxGroup, []string{"pmax-group", "pmax-group-load", "pmax-write-pending"}, []string{"array", "group", "writepend"}
		case f.pfReb:
			p.Class, p.Want, p.Home = TruthPFRebuild, []string{"pf-rebuild"}, []string{"pool"}
		case f.vastSlow:
			// One DNode is down on vast-01, so its slow volume may name that first.
			p.Class, p.Want, p.Home = TruthVAST, []string{"vast-volume", "vast-nodes-down", "vast-cluster"}, []string{"host"}
		case f.naHot:
			p.Class, p.Want, p.Home = TruthNAAggr, []string{"na-disk", "na-aggr", "na-fcp-port", "na-node", "na-lun"}, []string{"aggr"}
		case v.Host == po && po != "":
			// Many VMs on one host: host-wide names it too, with the peers in its detail.
			p.Class, p.Want, p.Home = TruthPeerOutlier, []string{"host-peer-outlier", "host-wide"}, []string{"host"}
		case f.drain:
			p.Class, p.Want, p.Home = TruthSlowDrain, []string{"fab-slow-drain-host", "fab-credit-loss"}, []string{"fabric"}
		default:
			p.Class, p.Want, p.Home = TruthHost, []string{"host-wide", "host-guest", "host-cpu", "host-queue", "host-peer-outlier"}, []string{"host"}
			if e.busyArray(v.Array) {
				// Its array ports run near line rate on a bad day: a real finding on its path.
				p.Want = append(p.Want, "fab-overload")
			}
		}
		if p.Class == TruthPeerOutlier || p.Class == TruthHost || p.Class == TruthSlowDrain {
			p.Want = append(p.Want, hostAlso[v.Host]...)
		}
		if !p.Slow {
			p.Want, p.Home = nil, nil // a healthy VM: no cause, whatever is planted near it
		}
		out[v.VC+"/"+v.Name] = p
	}
	return out
}

// TruthClasses lists the classes in report order.
func TruthClasses(m map[string]Planted) []string {
	seen := map[string]bool{}
	for _, p := range m {
		if p.Slow {
			seen[p.Class] = true
		}
	}
	var out []string
	for c := range seen {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}
