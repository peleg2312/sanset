package metrics

import (
	"context"
	"sort"
	"sync/atomic"

	"github.com/peleg2312/sanset/internal/config"
)

// NetApp clusters and SVMs left out (Settings > NetApp, config
// netapp_exclude, docs/netapp-exclude.md). Every read of a Harvest metric
// goes through VMClient.QueryRange, which drops the answer series of an
// excluded cluster, or of an excluded SVM of a cluster, so topology (the
// ONTAP inventory), diagnosis, capacity, reclaim and every page lose them
// in this one place. Series aggregated past cluster (no cluster label) are
// kept; a series aggregated past svm (an aggregate's, a node's) is the
// cluster's and stays unless the whole cluster is excluded.

type naExclude struct {
	clusters map[string]bool
	svms     map[[2]string]bool
}

var naEx atomic.Pointer[naExclude]

// SetNetAppExclude sets the list; every SANset mode calls it on each config
// load and reload.
func SetNetAppExclude(l []config.NetAppExclude) {
	if len(l) == 0 {
		naEx.Store(nil)
		return
	}
	x := &naExclude{clusters: map[string]bool{}, svms: map[[2]string]bool{}}
	for _, e := range l {
		if e.SVM == "" {
			x.clusters[e.Cluster] = true
		} else {
			x.svms[[2]string{e.Cluster, e.SVM}] = true
		}
	}
	naEx.Store(x)
}

// NetAppExcluded says whether this cluster (svm "") or SVM is left out.
func NetAppExcluded(cluster, svm string) bool {
	x := naEx.Load()
	if x == nil || cluster == "" {
		return false
	}
	cluster, _ = SplitNetApp(cluster) // "name@site" is the cluster "name"
	return x.clusters[cluster] || (svm != "" && x.svms[[2]string{cluster, svm}])
}

// NetAppExcludedClusters lists the clusters left out whole, sorted: for the
// alert drafts, whose queries Grafana runs without SANset's filter.
func NetAppExcludedClusters() []string {
	x := naEx.Load()
	if x == nil {
		return nil
	}
	out := make([]string, 0, len(x.clusters))
	for c := range x.clusters {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// NetAppExcludeSet says whether anything is excluded.
func NetAppExcludeSet() bool { return naEx.Load() != nil }

type allNetAppKey struct{}

// WithAllNetApp is a context whose Harvest reads keep excluded clusters
// and SVMs: for Settings > NetApp, which lists everything Harvest has.
func WithAllNetApp(ctx context.Context) context.Context {
	return context.WithValue(ctx, allNetAppKey{}, true)
}

// dropNetAppExcluded removes the series of excluded clusters and SVMs from
// the answer of a Harvest query.
func dropNetAppExcluded(ctx context.Context, ser []Series) []Series {
	if naEx.Load() == nil || len(ser) == 0 || ctx.Value(allNetAppKey{}) != nil {
		return ser
	}
	out := ser[:0]
	for _, s := range ser {
		svm := s.Labels["svm"]
		if svm == "" {
			svm = s.Labels["vserver"]
		}
		if !NetAppExcluded(s.Labels["cluster"], svm) {
			out = append(out, s)
		}
	}
	return out
}
