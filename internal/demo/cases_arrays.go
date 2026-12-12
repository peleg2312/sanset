package demo

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

// Array state causes (internal/api/diagnose_arrays.go): one VM each, on an
// ONTAP node, aggregate, PowerMax array or ESXi host no other case touches.
//
//	app-na-takeover          LUN on ntap-01-31; its HA partner ntap-01-32 is taken over since the incident
//	app-na-aggr-full         LUN on aggr1_33 (ntap-01-33), 93 % full, writes wait in WAFL suspends
//	app-pmax-srp-full        its array's SRP at 96 %: group writes slow, reads normal
//	app-pf-sdc-disconnected  its host's PowerFlex SDC disconnected from the MDM, volume slow

const (
	arrTONode, arrTODown = "ntap-01-31", "ntap-01-32" // the takeover case's node and its taken-over partner
	arrFullNode          = "ntap-01-33"               // the full aggregate's node (aggr1_33)
	arrAggrFull          = 0.93                       // its space used
	arrSRPFull           = 0.96                       // the full SRP's space used
)

// arraysCases plants the cases (cases.go, after every other case).
func (p *picker) arraysCases(pf *powerflex.Inventory, sdc map[string]string, group func(*VMInfo) *GroupInfo, naCase func(code, story string, l NALun) *VMInfo) {
	e := p.e
	naCase("takeover", "ONTAP node runs alone: its HA partner is taken over", NALun{Hot: 5.5, Node: arrTONode})
	suspend := map[string]float64{"Suspend": 0.75}
	for k, x := range naNormalDelay {
		suspend[k] = x * 0.25
	}
	naCase("aggr-full", "ONTAP aggregate 93% full: writes wait for free space (long CPs)", NALun{Hot: 5.5, Node: arrFullNode, Delay: suspend})

	if v := p.pick("pmax-srp-full", "PowerMax SRP 96% full: writes wait for space allocation, reads normal", "array", false); v != nil {
		if e.srpFull == nil {
			e.srpFull = map[string]bool{}
		}
		e.srpFull[v.Array] = true
		g := group(v)
		g.Hot, g.ReadFlat = 4.8, true
		v.Hot, v.ReadFlat = 5.6, true
	}

	// PowerFlex: a host of its own (its SDC is the fault), a pool and volume of its own.
	if v := p.pick("pf-sdc-disconnected", "PowerFlex SDC on the VM's host cut off from the MDM", "host", false); v != nil {
		const code = "pf-sdc-disconnected"
		pool := PFPool{System: pfSystem, Name: "SP_SDC_DISCONNECTED", IOPS: 20000 + 30000*frac(code)}
		e.PFPools = append(e.PFPools, pool)
		pid := fmt.Sprintf("%016x", h32(pool.Name))
		pf.Pools = append(pf.Pools, powerflex.Pool{ID: pid, Name: pool.Name})
		vid := fmt.Sprintf("%08x%08x", h32(code), h32(v.Name))
		vol := PFVolume{System: pfSystem, Pool: pool.Name, Name: "vol_" + v.Name, Base: 0.5 + 0.5*frac(v.Name), Hot: 6, IOPS: 800 + 2000*frac(vid)}
		e.PFCaseVols = append(e.PFCaseVols, vol)
		key := v.VC + "/" + v.Host
		if sdc[key] == "" {
			sdc[key] = fmt.Sprintf("%016x", h32(key))
			pf.SDCs = append(pf.SDCs, powerflex.SDC{ID: sdc[key], Name: v.Host, IP: fmt.Sprintf("10.40.%d.%d", h32(key)%250, h32(key+"i")%250), OS: "ESXi"})
		}
		for i := range pf.SDCs {
			if pf.SDCs[i].ID == sdc[key] {
				pf.SDCs[i].State = "Disconnected"
			}
		}
		pf.Volumes = append(pf.Volumes, powerflex.Volume{ID: vid, Name: vol.Name, SizeInKb: 2 << 30, PoolID: pid, VolumeType: "ThinProvisioned", SDCs: []string{sdc[key]}})
		p.addRDM(v, "eui."+pfSystemID+vid)
		v.Hot = 6.4
	}
}

// fillSRPs fills the SRPs of the pmax-srp-full case's array (estate.go,
// once the SRPs are made).
func (e *Estate) fillSRPs() {
	for i := range e.SRPs {
		if e.srpFull[e.SRPs[i].Array] {
			e.SRPs[i].Used, e.SRPs[i].PerDay = arrSRPFull*e.SRPs[i].Total, 0
		}
	}
}

// arrAggrFullOf: the space used share of a full case aggregate (0: not one).
func (e *Estate) arrAggrFullOf(cluster, aggr string) float64 {
	if cluster == naCluster && aggr == "aggr1_"+strings.TrimPrefix(arrFullNode, naCluster+"-") && e.hasNANode(arrFullNode) {
		return arrAggrFull
	}
	return 0
}

func (e *Estate) hasNANode(n string) bool {
	for _, l := range e.NALuns {
		if l.Cluster == naCluster && l.Node == n {
			return true
		}
	}
	return false
}

// naHAPartner: the demo's HA pairs are 01/02, 03/04, ...
func naHAPartner(node string) string {
	i := strings.LastIndex(node, "-")
	n, err := strconv.Atoi(node[i+1:])
	if i < 0 || err != nil {
		return ""
	}
	if n%2 == 1 {
		n++
	} else {
		n--
	}
	return fmt.Sprintf("%s-%02d", node[:i], n)
}

// arraysSeries answers the diagnosis' HA state read (node_labels by
// cluster, node, ha_partner and state): every demo ONTAP node up, with its
// partner, except the takeover case's partner, taken over since the
// incident; and Harvest's health_ha_alerts for the node left running.
// ok false: neither read.
func (m *Metrics) arraysSeries(q string, start, end float64, step time.Duration) ([]metrics.Series, bool) {
	e := m.E
	inc := m.Incident
	if inc.IsZero() {
		inc = time.Unix(int64(m.now()), 0).Add(-50 * time.Minute)
	}
	to := e.hasNANode(arrTONode)
	if strings.Contains(q, "health_ha_alerts") {
		// Harvest's Health template: the node left running cannot be taken
		// over while its partner is (internal/api/hacheck.go).
		out := []metrics.Series{}
		if to {
			s := metrics.Series{Labels: map[string]string{"cluster": naCluster, "node": arrTONode, "partner": arrTODown, "takeover_possible": "false",
				"state_description": "Takeover is not possible: partner " + arrTODown + " is taken over"}}
			for t := start; t <= end+0.5; t += step.Seconds() {
				if t >= float64(inc.Unix()) {
					s.Points = append(s.Points, [2]float64{t, 1})
				}
			}
			if len(s.Points) > 0 {
				out = append(out, s)
			}
		}
		return out, true
	}
	if !strings.Contains(q, "by (cluster, node, ha_partner, state)") || !strings.Contains(q, "node_labels{") {
		return nil, false
	}
	var ms [][]string
	if i := strings.Index(q, "node_labels{"); i >= 0 {
		sel := q[i+len("node_labels{"):]
		if j := strings.Index(sel, "}"); j >= 0 {
			ms = reMatcher.FindAllStringSubmatch(sel[:j], -1)
		}
	}
	cms := compile(ms)
	nodes := map[string]bool{}
	for _, n := range naNodes {
		nodes[n] = true
	}
	for _, l := range e.NALuns {
		if l.Cluster == naCluster && l.Node != "" {
			nodes[l.Node], nodes[naHAPartner(l.Node)] = true, true
		}
	}
	out := []metrics.Series{}
	for n := range nodes {
		for _, st := range []string{"up", "taken_over"} {
			l := map[string]string{"cluster": naCluster, "node": n, "ha_partner": naHAPartner(n), "state": st}
			if !match(l, cms) {
				continue
			}
			s := metrics.Series{Labels: l}
			for t := start; t <= end+0.5; t += step.Seconds() {
				// last_over_time(...[20m]): the state seen in the 20 minutes up to t.
				down := to && n == arrTODown && t >= float64(inc.Unix())
				was := to && n == arrTODown && t-1200 >= float64(inc.Unix())
				if st == "taken_over" && down || st == "up" && !was {
					s.Points = append(s.Points, [2]float64{t, 1})
				}
			}
			if len(s.Points) > 0 {
				out = append(out, s)
			}
		}
	}
	return out, true
}
