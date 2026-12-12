package demo

import "strings"

// Host and fabric depth cases of the "Why is it slow" panel (api
// diagnose_hostfab.go): one VM each, on a host and ports no other case
// touches, picked after every other case so those keep their VMs.
//
//   - app-host-hba-one: one of the host's two HBAs answers 25x slower.
//   - app-host-lun-one: the VM has a datastore and an RDM; the RDM is at 40 ms DAVG.
//   - app-host-lun-qdepth: its datastore LUN has queue depth 16 and 6 ms in QAVG.
//   - app-fab-rxwait-host: the switch port toward the host holds credits back (RxWait 12%).
//   - app-fab-noisy-neighbour: another host drives most of the IOPS on the
//     array port its flows use, and its exchanges lose time on the way.
//   - app-fi-pc-imbalance: planted in fiCases (fi.go): one member of an FI
//     port-channel far busier than the other seven.

// HostFabCase is what a host-side case changes on its host's Aria numbers.
type HostFabCase struct {
	SlowHBA int    // index of the slow HBA (0 = none, 1 = the second)
	SlowLUN string // a LUN at 40 ms DAVG
	QDLUN   string // a LUN at queue depth 16 with 6 ms QAVG
}

func (p *picker) hostFabCases() {
	e := p.e
	if e.HostFab == nil {
		e.HostFab = map[string]*HostFabCase{}
	}
	if v := p.pick("host-hba-one", "One of the host's HBAs answers far slower than the other", "host", false); v != nil {
		e.HostFab[v.VC+"/"+v.Host] = &HostFabCase{SlowHBA: 1}
		v.Hot = 6
	}
	if v := p.pick("host-lun-qdepth", "A LUN's queue depth is too small: I/O waits in ESXi's queue", "host", false); v != nil {
		x := p.exp[v.VC]
		e.HostFab[v.VC+"/"+v.Host] = &HostFabCase{QDLUN: x.DS[x.VMs[v.Name].Datastore].NAA}
		v.Hot = 7
	}
	if v := p.pick("host-lun-one", "One of the VM's LUNs (an RDM) is slow, its datastore fine", "host", false); v != nil {
		x := p.exp[v.VC]
		vm := x.VMs[v.Name]
		ds := x.DS[vm.Datastore].NAA
		for _, n := range x.ESX[v.Host].LUNs {
			if n != ds && strings.HasPrefix(n, "naa.") {
				vm.NAAs = append(vm.NAAs, n)
				x.VMs[v.Name] = vm
				v.RDMs++
				e.HostFab[v.VC+"/"+v.Host] = &HostFabCase{SlowLUN: n}
				break
			}
		}
		v.Hot = 6
	}
	if v := p.pick("fab-rxwait-host", "The switch holds back credits from the FI (RxWait): congestion spreading toward the host", "host", false); v != nil {
		if pi, ok := p.portOf[p.hbas(v)[0]]; ok {
			e.Ports[pi].RxWait = 0.12
		}
		for _, i := range p.hostVMs[v.VC+"/"+v.Host] {
			e.VMs[i].Hot = 5.5 + 2*frac(e.VMs[i].Name)
		}
	}
	if v := p.pick("fab-noisy-neighbour", "Another host drives most of the I/O on the array port this VM uses", "host", true); v != nil {
		mine := map[string]bool{}
		for _, w := range p.hbas(v) {
			mine[p.fcid[w]] = true
			p.flowHot[p.fcid[w]] = [2]float64{0, 5}
		}
		var tgt string
		for _, f := range e.Flows {
			if mine[f.Init] {
				tgt = f.Tgt
				break
			}
		}
		// The neighbour: another host's initiator on the same array port, on
		// a host no case uses.
		used := map[string]bool{}
		for hk := range p.usedHost {
			for _, w := range p.exp[strings.SplitN(hk, "/", 2)[0]].ESX[strings.SplitN(hk, "/", 2)[1]].PWWNs {
				used[p.fcid[w]] = true
			}
		}
		var sum float64
		nb := ""
		for _, f := range e.Flows {
			if f.Tgt != tgt {
				continue
			}
			sum += f.IOPS
			if nb == "" && !mine[f.Init] && !used[f.Init] {
				nb = f.Init
			}
		}
		for i := range e.Flows {
			if f := &e.Flows[i]; f.Tgt == tgt && f.Init == nb {
				f.IOPS = 2 * sum
			}
		}
		v.Hot = 6.5
	}
}

// hostFabHBA is one HBA metric of a host under a case.
func (e *Estate) hostFabHBA(vc, host string, k int, name string, f float64) float64 {
	c := e.HostFab[vc+"/"+host]
	if c == nil || c.SlowHBA == 0 || k != c.SlowHBA || strings.HasSuffix(name, "_iops") {
		return f
	}
	return f * 25
}

// hostFabLUNs puts a case's LUNs first, so they are among the LUNs served.
func (e *Estate) hostFabLUNs(vc, host string, luns []string) []string {
	c := e.HostFab[vc+"/"+host]
	if c == nil {
		return luns
	}
	var first []string
	for _, n := range []string{c.SlowLUN, c.QDLUN} {
		if n != "" {
			first = append(first, n)
		}
	}
	for _, n := range luns {
		if n != c.SlowLUN && n != c.QDLUN {
			first = append(first, n)
		}
	}
	return first
}

// hostFabLUN is one per-LUN metric of a host: the queue depth everywhere
// (64), and a case's slow or queued LUN.
func (e *Estate) hostFabLUN(vc, host, naa, name string, f float64) float64 {
	if name == "sanset_esx_lun_queue_depth" {
		f = 64
	}
	c := e.HostFab[vc+"/"+host]
	if c == nil {
		return f
	}
	switch {
	case naa == c.SlowLUN && (strings.Contains(name, "device") || strings.Contains(name, "total")):
		return 40
	case naa == c.QDLUN && name == "sanset_esx_lun_queue_depth":
		return 16
	case naa == c.QDLUN && (strings.Contains(name, "queue_latency") || strings.Contains(name, "kernel")):
		return 6
	}
	return f
}

// PathFault is what a fabric path case puts on the SAN Analytics path
// series of one initiator (pathlatency.go).
type PathFault struct {
	Aborts      float64 // aborted or failed I/Os per second on each of its paths
	WriteHostMs float64 // ms the host takes to send write data after XFER_RDY
	FabricMs    float64 // ms the exchange loses outside the array (metrics.go flowLatency)
}

// fabPathCases are the fabric path causes (api diagnose_fabpath.go), picked
// after every other case so those keep their VMs:
//
//   - app-fab-timeout-drops: the switch port toward the host's FI drops
//     60 frames an hour after the timeout; no TxWait (a release without it,
//     or a short burst), so nothing else on the port names it.
//   - app-fab-path-aborts: the VM's fabric A path sees 18 aborted I/Os in
//     15 minutes, its fabric B path none.
//   - app-fab-write-host-delay: on one fabric A path the host takes 4.5 ms
//     to send write data after the array asks for it (the exchange loses 5 ms
//     outside the array); the array asks fast.
func (p *picker) fabPathCases() {
	e := p.e
	if e.PathFault == nil {
		e.PathFault = map[string]PathFault{}
	}
	if v := p.pick("fab-timeout-drops", "The switch drops frames toward the host's FI after a timeout: I/Os time out and retry", "host", false); v != nil {
		if pi, ok := p.portOf[p.hbas(v)[0]]; ok {
			e.Ports[pi].Discards = 60
		}
		for _, i := range p.hostVMs[v.VC+"/"+v.Host] {
			e.VMs[i].Hot = 5.5 + 2*frac(e.VMs[i].Name)
		}
	}
	if v := p.pick("fab-path-aborts", "I/Os are aborted on one of the VM's paths; the other path is clean", "host", true); v != nil {
		// One path only: the HBA's first array port (initiator|target).
		in := p.fcid[p.hbas(v)[0]]
		for _, f := range e.Flows {
			if f.Init == in {
				e.PathFault[in+"|"+f.Tgt] = PathFault{Aborts: 0.02}
				break
			}
		}
		v.Hot = 6
	}
	if v := p.pick("fab-write-host-delay", "Writes wait on the host side: the host is slow to send data after the array asks for it", "host", true); v != nil {
		// One path: the fabric A HBA to an array port no noisy neighbour
		// fills (app-fab-noisy-neighbour names its own flows' lost time).
		in := p.fcid[p.hbas(v)[0]]
		sum, top := map[string]float64{}, map[string]float64{}
		for _, f := range e.Flows {
			sum[f.Tgt] += f.IOPS
			top[f.Tgt] = max(top[f.Tgt], f.IOPS)
		}
		tgt := ""
		for _, f := range e.Flows {
			if f.Init == in && (tgt == "" || top[f.Tgt] < 0.5*sum[f.Tgt]) {
				tgt = f.Tgt
			}
		}
		e.PathFault[in+"|"+tgt] = PathFault{WriteHostMs: 4.5, FabricMs: 5}
		v.Hot = 6.5
	}
}
