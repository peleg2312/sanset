package demo

import (
	"math"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/weakmap"
)

// Slow decay in the demo (docs/decay.md): a few objects crept worse over
// the last 5 weeks; everything else is flat. The past is made better, the
// present is left as it was, so every other page and test sees the same
// numbers now. Only reads of older times (week windows, long charts) see it.
//
//   - 3 storage groups: write latency, IOPS and MB/s (I/O size grows too)
//   - one array's pool (SRP) latency, one FE director's busy %
//   - one PowerFlex system's volumes, one ONTAP cluster's LUNs: write latency
//   - one MDS switch: port busy and CRC errors
//   - one ESXi cluster's VMs: write latency
//   - one SRP's used space grows faster each week

const decayWeekSec = 7 * 86400

// weekly is a query of [1w] windows (the decay report): the demo answers
// each point with the mean over the week before it, not one instant.
func weekly(q string) bool { return strings.Contains(q, "[1w]") }

// weeklyVal is val averaged over 8 instants of the week before t
// (never t itself: the incident of the last hour is not a week's number).
func weeklyVal(val func(float64) float64, t float64, counter bool) float64 {
	const n = 8
	s := 0.0
	for j := 1; j <= n; j++ {
		s += val(t - float64(j)*decayWeekSec/n)
	}
	v := s / n
	if counter { // increase over the week
		v *= decayWeekSec
	}
	return v
}

type decayPick struct {
	sg                           map[string]bool // array/id
	srp, fe, pflex, ontap, sw    string
	vmCluster, srpPool, srpPool2 string
}

var decayPicks weakmap.Map[Estate, *decayPick] // not kept past its estate

func (m *Metrics) decayPick() *decayPick {
	if p, ok := decayPicks.Load(m.E); ok {
		return p
	}
	e := m.E
	p := &decayPick{sg: map[string]bool{}}
	surgeArr, _ := m.surgeGroup()
	gs := append([]GroupInfo(nil), e.Groups...)
	sort.Slice(gs, func(i, j int) bool { return gs[i].Array+gs[i].Name < gs[j].Array+gs[j].Name })
	arrs := map[string]bool{}
	for _, g := range gs {
		if len(p.sg) == 3 {
			break
		}
		if g.Hot != 0 || g.Pattern != "" || g.IOPSx != 0 || g.IOLimit != 0 || g.ReadFlat || g.Base < 1 || arrs[g.Array] || g.Array == surgeArr {
			continue
		}
		arrs[g.Array] = true
		p.sg[g.Array+"/"+g.Name] = true
	}
	for i := len(e.Arrays) - 1; i >= 0; i-- {
		if a := e.Arrays[i]; e.SRPHot[a] == 0 && e.WPHot[a] == 0 && a != surgeArr {
			p.srp = a
			break
		}
	}
	for _, f := range e.FE {
		if f.Hot == 0 && f.Busy >= 30 && f.Busy <= 60 {
			p.fe = f.Array + "/" + f.Director
			break
		}
	}
	if len(PFSystems) > 0 {
		p.pflex = PFSystems[len(PFSystems)-1]
	}
	for _, v := range e.NAVols {
		if p.ontap == "" || v.Cluster > p.ontap {
			p.ontap = v.Cluster
		}
	}
	crc := map[string]bool{}
	for _, pt := range e.Ports {
		if pt.CRC > 0 {
			crc[pt.Switch] = true
		}
	}
	sws := append([]string(nil), e.MDS...)
	sort.Strings(sws)
	for _, s := range sws {
		if crc[s] {
			p.sw = s
			break
		}
	}
	if p.sw == "" && len(sws) > 0 {
		p.sw = sws[len(sws)-1]
	}
	cl := map[string]int{}
	for _, v := range e.VMs {
		if v.Hot == 0 {
			cl[v.VC+"/"+v.Cluster]++
		} else {
			cl[v.VC+"/"+v.Cluster] -= 1 << 20 // a cluster of a planted case: not this one
		}
	}
	best := 0
	for k, n := range cl {
		if n > best || n == best && k < p.vmCluster {
			best, p.vmCluster = n, k
		}
	}
	for _, s := range e.SRPs {
		if s.Array != surgeArr && s.Array != p.srp && s.Total > 0 && s.Used/s.Total > 0.3 && s.Used/s.Total < 0.7 {
			p.srpPool = s.Array + "/" + s.Name
			break
		}
	}
	return decayPicks.LoadOrStore(m.E, p)
}

// decayFactor is what a value at t is multiplied by: 1 now and for the
// normal (t < 0), less the further back (at most 5 weeks).
func (m *Metrics) decayFactor(name string, l map[string]string, t float64) float64 {
	if t < 0 {
		return 1
	}
	var k float64
	quad := false
	switch name {
	case "sanset_powermax_storage_group_write_response_time", "sanset_powermax_storage_group_read_response_time":
		k = 0.5
	case "sanset_powermax_storage_group_host_ios":
		k = 0.3
	case "sanset_powermax_storage_group_host_mbs":
		k = 0.55
	case "sanset_powermax_srp_response_time":
		k = 0.65
	case "sanset_powermax_fe_director_percent_busy",
		"sanset_powerflex_volume_write_latency_ms", "lun_avg_write_latency", "sanset_mds_port_utilization_ratio",
		"sanset_vm_write_latency_ms":
		k = 0.5
	case "sanset_mds_port_crc_errors_total":
		k = 0.8
	case "sanset_powermax_srp_used_bytes":
		k, quad = 0.04, true
	default:
		return 1
	}
	p := m.decayPick()
	var hit bool
	switch name {
	case "sanset_powermax_storage_group_write_response_time", "sanset_powermax_storage_group_read_response_time",
		"sanset_powermax_storage_group_host_ios", "sanset_powermax_storage_group_host_mbs":
		hit = p.sg[l["array"]+"/"+l["id"]]
	case "sanset_powermax_srp_response_time":
		hit = l["array"] == p.srp
	case "sanset_powermax_fe_director_percent_busy":
		hit = l["array"]+"/"+l["id"] == p.fe
	case "sanset_powerflex_volume_write_latency_ms":
		hit = l["system"] == p.pflex
	case "lun_avg_write_latency":
		hit = l["cluster"] == p.ontap
	case "sanset_mds_port_utilization_ratio", "sanset_mds_port_crc_errors_total":
		hit = l["instance"] == p.sw
	case "sanset_vm_write_latency_ms":
		hit = m.vmInCluster(l, p.vmCluster)
	case "sanset_powermax_srp_used_bytes":
		hit = l["array"]+"/"+l["srp"] == p.srpPool
	}
	if !hit {
		return 1
	}
	a := math.Min(5, math.Max(0, (m.now()-t)/decayWeekSec)) // weeks ago
	if quad {
		x := 1 - a/5 // growth faster each week: used = full * (1 - k(1 - x²))
		return 1 - k*(1-x*x)
	}
	// Flat over the last 7 days, so this week (and every page about now) is as before.
	return 1 - k*math.Max(0, a-1)/4
}

var vmClusterIdx weakmap.Map[Estate, map[string]string] // vc/vm -> vc/cluster; not kept past its estate

func (m *Metrics) vmInCluster(l map[string]string, cl string) bool {
	idx, ok := vmClusterIdx.Load(m.E)
	if !ok {
		x := make(map[string]string, len(m.E.VMs))
		for _, v := range m.E.VMs {
			x[v.VC+"/"+v.Name] = v.VC + "/" + v.Cluster
		}
		idx = vmClusterIdx.LoadOrStore(m.E, x)
	}
	return idx[l["vc"]+"/"+l["vm"]] == cl
}
