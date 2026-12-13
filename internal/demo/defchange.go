package demo

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/weakmap"
)

// "Definition changed" markers (docs/definition-changes.md): two upgrades
// whose numbers step while the workload does not.
//
//   - One ONTAP cluster (an OpenShift one, 4 nodes) upgraded 9.15.1P2 -> 9.18.1
//     the way ONTAP does it, HA pair by HA pair: nodes 01 and 02 the night
//     before yesterday (01:30, 02:10), nodes 03 and 04 last night (01:30,
//     02:10). While a node is taken over its partner serves both: node 02's
//     LUN latency is up 60% in the 40 minutes before node 01's giveback (real,
//     short, left out). When the last node is done the cluster's aggregates'
//     used space steps up 20%: the known, cluster-wide show-space change.
//   - One PowerMax array upgraded PowerMaxOS 6079.125.0 -> its version now
//     (last night, 00:30): its storage groups' write response time steps up
//     50%, IOPS and MB/s unchanged.
//
// Both at night, as upgrades are: the routine day's morning rise would
// otherwise move the workload too (and then it is not marked).
const (
	DefChangeONTAP      = "ontap"
	DefChangePMax       = "powermax"
	defONTAPFrom        = "NetApp Release 9.15.1P2: Tue Oct 21 12:00:00 UTC 2026"
	defONTAPTo          = "NetApp Release 9.18.1: Mon Dec 08 12:00:00 UTC 2026"
	defPMaxFrom         = "6079.125.0"
	defONTAPCapStep     = 1.2
	defPMaxLatencyStep  = 1.5
	defPMaxUpgradeIndex = 5 // looked for from here down: an array of the older PowerMaxOS 10 (ArrayVersion)
)

type defPick struct{ cluster, array string }

var defPicks weakmap.Map[Estate, defPick] // not kept past its estate

// DefChangePick names the demo's upgraded ONTAP cluster and PowerMax array.
func (m *Metrics) DefChangePick() (cluster, array string) {
	if d, ok := defPicks.Load(m.E); ok {
		return d.cluster, d.array
	}
	e := m.E
	dp := m.decayPick()
	surgeArr, _ := m.surgeGroup()
	var d defPick
	// An OpenShift (Trident) ONTAP cluster: no planted case and no version
	// the Advisories demo counts on.
	for _, n := range e.NANamespaces {
		if d.cluster == "" || n.Cluster < d.cluster {
			d.cluster = n.Cluster
		}
	}
	busy := map[string]bool{surgeArr: true, dp.srp: true}
	for k := range dp.sg {
		a, _, _ := cutSlash(k)
		busy[a] = true
	}
	if a, _, ok := cutSlash(dp.fe); ok {
		busy[a] = true
	}
	if a, _, ok := cutSlash(dp.srpPool); ok {
		busy[a] = true
	}
	cases := map[string]bool{}
	for _, g := range e.Groups {
		if g.Hot != 0 || g.Pattern != "" || g.IOPSx != 0 || g.IOLimit != 0 || g.ReadFlat {
			cases[g.Array] = true
		}
	}
	order := []int{}
	for i := min(defPMaxUpgradeIndex, len(e.Arrays)-1); i >= 0; i-- {
		order = append(order, i)
	}
	for i := defPMaxUpgradeIndex + 1; i < len(e.Arrays); i++ {
		order = append(order, i)
	}
	for _, i := range order {
		a := e.Arrays[i]
		if !busy[a] && !cases[a] && e.SRPHot[a] == 0 && e.WPHot[a] == 0 && e.ransomRole(GroupInfo{Array: a}) == "" {
			d.array = a
			break
		}
	}
	g := defPicks.LoadOrStore(m.E, d)
	return g.cluster, g.array
}

func indexSlash(s string) int {
	for i := range s {
		if s[i] == '/' {
			return i
		}
	}
	return len(s)
}

func cutSlash(s string) (string, string, bool) {
	i := indexSlash(s)
	if i >= len(s) {
		return s, "", false
	}
	return s[:i], s[i+1:], true
}

// DefONTAPNodes is how many nodes the upgraded ONTAP cluster has.
const DefONTAPNodes = 4

// DefONTAPNode is the name of node i (0-based) of the upgraded cluster.
func DefONTAPNode(cluster string, i int) string { return fmt.Sprintf("%s-%02d", cluster, i+1) }

// DefONTAPNodeAt is when node i (0-based) of the upgraded cluster got its
// storage back on 9.18.1: pair 1 two nights ago, pair 2 last night.
func (m *Metrics) DefONTAPNodeAt(i int) time.Time {
	return time.Unix(int64(m.defNodeAt(i)), 0)
}

func (m *Metrics) defNodeAt(i int) float64 {
	now := m.now()
	l := localAt(now)
	days, mi := 2, 30
	if i >= 2 {
		days = 1
	}
	h := 1
	if i%2 == 1 {
		h, mi = 2, 10
	}
	d := l.AddDate(0, 0, -days)
	at := time.Date(d.Year(), d.Month(), d.Day(), h, mi, 0, 0, l.Location())
	return now - l.Sub(at).Seconds()
}

// DefChangeAt is when the demo upgraded the ONTAP cluster (its last node) or the PowerMax array.
func (m *Metrics) DefChangeAt(which string) time.Time {
	return time.Unix(int64(m.defChangeAt(which)), 0)
}

// defChangeAt: a local night time 1 (PowerMax, 00:30) or 2 (ONTAP, 01:30)
// days back, in sample time (unix seconds).
func (m *Metrics) defChangeAt(which string) float64 {
	if which == DefChangeONTAP {
		return m.defNodeAt(DefONTAPNodes - 1)
	}
	now := m.now()
	l := localAt(now)
	days, h, mi := 1, 0, 30
	if which == DefChangeONTAP {
		days, h, mi = 2, 1, 30
	}
	d := l.AddDate(0, 0, -days)
	at := time.Date(d.Year(), d.Month(), d.Day(), h, mi, 0, 0, l.Location())
	return now - l.Sub(at).Seconds()
}

// defchangeFactor is what a value at t is multiplied by: the step after the
// upgrade (1 before it, and for the normal, t < 0).
func (m *Metrics) defchangeFactor(name string, l map[string]string, t float64) float64 {
	if t < 0 {
		return 1
	}
	switch name {
	case "aggr_space_used":
		if cl, _ := m.DefChangePick(); cl != "" && l["cluster"] == cl && t >= m.defChangeAt(DefChangeONTAP) {
			return defONTAPCapStep
		}
	case "lun_avg_write_latency":
		// Node 01 taken over before its giveback: node 02 serves both.
		if cl, _ := m.DefChangePick(); cl != "" && l["cluster"] == cl && l["node"] == DefONTAPNode(cl, 1) {
			if g := m.defNodeAt(0); t >= g-40*60 && t < g {
				return 1.6
			}
		}
	case "sanset_powermax_storage_group_write_response_time", "sanset_powermax_device_write_response_time":
		if _, a := m.DefChangePick(); a != "" && l["array"] == a && t >= m.defChangeAt(DefChangePMax) {
			return defPMaxLatencyStep
		}
	}
	return 1
}

// defNodeVersionGen: node i's version series before (old) or after its giveback.
func (m *Metrics) defNodeVersionGen(i int, old bool) func(float64) float64 {
	return func(t float64) float64 {
		if on := t >= 0 && t < m.defNodeAt(i); on == old {
			return 1
		}
		return math.NaN()
	}
}

// defVersionGen: the version a series carries before (old) or after the upgrade,
// and whether this object was upgraded. f answers 1 while the version was on.
func (m *Metrics) defVersionGen(which string, old bool) func(float64) float64 {
	return func(t float64) float64 {
		on := t >= 0 && t < m.defChangeAt(which) // the old version is on (never for the normal, t < 0)
		if on == old {
			return 1
		}
		return math.NaN()
	}
}

// An unplanned takeover (docs/definition-changes.md, "A takeover is not an
// upgrade"): on another ONTAP cluster, node A failed yesterday at 14:10 and
// was taken over by its partner B for 50 minutes, on the same version. The
// Definition changes page lists it as a takeover that is not an upgrade, the
// ONTAP events show it, and nothing is marked.
const defFailMinutes = 50

// DefTakeoverPick: the cluster and the failed node and its partner ("" none).
func (m *Metrics) DefTakeoverPick() (cluster, node, partner string) {
	up, _ := m.DefChangePick()
	nodes := map[string][]string{}
	for _, v := range m.E.NAVols {
		if v.Cluster == "" || v.Node == "" || v.Cluster == up || v.Cluster == naCluster || slices.Contains(nodes[v.Cluster], v.Node) {
			continue
		}
		nodes[v.Cluster] = append(nodes[v.Cluster], v.Node)
	}
	for cl, ns := range nodes {
		if len(ns) < 2 || cl <= cluster && cluster != "" {
			continue
		}
		slices.Sort(ns)
		cluster, node, partner = cl, ns[0], ns[1]
	}
	return cluster, node, partner
}

// defFailAt: the failure's start, yesterday 14:10 local.
func (m *Metrics) defFailAt() float64 {
	now := m.now()
	l := localAt(now)
	d := l.AddDate(0, 0, -1)
	at := time.Date(d.Year(), d.Month(), d.Day(), 14, 10, 0, 0, l.Location())
	return now - l.Sub(at).Seconds()
}

// takeoverSeries answers the takeover reads (node_labels by state or
// partner, Harvest's node_new_status); ok false: not one of them.
func (m *Metrics) takeoverSeries(q string, start, end float64, step time.Duration) ([]metrics.Series, bool) {
	state := strings.Contains(q, "node_labels{state=")
	partner := strings.Contains(q, `node_labels{ha_partner!=""}`)
	if !state && !partner && !strings.Contains(q, "node_new_status") {
		return nil, false
	}
	out := []metrics.Series{}
	cl, n, p := m.DefTakeoverPick()
	if cl == "" || !state && !partner {
		return out, true
	}
	l := map[string]string{"cluster": cl, "node": n, "ha_partner": p}
	s := metrics.Series{Labels: l}
	from := m.defFailAt()
	for t := start; t <= end; t += step.Seconds() {
		if partner || t >= from && t < from+defFailMinutes*60 {
			s.Points = append(s.Points, [2]float64{t, 1})
		}
	}
	if partner {
		out = append(out, s, metrics.Series{Labels: map[string]string{"cluster": cl, "node": p, "ha_partner": n}, Points: s.Points})
	} else if len(s.Points) > 0 {
		out = append(out, s)
	}
	return out, true
}
