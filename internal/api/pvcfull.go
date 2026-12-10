package api

// PVC fullness (docs/capacity-surge.md): how full the filesystem inside
// each OpenShift claim is, from the clusters' own Prometheus (the collector
// stores kubelet_volume_stats_* as sanset_pvc_*_bytes when a cluster has a
// thanos_url). The array never sees this: a PVC 97% full on a volume the
// array calls 20% used is an application problem; a 2 TiB PVC 3% used is
// space to give back. GET /api/ocp/pvcfull, cached 10 minutes.

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"time"
)

// PVCFull is one claim's fullness and what holds it on the arrays.
type PVCFull struct {
	Cluster, Namespace, Claim string
	Used, Capacity            float64 // bytes, as the kubelet sees the filesystem
	Pct                       float64
	Array                     string `json:",omitempty"` // e.g. PowerMax array/SG, PowerFlex system/volume, ONTAP FlexVol
}

type pvcFullResp struct {
	Full, Empty           []PVCFull // at most 100 each per cluster
	FullN, EmptyN, Claims int
	FullBy, EmptyBy       map[string]int // the same counts per cluster: a picked cluster's own number
	Clusters              []string       // clusters that report fullness
	FullPct, EmptyPct     float64
	EmptyGiB              float64
	At                    time.Time
}

const pvcListMax = 100

func (s *Server) pvcFull(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errMetricsOff)
		return
	}
	v, err := s.loadPVCFull()
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, v)
}

func (s *Server) loadPVCFull() (*pvcFullResp, error) {
	return s.pvcCache.getTTL("all", 10*time.Minute, func() (*pvcFullResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		key := func(l map[string]string) string { return l["instance"] + "\x00" + l["namespace"] + "/" + l["pvc"] }
		used, err := s.instant(ctx, "max by (instance, namespace, pvc) (last_over_time(sanset_pvc_used_bytes[1h]))", key)
		if err != nil {
			return nil, err
		}
		capa, err := s.instant(ctx, "max by (instance, namespace, pvc) (last_over_time(sanset_pvc_capacity_bytes[1h]))", key)
		if err != nil {
			return nil, err
		}
		where := map[string]string{}
		if s.Snaps != nil {
			if ref, err := s.Snaps.Acquire(); err == nil {
				if pvs, err := ref.Snap.PVLinks(ctx); err == nil {
					for _, p := range pvs {
						a := p.ONTAPVolume
						switch {
						case len(p.Groups) > 0:
							a = p.Groups[0]
						case p.PFVolume != "":
							a = p.PFVolume
						}
						where[p.Cluster+"\x00"+p.Claim] = a
					}
				}
				ref.Release()
			}
		}
		return buildPVCFull(used, capa, where, lim().PVCFullPct, lim().PVCEmptyPct, lim().PVCEmptyGiB), nil
	})
}

// buildPVCFull sorts the claims into full and barely used.
func buildPVCFull(used, capa map[string]float64, where map[string]string, fullPct, emptyPct, emptyGiB float64) *pvcFullResp {
	out := &pvcFullResp{Full: []PVCFull{}, Empty: []PVCFull{}, FullBy: map[string]int{}, EmptyBy: map[string]int{}, Clusters: []string{}, FullPct: fullPct, EmptyPct: emptyPct, EmptyGiB: emptyGiB, At: time.Now().UTC()}
	clusters := map[string]bool{}
	for k, u := range used {
		c, ok := capa[k]
		if !ok || c <= 0 {
			continue
		}
		cl, claim, _ := strings.Cut(k, "\x00")
		ns, name, _ := strings.Cut(claim, "/")
		clusters[cl] = true
		out.Claims++
		p := PVCFull{Cluster: cl, Namespace: ns, Claim: name, Used: u, Capacity: c, Pct: round2(100 * u / c), Array: where[k]}
		switch {
		case p.Pct >= fullPct:
			out.Full = append(out.Full, p)
			out.FullBy[cl]++
		case p.Pct < emptyPct && c >= emptyGiB*(1<<30):
			out.Empty = append(out.Empty, p)
			out.EmptyBy[cl]++
		}
	}
	slices.SortFunc(out.Full, func(a, b PVCFull) int { return cmp.Or(cmp.Compare(b.Pct, a.Pct), cmp.Compare(a.Claim, b.Claim)) })
	slices.SortFunc(out.Empty, func(a, b PVCFull) int {
		return cmp.Or(cmp.Compare(b.Capacity-b.Used, a.Capacity-a.Used), cmp.Compare(a.Claim, b.Claim))
	})
	out.FullN, out.EmptyN = len(out.Full), len(out.Empty)
	// At most pvcListMax per cluster, so a picked cluster is never short because another one is fuller.
	out.Full, out.Empty = capPerCluster(out.Full), capPerCluster(out.Empty)
	for c := range clusters {
		out.Clusters = append(out.Clusters, c)
	}
	slices.Sort(out.Clusters)
	return out
}

// capPerCluster keeps the first pvcListMax claims of each cluster, in the order given.
func capPerCluster(in []PVCFull) []PVCFull {
	n := map[string]int{}
	out := make([]PVCFull, 0, min(len(in), pvcListMax))
	for _, p := range in {
		if n[p.Cluster]++; n[p.Cluster] <= pvcListMax {
			out = append(out, p)
		}
	}
	return out
}
