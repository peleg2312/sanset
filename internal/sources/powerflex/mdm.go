package powerflex

// MDM cluster state and provisioned space, from reads SANset already makes:
// no new PowerFlex call.
//
//   - MDM cluster: the System object (GET /api/types/System/instances, hourly)
//     carries mdmCluster {clusterState, clusterMode, goodNodesNum,
//     goodReplicasNum, master, slaves, tieBreakers} (goscaleio types/v1
//     MdmCluster). CHECK ON SITE: 4.x/5.x and PowerFlex Manager answers.
//   - SDS maintenanceState / softwareVersionInfo and device errorState /
//     deviceState: extra fields of the Sds and Device lists already read.
//   - Provisioned (subscribed) per pool: the sum of the sizes of the volumes
//     the inventory already lists (snapshots left out: they share their
//     volume's VTree), re-emitted every cycle.

import (
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// MDMCluster is the MDM cluster's state when the inventory was read.
type MDMCluster struct {
	State        string   `json:"state,omitempty"` // ClusteredNormal, ClusteredDegraded, NotClustered, ...
	Mode         string   `json:"mode,omitempty"`  // OneNode, ThreeNodes, FiveNodes
	GoodNodes    *int     `json:"good_nodes,omitempty"`
	GoodReplicas *int     `json:"good_replicas,omitempty"`
	Versions     []string `json:"versions,omitempty"` // distinct versionInfo of master, slaves and tie breakers
}

type wireMDMNode struct {
	VersionInfo string `json:"versionInfo"`
}

// wireMDM is the part of mdmCluster SANset reads beyond the master's version.
type wireMDM struct {
	ClusterState string        `json:"clusterState"`
	ClusterMode  string        `json:"clusterMode"`
	GoodNodes    lnum          `json:"goodNodesNum"`
	GoodReplicas lnum          `json:"goodReplicasNum"`
	Slaves       []wireMDMNode `json:"slaves"`
	TieBreakers  []wireMDMNode `json:"tieBreakers"`
}

// cluster is the MDM cluster, nil when the object carries none of it.
func (w wireMDM) cluster(master string) *MDMCluster {
	m := &MDMCluster{State: strings.TrimSpace(w.ClusterState), Mode: strings.TrimSpace(w.ClusterMode)}
	if w.GoodNodes.OK {
		n := int(w.GoodNodes.Int())
		m.GoodNodes = &n
	}
	if w.GoodReplicas.OK {
		n := int(w.GoodReplicas.Int())
		m.GoodReplicas = &n
	}
	for _, v := range append([]string{master}, nodeVersions(w.Slaves, w.TieBreakers)...) {
		if v = strings.TrimSpace(v); v != "" && !slices.Contains(m.Versions, v) {
			m.Versions = append(m.Versions, v)
		}
	}
	slices.Sort(m.Versions)
	if m.State == "" && m.Mode == "" && m.GoodNodes == nil {
		return nil // only a version: the state was not sent
	}
	return m
}

func nodeVersions(ls ...[]wireMDMNode) []string {
	var out []string
	for _, l := range ls {
		for _, n := range l {
			out = append(out, n.VersionInfo)
		}
	}
	return out
}

// MDMStateBad says whether a cluster state is clearly not healthy.
// Only known words count: an unknown value is unknown, not bad.
func MDMStateBad(state string) bool {
	l := strings.ToLower(strings.TrimSpace(state))
	return strings.Contains(l, "degraded") || strings.Contains(l, "notclustered") || strings.Contains(l, "not clustered") || strings.Contains(l, "fail")
}

// SDSInMaintenance says whether a maintenanceState is a maintenance mode
// (entering, in, or leaving it).
func SDSInMaintenance(state string) bool {
	l := strings.ToLower(strings.TrimSpace(state))
	return l != "" && l != "nomaintenance" && strings.Contains(l, "maintenance")
}

// DeviceErrorBad says whether a device errorState names an error.
func DeviceErrorBad(state string) bool {
	l := strings.ToLower(strings.TrimSpace(state))
	return l != "" && l != "noerror" && l != "none" && l != "normal"
}

// poolProvisioned: per pool, the volumes' provisioned size (all, thin and
// thick), from the inventory. A pool with no volume reports 0 (that is read).
func poolProvisioned(inv *Inventory, now time.Time) []metrics.Sample {
	if inv == nil || len(inv.Pools) == 0 {
		return nil
	}
	type sums struct{ all, thin, thick float64 }
	per := map[string]*sums{}
	for _, p := range inv.Pools {
		per[p.ID] = &sums{}
	}
	for _, v := range inv.Volumes {
		s := per[v.PoolID]
		if s == nil || v.IsSnapshot() {
			continue
		}
		b := float64(v.SizeInKb) * 1024
		s.all += b
		switch t := strings.ToLower(v.VolumeType); {
		case strings.HasPrefix(t, "thin"):
			s.thin += b
		case strings.HasPrefix(t, "thick"):
			s.thick += b
		}
	}
	names := inv.PoolLabels()
	var out []metrics.Sample
	for _, p := range inv.Pools {
		s := per[p.ID]
		l := []metrics.Label{metrics.L("instance", inv.Name), metrics.L("system", inv.System), metrics.L("pool", names[p.ID])}
		out = append(out,
			metrics.NewSample("sanset_powerflex_pool_subscribed_bytes", s.all, now, l...),
			metrics.NewSample("sanset_powerflex_pool_thin_provisioned_bytes", s.thin, now, l...),
			metrics.NewSample("sanset_powerflex_pool_thick_provisioned_bytes", s.thick, now, l...))
	}
	return out
}
