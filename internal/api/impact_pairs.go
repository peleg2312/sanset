package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// GET /api/impact/pairs: the two-failure sweep (docs/failure-pairs.md).
// Every pair of failure units that cuts VMs off their storage, ranked by
// VMs, PVs, hosts lost, and per ESXi cluster how far it is from an outage.
// One sweep per snapshot (cached); pages, site and kind filters cut it.
//
//	site=maof          only that site's VMs
//	kind=switch,fi     pairs holding one of these kinds (topology.PairKinds)
//	nohba=1            leave out "one HBA + X" rows
//	q=mds-a-01         pairs whose units name this
//	sort=-vms          -vms (default), -pvs, -hosts
//	offset, limit      the pair page (default 50, at most 500)
//	coffset, climit    the cluster page (default 20, at most 500)
func (s *Server) impactPairs(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	site, err := siteParam(w, r, t)
	if err != nil {
		return nil, err
	}
	q := r.URL.Query()
	var kinds []string
	for _, k := range strings.Split(q.Get("kind"), ",") {
		if k = strings.TrimSpace(k); k == "" {
			continue
		}
		if !slices.Contains(topology.PairKinds, k) {
			return nil, httpErr{http.StatusBadRequest, errors.New("kind must be among " + strings.Join(topology.PairKinds, ", "))}
		}
		kinds = append(kinds, k)
	}
	sw, err := s.pairSweep(t)
	if err != nil {
		return nil, err
	}
	srt := strings.TrimPrefix(q.Get("sort"), "-")
	if srt != "" && srt != "vms" && srt != "pvs" && srt != "hosts" {
		return nil, httpErr{http.StatusBadRequest, errors.New("sort must be -vms, -pvs or -hosts")}
	}
	return pairsPage(sw, site, kinds, q.Get("nohba") == "1", strings.TrimSpace(q.Get("q")), srt,
		intParam(r, "offset", 0, 1<<30), intParam(r, "limit", 50, 500), intParam(r, "coffset", 0, 1<<30), intParam(r, "climit", 20, 500)), nil
}

// pairSweep is the snapshot's sweep, computed once (and on warm-up).
func (s *Server) pairSweep(t *topology.Snapshot) (*topology.PairSweep, error) {
	v, err := s.pageCache.get(t, "failure-pairs", held(s.Snaps, t, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		return t.FailurePairs(ctx)
	}))
	if err != nil {
		return nil, err
	}
	return v.(*topology.PairSweep), nil
}

// pairsPage filters and pages one sweep. With no site, the same pair at
// two sites is one row (its counts summed).
func pairsPage(sw *topology.PairSweep, site string, kinds []string, noHBA bool, text, srt string, off, limit, coff, climit int) map[string]any {
	text = strings.ToLower(text)
	keep := func(p topology.FailurePair) bool {
		if site != "" && p.Site != site {
			return false
		}
		if noHBA && (p.A.Kind == "hba" || p.B.Kind == "hba") {
			return false
		}
		if len(kinds) > 0 && !slices.Contains(kinds, p.A.Kind) && !slices.Contains(kinds, p.B.Kind) {
			return false
		}
		if text != "" {
			hay := strings.ToLower(p.A.Value + " " + p.A.Label + " " + p.B.Value + " " + p.B.Label)
			if !strings.Contains(hay, text) {
				return false
			}
		}
		return true
	}
	var rows []topology.FailurePair
	at := map[string]int{}
	for _, p := range sw.Pairs {
		if !keep(p) {
			continue
		}
		k := p.A.Kind + "\x00" + p.A.Value + "\x00" + p.B.Kind + "\x00" + p.B.Value
		if i, ok := at[k]; ok && site == "" {
			m := &rows[i]
			m.VMs += p.VMs
			m.Hosts += p.Hosts
			m.PVs += p.PVs
			m.Clusters += p.Clusters
			m.Site = ""
			for _, v := range p.SampleVMs {
				if len(m.SampleVMs) < 5 {
					m.SampleVMs = append(m.SampleVMs, v)
				}
			}
			for _, h := range p.SampleHosts {
				if len(m.SampleHosts) < 5 {
					m.SampleHosts = append(m.SampleHosts, h)
				}
			}
			m.TopClusters = append(slices.Clone(m.TopClusters), p.TopClusters...)
			slices.SortStableFunc(m.TopClusters, func(a, b topology.PairCluster) int { return b.VMs - a.VMs })
			m.TopClusters = m.TopClusters[:min(3, len(m.TopClusters))]
			continue
		}
		at[k] = len(rows)
		// Own copies of the sample lists: a merge appends to them, and p
		// belongs to the cached sweep that other requests read at once.
		p.SampleVMs, p.SampleHosts = slices.Clone(p.SampleVMs), slices.Clone(p.SampleHosts)
		rows = append(rows, p)
	}
	topology.SortPairs(rows)
	if srt == "pvs" || srt == "hosts" {
		by := func(p topology.FailurePair) int {
			if srt == "pvs" {
				return p.PVs
			}
			return p.Hosts
		}
		slices.SortStableFunc(rows, func(a, b topology.FailurePair) int { return by(b) - by(a) })
	}
	var cls []topology.ClusterRisk
	one, two := 0, 0
	for _, c := range sw.Clusters {
		if site == "" || c.Site == site {
			cls = append(cls, c)
			one += c.OneAwayHosts
			two += c.TwoAwayHosts
		}
	}
	page := func(n, off, limit int) (int, int) {
		off = min(off, n)
		return off, min(off+limit, n)
	}
	a, b := page(len(rows), off, limit)
	ca, cb := page(len(cls), coff, climit)
	return map[string]any{
		"Rows": emptyIfNil(rows[a:b]), "Total": len(rows), "Offset": a, "Limit": limit,
		"Clusters": emptyIfNil(cls[ca:cb]), "ClustersTotal": len(cls), "ClusterOffset": ca, "ClusterLimit": climit,
		"OneAwayHosts": one, "TwoAwayHosts": two,
		"Devices": sw.Devices, "Families": sw.Families, "NotJudged": sw.NotJudged, "Millis": sw.Millis, "Notes": sw.Notes,
		"Kinds": topology.PairKinds, "Site": site,
	}
}

func emptyIfNil[T any](x []T) []T {
	if x == nil {
		return []T{}
	}
	return x
}
