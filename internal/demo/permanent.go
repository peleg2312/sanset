package demo

import (
	"sort"
	"strings"
)

// Permanent port faults (docs/demo.md, "Fabric shape"): a flapping link, a
// bad optic with CRC errors, a fibre going (Rx falling all week, the first
// CRC errors), an optic falling with no errors yet, and the five optics
// forecast cases (WearingPorts). In NPV every host of a UCS domain shares
// its FIs' F port-channel members, so a fault on a member is on the path
// of the whole domain. They are planted after every case is picked, on the
// members of FIs whose domain has no case VM and no FI case, so no case
// (and no game on a case-free VM of another domain) sees them; Unfit lists
// the VMs that do. Too few such FIs (a small estate): the array ports no
// case host is zoned to, else none.
func (e *Estate) permanentFaults() {
	e.wear = [5]int{-1, -1, -1, -1, -1}
	// The flapping link: the first member of the fault host's FI-A
	// port-channel (the host's fabric B HBA is logged out, so its VMs see
	// the flaps on their only fabric). No later case picks in that domain;
	// the original scenarios there (the healthy VM on the fault host) are
	// told by the flap as before.
	flap := -1
	if d := e.faultHostDom(); d != "" {
		if fi := e.fiAt(d, "A"); fi != nil {
			flap = fi.Ports[0].mds
		}
	}
	cand := e.caseFreeMembers()
	if flap < 0 && len(cand) > 0 {
		flap, cand = cand[0], cand[1:]
	}
	if flap >= 0 {
		e.Ports[flap].Flaps, e.Ports[flap].DownPolls = 8, 5 // down 5 of the last 12 polls
	}
	if len(cand) < 8 { // a small estate: array ports no case host is zoned to
		cand = cand[:0]
		caseDom, hostDom := e.caseDoms()
		zoned := map[string]bool{}
		hostOf := map[string]string{}
		for _, x := range e.Exports {
			for n, h := range x.ESX {
				for _, w := range h.PWWNs {
					hostOf[w] = x.VC + "/" + n
				}
			}
		}
		caseHost := map[string]bool{}
		for _, v := range e.VMs {
			if caseDom[hostDom[v.VC+"/"+v.Host]] {
				caseHost[v.VC+"/"+v.Host] = true
			}
		}
		at := map[string]string{}
		for _, inv := range e.Inputs.Fabric {
			for _, l := range inv.Logins {
				at[l.WWPN] = inv.Switch + "/" + l.Port
			}
			for _, z := range inv.Zones {
				if len(z.Members) > 1 && caseHost[hostOf[z.Members[0]]] {
					for _, t := range z.Members[1:] {
						zoned[at[t]] = true
					}
				}
			}
		}
		for i, p := range e.Ports {
			if strings.HasPrefix(p.Port, "fc9/") && !zoned[p.Switch+"/"+p.Port] && p.Util < 0.7 && p.TxWait == 0 && p.RxWait == 0 && p.CRC == 0 {
				cand = append(cand, i)
			}
		}
		if len(cand) < 8 {
			for i := range e.FIs {
				e.pcAggregate(&e.FIs[i])
			}
			return
		}
	}
	// All in one UCS domain where there is one (its two FIs, 16 members),
	// so few VMs are unfit for a game; every other member first, so a
	// port-channel keeps healthy members.
	pick := make([]int, 0, 8)
	one := cand[:min(16, len(cand))]
	for _, from := range []int{0, 1} {
		for i := from; i < len(one) && len(pick) < 8; i += 2 {
			pick = append(pick, one[i])
		}
	}
	for i := len(one); i < len(cand) && len(pick) < 8; i++ {
		pick = append(pick, cand[i])
	}
	e.permMembers = pick
	bad, going, falling := pick[0], pick[1], pick[2]
	// Optics (docs/optics.md): one Rx under the warning level with CRC
	// errors; one fibre going (Rx falling all week, the first CRC errors);
	// one falling with no errors yet.
	e.Ports[bad].CRC, e.Ports[bad].RxDBm = 1284, -12.4
	e.Ports[going].CRC, e.Ports[going].RxDBm, e.Ports[going].RxDrop = 37, -3.4, 4.6
	e.Ports[falling].RxDBm, e.Ports[falling].RxDrop = -2.9, 3.4
	copy(e.wear[:], pick[3:8])
	a, b, c, d, f := e.WearingPorts()
	e.Ports[a].RxDBm, e.Ports[a].RxSlope = -8.4, 0.08 // warning (-11) in ~32 days
	e.Ports[b].RxDBm, e.Ports[b].RxSlope = -9.3, 0.12 // warning in ~14 days, alarm (-15) in ~48
	e.Ports[c].TxSlope = 0.05                         // Tx -5.6 now, warning (-7.2) in ~32 days
	e.Ports[d].TempSlope = 0.25                       // 62 °C now, warning (70) in ~32 days
	e.Ports[f].CRCRise = 60
	for i := range e.FIs {
		e.pcAggregate(&e.FIs[i])
	}
}

// caseFreeMembers are the F port-channel members (indexes into e.Ports) of
// the FIs whose UCS domain holds no case VM, no slow VM and no FI fault,
// the last domains first (the cases pick from the first VMs).
func (e *Estate) caseFreeMembers() []int {
	caseDom, _ := e.caseDoms()
	var cand []int
	fis := append([]FIInfo(nil), e.FIs...)
	sort.SliceStable(fis, func(i, j int) bool { return domNum(fis[i].Domain) > domNum(fis[j].Domain) })
	for _, fi := range fis {
		if caseDom[fi.Domain] {
			continue
		}
		for _, u := range fi.Ports {
			cand = append(cand, u.mds)
		}
	}
	return cand
}

// caseDoms: the UCS domains with a case or slow VM or a fault on an FI,
// and every host's domain (vc/host -> domain).
func (e *Estate) caseDoms() (map[string]bool, map[string]string) {
	caseDom := map[string]bool{}
	hostDom := map[string]string{}
	for _, x := range e.Exports {
		for n, h := range x.ESX {
			hostDom[x.VC+"/"+n] = h.FI
		}
	}
	vmHost := map[string]string{}
	for _, v := range e.VMs {
		vmHost[v.VC+"/"+v.Name] = v.VC + "/" + v.Host
		if v.Hot > 0 || v.OIO > 0 || v.Ready > 0 {
			caseDom[hostDom[v.VC+"/"+v.Host]] = true
		}
	}
	for _, sc := range e.Scenarios {
		caseDom[hostDom[vmHost[sc.VC+"/"+sc.VM]]] = true
	}
	for _, c := range e.LogCases {
		caseDom[hostDom[c.VC+"/"+c.Host]] = true
	}
	for h := range e.mpPlanted {
		caseDom[hostDom[h]] = true
	}
	for _, fi := range e.FIs {
		if len(fi.Faults) > 0 || fi.up() < len(fi.Ports) || !e.portQuiet(fi.mdsPC) {
			caseDom[fi.Domain] = true
		}
	}
	return caseDom, hostDom
}

// Unfit says which VMs are no good for a game (vc/vm -> why): the case VMs,
// every VM of a UCS domain whose FI port-channel carries a fault (a case's
// or a permanent one), the VMs on a host, storage group or array a case
// slows, and the slow-HBA host's. A game played on them would meet a
// finding it did not plant.
func (e *Estate) Unfit() map[string]string {
	out := map[string]string{}
	hostDom := map[string]string{}
	for _, x := range e.Exports {
		for n, h := range x.ESX {
			hostDom[x.VC+"/"+n] = h.FI
		}
	}
	badDom := map[string]string{}
	for _, fi := range e.FIs {
		switch {
		case len(fi.Faults) > 0 || fi.up() < len(fi.Ports):
			badDom[fi.Domain] = "a UCS fault on its FI"
		case !e.portQuiet(fi.mdsPC):
			badDom[fi.Domain] = "a fault on its FI's port-channel " + fi.Switch + " " + fi.MDSPC
		}
	}
	caseHost := map[string]string{}
	caseGroup := map[string]string{}
	for _, sc := range e.Scenarios {
		out[sc.VC+"/"+sc.VM] = "a demo case (" + sc.Cause + ")"
	}
	for _, v := range e.VMs {
		if _, ok := out[v.VC+"/"+v.Name]; ok {
			caseHost[v.VC+"/"+v.Host] = "shares a host with a demo case"
			if v.Array != "" {
				caseGroup[v.Array+"/"+v.Group] = "shares a storage group with a demo case"
			}
		}
	}
	slowArr := map[string]string{}
	for a := range e.SRPHot {
		slowArr[a] = "its array's pool is slow"
	}
	for a, v := range e.WPHot {
		if v > 0 {
			slowArr[a] = "its array is near its write-pending limit"
		}
	}
	for a := range e.deep.be {
		slowArr[a] = "its array's back-end directors are busy"
	}
	// The aggregate rebuilding onto a disk (netapp_health.go): its page and
	// the NetApp box say so, which a game on one of its LUNs would mix with.
	rebuild := map[string]bool{} // naa of the LUNs on it
	for _, l := range e.NALuns {
		if l.Cluster == naCluster && l.Aggr == naRebuildAggr {
			rebuild["naa.600a0980"+strings.ToLower(l.Serial)] = true
		}
	}
	onRebuild := map[string]bool{} // vc/vm
	for _, x := range e.Exports {
		for n, vm := range x.VMs {
			naas := append([]string{}, vm.NAAs...)
			if ds, ok := x.DS[vm.Datastore]; ok {
				naas = append(naas, ds.NAA)
			}
			for _, a := range naas {
				if rebuild[strings.ToLower(a)] {
					onRebuild[x.VC+"/"+n] = true
				}
			}
		}
	}
	slowHBA := e.SlowHBAHost()
	inactive := map[string]bool{}
	for _, h := range e.inactiveHosts() {
		inactive[h] = true
	}
	for _, v := range e.VMs {
		k := v.VC + "/" + v.Name
		if _, ok := out[k]; ok {
			continue
		}
		hk := v.VC + "/" + v.Host
		switch {
		case badDom[hostDom[hk]] != "":
			out[k] = badDom[hostDom[hk]]
		case hk == slowHBA:
			out[k] = "its host has a slow HBA (vmhba3)"
		case inactive[hk]:
			out[k] = "its host has fewer active paths than paths"
		case caseHost[hk] != "":
			out[k] = caseHost[hk]
		case v.Hot > 0 || v.OIO > 0 || v.Ready > 0:
			out[k] = "slow for a background reason"
		case caseGroup[v.Array+"/"+v.Group] != "":
			out[k] = caseGroup[v.Array+"/"+v.Group]
		case slowArr[v.Array] != "":
			out[k] = slowArr[v.Array]
		case onRebuild[k]:
			out[k] = "its NetApp aggregate " + naRebuildAggr + " is rebuilding onto a disk"
		}
	}
	return out
}

// faultHostDom is the UCS domain of the fault host (its fabric B HBA logged
// out); "" when the estate has no such host.
func (e *Estate) faultHostDom() string {
	for _, x := range e.Exports {
		if h, ok := x.ESX[faultHost]; ok {
			return h.FI
		}
	}
	return ""
}
