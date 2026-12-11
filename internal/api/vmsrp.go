package api

import (
	"context"
	"sort"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// The PowerMax SRP behind each path row of a VM (review O2): the VM's
// "Everything on this path" lists it with the NetApp aggregates and
// PowerFlex pools. Unisphere's group list does not say which SRP a group
// draws from, so a row gets the SRP only on an array with exactly one SRP
// with capacity numbers (the usual case), as the storage group page's
// breadcrumb does (pmaxUpSRP). One query for every array, cached ten
// minutes: SRPs change seldom, and the VM page pays no metrics call.

const srpTTL = 10 * time.Minute

// arraySRPs is every PowerMax array's SRPs with capacity numbers, sorted.
func (s *Server) arraySRPs() map[string][]string {
	if s.Metrics == nil {
		return nil
	}
	m, err := s.srpCache.getTTL("all", srpTTL, func() (map[string][]string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		now := time.Now()
		ser, err := s.Metrics.QueryRange(ctx, `max by (array, srp) (last_over_time(sanset_powermax_srp_capacity_bytes[3h]))`, now, now, time.Minute)
		if err != nil {
			return nil, err
		}
		out := map[string][]string{}
		for _, x := range ser {
			a, srp := x.Labels["array"], x.Labels["srp"]
			if a != "" && srp != "" && len(x.Points) > 0 {
				out[a] = append(out[a], srp)
			}
		}
		for _, v := range out {
			sort.Strings(v)
		}
		return out, nil
	})
	if err != nil {
		return nil
	}
	return m
}

// withSRPs returns paths with SRP set on PowerMax rows of single-SRP
// arrays. paths is shared (the VM detail cache): a copy is changed, and
// only when a row gets an SRP.
func withSRPs(paths []topology.PathRow, srps map[string][]string) []topology.PathRow {
	var out []topology.PathRow
	for i, p := range paths {
		if p.Array == "" || p.Platform != pmaxPlat || p.SRP != "" {
			continue
		}
		if l := srps[p.Array]; len(l) == 1 {
			if out == nil {
				out = append([]topology.PathRow(nil), paths...)
			}
			out[i].SRP = l[0]
		}
	}
	if out == nil {
		return paths
	}
	return out
}
