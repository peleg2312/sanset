package demo

import "strings"

// Host and fabric depth cases of the "Why is it slow" panel (api
// diagnose_hostfab.go): one VM each, on a host and ports no other case
// touches, picked after every other case so those keep their VMs.
//
//   - host-hba-one: one of the host's two HBAs answers 25x slower.
//   - host-lun-one: the VM has a datastore and an RDM; the RDM is at 40 ms DAVG.
//   - host-lun-qdepth: its datastore LUN has queue depth 16 and 6 ms in QAVG.
//   - fab-rxwait-host: the switch holds credits back on every member of the
//     FI's F port-channel toward the host (RxWait 12%; NPV: a domain of its own).
//   - fab-noisy-neighbour: another host drives most of the IOPS on the
//     array port its flows use, and its exchanges lose time on the way.
//   - fi-pc-imbalance: planted in fiCases (fi.go): one member of an FI
//     port-channel far busier than the other seven.

// HostFabCase is what a host-side case changes on its host's Aria numbers.
type HostFabCase struct {
	SlowHBA int    // index of the slow HBA (0 = none, 1 = the second)
	SlowLUN string // a LUN at 40 ms DAVG
	QDLUN   string // a LUN at queue depth 16 with 6 ms QAVG
	DSLUN   string // the case VM's datastore LUN, served with the slow one (the page compares them)
}

func (p *picker) hostFabCases() {
	e := p.e
	e.vmExtra, e.flowExtra, e.hbaExtra = map[string]float64{}, map[string]float64{}, map[string]float64{}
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
				e.HostFab[v.VC+"/"+v.Host] = &HostFabCase{SlowLUN: n, DSLUN: ds}
				break
			}
		}
		v.Hot = 6
	}
	p.fiFault = true // on the FI's F port-channel: a UCS domain of its own
	if v := p.pick("fab-rxwait-host", "The switch holds back credits from the FI (RxWait): congestion spreading toward the host", "host", false); v != nil {
		if pi, ok := p.portOf[p.hbas(v)[0]]; ok {
			e.onMembers(pi, true, func(m *PortInfo, _ *FIPort) { m.RxWait = 0.12 })
		}
		for _, i := range p.hostVMs[v.VC+"/"+v.Host] {
			e.VMs[i].Hot = 5.5 + 2*frac(e.VMs[i].Name)
		}
	}
	p.fiFault = false
	// The array port it fills must be no other case's: no case host is zoned
	// to the first target of its first HBA (where its flows meet the neighbour).
	caseTgt := map[string]bool{}
	for _, x := range p.exp {
		for name, h := range x.ESX {
			if hk := x.VC + "/" + name; p.usedHost[hk] || p.shared[hk] > 0 {
				for _, w := range h.PWWNs {
					for _, t := range p.targets[w] {
						caseTgt[t] = true
					}
				}
			}
		}
	}
	firstTgt := func(v *VMInfo) string {
		if hb := p.hbas(v); len(hb) > 0 && len(p.targets[hb[0]]) > 0 {
			return p.targets[hb[0]][0]
		}
		return ""
	}
	p.accept = func(v *VMInfo) bool { t := firstTgt(v); return t != "" && !caseTgt[t] }
	v := p.pick("fab-noisy-neighbour", "Another host drives most of the I/O on the array port this VM uses", "host", true)
	p.accept = nil
	if v != nil {
		p.noisyTgt[firstTgt(v)] = true
		mine := map[string]bool{}
		for _, w := range p.hbas(v) {
			mine[p.fcid[w]] = true
			p.flowHot[p.fcid[w]] = [2]float64{0, 5}
		}
		// The port: its first HBA's first target (as firstTgt), by FCID.
		tgt := p.fcid[firstTgt(v)]
		// The neighbour: another host's initiator on the same array port, on
		// a host no case uses.
		used := map[string]bool{}
		for hk := range p.usedHost {
			for _, w := range p.exp[strings.SplitN(hk, "/", 2)[0]].ESX[strings.SplitN(hk, "/", 2)[1]].PWWNs {
				used[p.fcid[w]] = true
			}
		}
		// Each flow carries its HBA's share of its host's VMs' I/O
		// (vmload.go): the neighbour host gets one VM busy enough that its
		// flow to the port carries twice what the port's other flows do.
		hostOf := map[string][2]string{} // initiator FCID -> vc, host
		nHBA, nFlows := map[string]int{}, map[string]int{}
		for _, x := range p.exp {
			for name, h := range x.ESX {
				for _, w := range h.PWWNs {
					hostOf[p.fcid[w]] = [2]string{x.VC, name}
					nHBA[p.fcid[w]] = len(h.PWWNs)
				}
			}
		}
		for _, f := range e.Flows {
			nFlows[f.Init]++
		}
		hostIOPS := func(vc, host string) float64 {
			s := 0.0
			for _, i := range p.hostVMs[vc+"/"+host] {
				s += e.VMs[i].IOPS
			}
			return s
		}
		var sum float64
		nb := ""
		for _, f := range e.Flows {
			if f.Tgt != tgt {
				continue
			}
			h := hostOf[f.Init]
			sum += hostIOPS(h[0], h[1]) / float64(max(nHBA[f.Init], 1)*max(nFlows[f.Init], 1))
			if nb == "" && !mine[f.Init] && !used[f.Init] {
				nb = f.Init
			}
		}
		// One VM there sends that much more, all of it down the one flow (its
		// HBA's Aria numbers carry it too: e.hbaExtra, vmload.go).
		if h, ok := hostOf[nb]; ok && nb != "" {
			for _, i := range p.hostVMs[h[0]+"/"+h[1]] {
				if w := &e.VMs[i]; w.Hot == 0 && w.RDMs == 0 && w.IOPSx == 0 {
					extra := 2 * sum
					w.IOPS += extra
					e.vmExtra[w.VC+"/"+w.Name] += extra
					for _, f := range e.Flows {
						if f.Tgt == tgt && f.Init == nb {
							e.flowExtra[f.Key] += extra
							break
						}
					}
					for _, x := range p.exp {
						if x.VC != h[0] {
							continue
						}
						for _, ww := range x.ESX[h[1]].PWWNs {
							if p.fcid[ww] == nb {
								e.hbaExtra[ww] += extra
							}
						}
					}
					break
				}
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
	for _, n := range []string{c.SlowLUN, c.QDLUN, c.DSLUN} {
		if n != "" {
			first = append(first, n)
		}
	}
	for _, n := range luns {
		if n != c.SlowLUN && n != c.QDLUN && n != c.DSLUN {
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
	p.fiFault = true // on the FI's F port-channel: a UCS domain of its own
	if v := p.pick("fab-timeout-drops", "The switch drops frames toward the host's FI after a timeout: I/Os time out and retry", "host", false); v != nil {
		if pi, ok := p.portOf[p.hbas(v)[0]]; ok {
			e.Ports[pi].Discards = 60
		}
		for _, i := range p.hostVMs[v.VC+"/"+v.Host] {
			e.VMs[i].Hot = 5.5 + 2*frac(e.VMs[i].Name)
		}
	}
	p.fiFault = false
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
