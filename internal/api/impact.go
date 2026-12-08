package api

import (
	"sort"

	"github.com/peleg2312/sanset/internal/topology"
)

// ImpactCluster is one compute cluster's share of an impact.
type ImpactCluster struct {
	Cluster                    string
	LoseAccess, LoseRedundancy int
}

// impactPage groups an impact by cluster and pages each list (a fabric can
// touch every VM of the estate).
func impactPage(im *topology.Impact, cluster string, accessOff, redundancyOff, limit int) map[string]any {
	by := map[string]*ImpactCluster{}
	get := func(c string) *ImpactCluster {
		if by[c] == nil {
			by[c] = &ImpactCluster{Cluster: c}
		}
		return by[c]
	}
	for _, v := range im.LoseAccess {
		get(v.Cluster).LoseAccess++
	}
	for _, v := range im.LoseRedundancy {
		get(v.Cluster).LoseRedundancy++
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
		return a.Cluster < b.Cluster
	})
	filter := func(vs []topology.ImpactVM) []topology.ImpactVM {
		if cluster == "" {
			return vs
		}
		var out []topology.ImpactVM
		for _, v := range vs {
			if v.Cluster == cluster {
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
		"ByZoning": im.ByZoning, "ByZoningNote": im.ByZoningNote,
		"LoseAccessCount": len(im.LoseAccess), "LoseRedundancyCount": len(im.LoseRedundancy),
		"LoseAccessHosts": len(hostSet), "LoseAccessHostNames": hostNames,
		"Clusters": clusters, "Cluster": cluster,
		"LoseAccessTotal": len(access), "LoseRedundancyTotal": len(redundancy),
		"LoseAccess": page(access, accessOff), "LoseRedundancy": page(redundancy, redundancyOff),
		"AccessOffset": min(accessOff, len(access)), "RedundancyOffset": min(redundancyOff, len(redundancy)), "Limit": limit,
	}
}
