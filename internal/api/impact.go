package api

import (
	"context"
	"sort"

	"github.com/peleg2312/sanset/internal/topology"
)

// ImpactCluster is one compute cluster's share of an impact.
type ImpactCluster struct {
	// VC is the cluster's vCenter: cluster names repeat across vCenters
	// ("Cluster01", "PROD"), and one switch or fabric reaches all of them.
	VC, Cluster                string
	LoseAccess, LoseRedundancy int
}

// impactPage groups an impact by cluster and pages each list (a fabric can
// touch every VM of the estate).
// clusterVC narrows cluster to one vCenter's ("" = that name in any vCenter).
func impactPage(im *topology.Impact, cluster, clusterVC string, accessOff, redundancyOff, limit int) map[string]any {
	by := map[[2]string]*ImpactCluster{}
	get := func(v topology.ImpactVM) *ImpactCluster {
		k := [2]string{v.VC, v.Cluster}
		if by[k] == nil {
			by[k] = &ImpactCluster{VC: v.VC, Cluster: v.Cluster}
		}
		return by[k]
	}
	for _, v := range im.LoseAccess {
		get(v).LoseAccess++
	}
	for _, v := range im.LoseRedundancy {
		get(v).LoseRedundancy++
	}
	clusters := make([]ImpactCluster, 0, len(by))
	for _, c := range by {
		clusters = append(clusters, *c)
	}
	sort.Slice(clusters, func(i, j int) bool {
		a, b := clusters[i], clusters[j]
		if a.LoseAccess != b.LoseAccess {
			return a.LoseAccess > b.LoseAccess
		}
		if a.LoseRedundancy != b.LoseRedundancy {
			return a.LoseRedundancy > b.LoseRedundancy
		}
		if a.Cluster != b.Cluster {
			return a.Cluster < b.Cluster
		}
		return a.VC < b.VC
	})
	filter := func(vs []topology.ImpactVM) []topology.ImpactVM {
		if cluster == "" {
			return vs
		}
		var out []topology.ImpactVM
		for _, v := range vs {
			if v.Cluster == cluster && (clusterVC == "" || v.VC == clusterVC) {
				out = append(out, v)
			}
		}
		return out
	}
	page := func(vs []topology.ImpactVM, off int) []topology.ImpactVM {
		off = min(off, len(vs))
		return vs[off:min(off+limit, len(vs))]
	}
	access, redundancy := filter(im.LoseAccess), filter(im.LoseRedundancy)
	// Hosts of every VM that loses access (not only the page shown): a host
	// is vCenter + name, names repeat across vCenters.
	hostSet := map[[2]string]bool{}
	for _, v := range im.LoseAccess {
		hostSet[[2]string{v.VC, v.Host}] = true
	}
	var hostNames []string
	if len(hostSet) <= 3 {
		for h := range hostSet {
			hostNames = append(hostNames, h[1])
		}
		sort.Strings(hostNames)
	}
	return map[string]any{
		"Target": im.Target, "Lanes": im.Lanes, "Unknown": im.Unknown, "UnknownWhy": im.UnknownWhy, "Transit": im.Transit, "PowerFlex": im.PowerFlex,
		"StaleSwitches": im.StaleSwitches, "StaleDomains": im.StaleDomains, "StaleNote": im.StaleNote, "CheckFirst": im.CheckFirst,
		"ByZoning": im.ByZoning, "ByZoningNote": im.ByZoningNote, "PathsCut": im.PathsCut,
		"LoseAccessCount": len(im.LoseAccess), "LoseRedundancyCount": len(im.LoseRedundancy),
		"LoseAccessHosts": len(hostSet), "LoseAccessHostNames": hostNames,
		"Clusters": clusters, "Cluster": cluster, "ClusterVC": clusterVC,
		"LoseAccessTotal": len(access), "LoseRedundancyTotal": len(redundancy),
		"LoseAccess": page(access, accessOff), "LoseRedundancy": page(redundancy, redundancyOff),
		"AccessOffset": min(accessOff, len(access)), "RedundancyOffset": min(redundancyOff, len(redundancy)), "Limit": limit,
	}
}

// degradedHosts is every host that already runs with a path down (the Hosts
// tab's Path problems: no path, one fabric only, or an HBA down), keyed
// vCenter + name. A host there that loses access to a switch or FI lost its
// other path before the change, not because of it.
func degradedHosts(ctx context.Context, t *topology.Snapshot) (map[[2]string]bool, error) {
	why, err := degradedHostReasons(ctx, t)
	if err != nil {
		return nil, err
	}
	out := make(map[[2]string]bool, len(why))
	for k := range why {
		out[k] = true
	}
	return out, nil
}

// degradedHostReasons is degradedHosts with why each host is degraded
// (topology.DegradedOf from the list's path state; the host page names the HBAs).
func degradedHostReasons(ctx context.Context, t *topology.Snapshot) (map[[2]string]*topology.HostDegraded, error) {
	out := map[[2]string]*topology.HostDegraded{}
	for off := 0; ; off += 500 {
		rows, total, err := t.ListHostsFilter(ctx, topology.HostFilter{Paths: "problem"}, topology.Page{Offset: off, Limit: 500})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if d := topology.DegradedOf(r.Paths, nil); d != nil {
				out[[2]string{r.VC, r.Name}] = d
			}
		}
		if len(rows) == 0 || off+len(rows) >= total {
			return out, nil
		}
	}
}

// alreadyDown counts the hosts of the VMs that lose access that already had
// a path down, and names them "vc/host" so the lists can mark their rows.
func alreadyDown(lose []topology.ImpactVM, degraded map[[2]string]bool) (int, []string) {
	seen := map[[2]string]bool{}
	var refs []string
	for _, v := range lose {
		k := [2]string{v.VC, v.Host}
		if degraded[k] && !seen[k] {
			seen[k] = true
			refs = append(refs, v.VC+"/"+v.Host)
		}
	}
	sort.Strings(refs)
	return len(refs), refs
}
