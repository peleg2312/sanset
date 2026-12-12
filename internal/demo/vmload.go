package demo

import (
	"math"
	"strconv"
	"strings"
)

// A PowerMax device carries the I/O of the VMs on it (docs/demo.md): a VM's
// IOPS split evenly over its disks (its datastore and its RDMs) land on
// those devices, on top of the device's share of the rest of its group's
// I/O. So a device never does fewer IOPS than the VMs on it, and its group
// (and the SRP) adds them up.

// vmShare is one VM's part of a device's I/O.
type vmShare struct {
	v      VMInfo
	w      float64 // the share of the VM's IOPS on this device (1 / its disks)
	hw, hi uint32  // the hashes of the VM's wobble keys (vmHashes)
}

// vmHashes are the hashes of a VM's two wobble keys, name+"w" and name+"i".
func vmHashes(name string) (hw, hi uint32) {
	h := fnvAdd(fnvOffset32, name)
	return fnvAdd(h, "w"), fnvAdd(h, "i")
}

// vmIOPS is a VM's read plus write IOPS at t, as its Aria series give them.
func (m *Metrics) vmIOPS(v VMInfo, t float64) float64 {
	hw, hi := vmHashes(v.Name)
	return m.vmIOPSH(v, hw, hi, t)
}

// vmIOPSH is vmIOPS with the wobble keys hashed already: a group's sum asks
// it for every VM at every point (most of the browser demo's Home time).
func (m *Metrics) vmIOPSH(v VMInfo, hw, hi uint32, t float64) float64 {
	return v.IOPS * (0.6*wobbleH(hw, t) + 0.4*wobbleH(hi, t)) * m.vmRise(v, t)
}

func (m *Metrics) vmLoad() {
	m.vmLoadOnce.Do(func() {
		m.devVMs, m.groupVMs = map[string][]vmShare{}, map[string][]vmShare{}
		e := m.E
		dev := map[string][2]string{} // naa -> array/device, array/first group
		for _, inv := range e.Inputs.PowerMax {
			for _, a := range inv.Arrays {
				for _, v := range a.Volumes {
					if len(v.SGs) > 0 && v.NAA != "" {
						dev[strings.ToLower(v.NAA)] = [2]string{a.Array + "/" + v.ID, a.Array + "/" + v.SGs[0]}
					}
				}
			}
		}
		for _, x := range e.Exports {
			for _, i := range vmIndexOf(e, x.VC) {
				v := e.VMs[i]
				vm, ok := x.VMs[v.Name]
				if !ok {
					continue
				}
				var disks []string
				if ds, ok := x.DS[vm.Datastore]; ok && ds.NAA != "" {
					disks = append(disks, ds.NAA)
				}
				for _, n := range vm.NAAs {
					if !e.idleNAA[strings.ToLower(n)] {
						disks = append(disks, n)
					}
				}
				for _, n := range disks {
					d, ok := dev[strings.ToLower(n)]
					if !ok {
						continue
					}
					s := vmShare{v: v, w: 1 / float64(len(disks))}
					s.hw, s.hi = vmHashes(v.Name)
					m.devVMs[d[0]] = append(m.devVMs[d[0]], s)
					m.groupVMs[d[1]] = append(m.groupVMs[d[1]], s)
				}
			}
		}
	})
}

// vmIndexOf lists the indexes into e.VMs of one vCenter's VMs.
func vmIndexOf(e *Estate, vc string) []int {
	var out []int
	for i := range e.VMs {
		if e.VMs[i].VC == vc {
			out = append(out, i)
		}
	}
	return out
}

func sumShares(m *Metrics, ss []vmShare, t float64) float64 {
	// wobbleH for every VM at one t: the step's digits and t/5400 once,
	// not per VM (same numbers, TestSumSharesSame).
	ts := st(t)
	var buf [24]byte
	dig := strconv.AppendInt(buf[:0], int64(ts/300), 10)
	a := ts / 5400
	sum := 0.0
	for _, s := range ss {
		w := 0.6*wobbleD(s.hw, a, dig) + 0.4*wobbleD(s.hi, a, dig)
		sum += s.w * (s.v.IOPS * w * m.vmRise(s.v, t))
	}
	return sum
}

// wobbleD is wobbleH(h, t) with a = st(t)/5400 and dig = the digits of
// int64(st(t)/300) worked out by the caller.
func wobbleD(h uint32, a float64, dig []byte) float64 {
	ph := float64(h%10000) / 10000 * 6.28
	n := h
	for _, c := range dig {
		n ^= uint32(c)
		n *= fnvPrime32
	}
	return 1 + 0.12*math.Sin(a+ph) + 0.1*(float64(n%10000)/10000-0.5)
}

// devVMIOPS is the VMs' I/O on one device at t, risen with its group.
func (m *Metrics) devVMIOPS(array, id string, g GroupInfo, t float64) float64 {
	m.vmLoad()
	return sumShares(m, m.devVMs[array+"/"+id], t) * groupRise(m, g, t)
}

// groupVMIOPS is the VMs' I/O on a group's devices at t.
func (m *Metrics) groupVMIOPS(g GroupInfo, t float64) float64 {
	m.vmLoad()
	k := g.Array + "/" + g.Name
	return m.groupSum(k, m.groupVMs[k], t) * groupRise(m, g, t)
}

type sumKey struct {
	group string
	t     float64
}

// sumMemoMax bounds the memo (~50 bytes an entry): past it, it starts over.
const sumMemoMax = 400_000

// groupSum is sumShares for a group, kept per group and time when none of its
// VMs rises (their numbers then hang on t alone): Home's answers (brief,
// problems, incidents) each sum every group's VMs over the same hours, most
// of the browser demo's time. Not kept under a pinned test clock, where the
// curves read times relative to the wall clock.
func (m *Metrics) groupSum(key string, ss []vmShare, t float64) float64 {
	if clockRef != 0 || len(ss) < 4 {
		return sumShares(m, ss, t)
	}
	for _, s := range ss {
		if s.v.IOPSx > 0 {
			return sumShares(m, ss, t)
		}
	}
	k := sumKey{key, t}
	m.sumMu.Lock()
	v, ok := m.sumMemo[k]
	m.sumMu.Unlock()
	if ok {
		return v
	}
	v = sumShares(m, ss, t)
	m.sumMu.Lock()
	if m.sumMemo == nil || len(m.sumMemo) >= sumMemoMax {
		m.sumMemo = map[sumKey]float64{}
	}
	m.sumMemo[k] = v
	m.sumMu.Unlock()
	return v
}

// groupUsualIOPS is a group's usual IOPS, its own and its VMs' (no wobble,
// week shape or rise): fixed, so a limit set from it reads the same on every
// call.
func (m *Metrics) groupUsualIOPS(g GroupInfo) float64 {
	m.vmLoad()
	sum := g.IOPS
	for _, s := range m.groupVMs[g.Array+"/"+g.Name] {
		sum += s.w * s.v.IOPS * max(1, s.v.IOPSx)
	}
	return sum
}

// The FC path's numbers follow the same VMs: an HBA carries its host's VMs'
// I/O split over its HBAs (Aria's per-HBA IOPS and KB/s), and a SAN
// Analytics flow its HBA's split over the HBA's flows. The demo's PowerFlex
// VMs reach their volumes over IP (SDC): they load no HBA.

type hbaRef struct {
	vc, host, wwpn string
	k, n           int // the HBA's index and the host's HBA count
	flows          int // flows of this initiator (SAN Analytics)
}

func (m *Metrics) hostLoad() {
	m.hostOnce.Do(func() {
		e := m.E
		m.hostVMs = map[string][]VMInfo{}
		for _, v := range e.VMs {
			if strings.HasPrefix(v.Cluster, "PF-APP") {
				continue
			}
			m.hostVMs[v.VC+"/"+v.Host] = append(m.hostVMs[v.VC+"/"+v.Host], v)
		}
		fcid := map[string]string{}
		for _, inv := range e.Inputs.Fabric {
			for _, l := range inv.Logins {
				fcid[l.WWPN] = l.FCID
			}
		}
		nf := map[string]int{}
		for _, f := range e.Flows {
			nf[f.Init]++
		}
		m.flowHBA = map[string]hbaRef{}
		for _, x := range e.Exports {
			for name, h := range x.ESX {
				for k, w := range h.PWWNs {
					if id := fcid[w]; id != "" {
						m.flowHBA[id] = hbaRef{vc: x.VC, host: name, wwpn: w, k: k, n: len(h.PWWNs), flows: max(nf[id], 1)}
					}
				}
			}
		}
	})
}

// hbaIOPS is one HBA's read or write IOPS at t: its host's VMs' over its
// HBAs, plus the one flow a VM drives on its own (the noisy-neighbour
// case's, flowExtra: that VM's extra IOPS go through this HBA alone).
func (m *Metrics) hbaIOPS(vc, host, wwpn string, n int, read bool, t float64) float64 {
	sum := m.hbaBase(vc, host, n, read, t)
	share := 0.6
	if read {
		share = 0.4
	}
	return sum + share*m.E.hbaExtra[wwpn]
}

func (m *Metrics) hbaBase(vc, host string, n int, read bool, t float64) float64 {
	m.hostLoad()
	sum := 0.0
	for _, v := range m.hostVMs[vc+"/"+host] {
		iops := v.IOPS - m.E.vmExtra[v.VC+"/"+v.Name]
		if read {
			sum += iops * 0.4 * wobble(v.Name+"i", t) * m.vmRise(v, t)
		} else {
			sum += iops * 0.6 * wobble(v.Name+"w", t) * m.vmRise(v, t)
		}
	}
	return sum / float64(max(n, 1))
}

// hbaKBps is one HBA's read or write KB/s at t, as hbaIOPS.
func (m *Metrics) hbaKBps(vc, host string, n int, read bool, t float64) float64 {
	m.hostLoad()
	sum := 0.0
	for _, v := range m.hostVMs[vc+"/"+host] {
		if read {
			sum += v.IOPS * 0.4 * wobble(v.Name+"i", t) * (8 + 24*wobble(v.Name+"rk", t)) * m.vmRise(v, t)
		} else {
			sum += v.IOPS * 0.6 * wobble(v.Name+"w", t) * (8 + 24*wobble(v.Name+"wk", t)) * m.vmRise(v, t)
		}
	}
	return sum / float64(max(n, 1))
}

// flowIOPS is a SAN Analytics flow's IOPS at t: its HBA's over the HBA's
// flows; a flow of no known HBA keeps its own number.
func (m *Metrics) flowIOPS(f FlowInfo, t float64) float64 {
	m.hostLoad()
	h, ok := m.flowHBA[f.Init]
	if !ok {
		return f.IOPS * wobble(f.Key+"i", t)
	}
	return (m.hbaBase(h.vc, h.host, h.n, true, t)+m.hbaBase(h.vc, h.host, h.n, false, t))/float64(h.flows) + m.E.flowExtra[f.Key]
}
