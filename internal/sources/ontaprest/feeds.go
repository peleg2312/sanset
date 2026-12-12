package ontaprest

import (
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// Feed names: the sanset_source label value each NetApp reader writes. Harvest
// writes none (""). The query layer picks, per cluster and per kind of data,
// the best fresh feed (metrics/netappfeeds.go).
const (
	ViaDirect  = "ontap-rest" // the cluster's own REST API
	ViaAIQUM   = "aiqum"      // Active IQ Unified Manager (OCUM), through its API gateway
	ViaConsole = "console"    // NetApp Console (BlueXP) agent: volumes and capacity only
)

// Kinds every feed says it has, in the marker sanset_ontap_direct_info{kinds}.
const (
	KindsFull    = "inventory,paths,perf,events"
	KindsNoEvent = "inventory,paths,perf"
	KindsConsole = "inventory"
	// Before the first rates (the first cycle only sets the counter base).
	KindsNoPerf      = "inventory,paths,events"
	KindsNoPerfEvent = "inventory,paths"
)

// directSeen: clusters a direct source read well, and when. A cluster read
// directly is not polled again through Unified Manager or Console (the direct
// read wins every kind): only one reader loads it.
var (
	feedMu     sync.Mutex
	directSeen = map[string]time.Time{}
)

// directFresh: how long a good direct read keeps the others off the cluster.
const directFresh = 15 * time.Minute

func markDirect(cluster string, at time.Time) {
	if cluster == "" {
		return
	}
	feedMu.Lock()
	directSeen[strings.ToLower(cluster)] = at
	feedMu.Unlock()
}

// ReadDirectly says whether a direct source read this cluster lately.
func ReadDirectly(cluster string, now time.Time) bool {
	feedMu.Lock()
	defer feedMu.Unlock()
	t, ok := directSeen[strings.ToLower(cluster)]
	return ok && now.Sub(t) < directFresh
}

// DirectClusters lists the clusters read directly lately (probe, tests).
func DirectClusters(now time.Time) []string {
	feedMu.Lock()
	defer feedMu.Unlock()
	var out []string
	for c, t := range directSeen {
		if now.Sub(t) < directFresh {
			out = append(out, c)
		}
	}
	sort.Strings(out)
	return out
}

// retag sets sanset_source on every sample to via (the readers share the
// Harvest-shaped code, which writes ViaDirect) and drops the samples of
// clusters and SVMs left out on Settings > NetApp: they are never stored.
func retag(ss []metrics.Sample, via string) []metrics.Sample {
	ex := metrics.NetAppExcludeSet()
	if via == ViaDirect && !ex {
		return ss
	}
	out := ss[:0]
	for _, s := range ss {
		var cluster, svm string
		for i, l := range s.Labels {
			switch l.Name {
			case SourceLabel:
				if via != ViaDirect {
					s.Labels[i].Value = via
				}
			case "cluster":
				cluster = l.Value
			case "svm", "vserver", "source_vserver":
				if svm == "" {
					svm = l.Value
				}
			}
		}
		if ex && (metrics.NetAppExcluded(cluster, "") || (svm != "" && metrics.NetAppExcluded(cluster, svm))) {
			continue
		}
		out = append(out, s)
	}
	return slices.Clip(out)
}

// ForgetDirect clears the clusters read directly (tests that read one
// cluster both ways in one process).
func ForgetDirect() {
	feedMu.Lock()
	directSeen = map[string]time.Time{}
	feedMu.Unlock()
}
