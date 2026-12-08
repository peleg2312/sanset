package api

import (
	"fmt"
	"hash/fnv"
	"net/http"
	"slices"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

type reclaimResp struct {
	Totals     map[string]topology.ReclaimTotal
	Risks      []topology.Risk
	FabricRead bool
	Rows       []topology.ReclaimItem
	Total      int // rows matching the filter
}

// reclaimPage filters (kind, safe=1|0) and pages the cached candidate list,
// after the replication check (deleteguard.go): a replicated device is never safe.
func (s *Server) reclaimPage(r *http.Request, t *topology.Snapshot) (*reclaimResp, error) {
	rc, err := t.Reclaim(r.Context())
	if err != nil {
		return nil, err
	}
	serials := reclaimSerials(rc.Items)
	h := fnv.New64a()
	for _, sr := range serials {
		h.Write([]byte(sr))
	}
	items := s.guard(fmt.Sprintf("reclaim|%d|%x", len(serials), h.Sum64()), serials).guardReclaim(rc.Items)
	if slices.ContainsFunc(items, func(it topology.ReclaimItem) bool { return it.Safe && it.Kind == "powerflex" }) {
		io, fresh, err := s.pflexIO()
		ioReclaim(items, io, fresh, err) // guardReclaim returned a copy: safe to change
		topology.SortReclaim(items)
	}
	note := ""
	if u := t.UnreadVCenters(r.Context()); len(u) > 0 {
		// A vCenter whose export is unreadable may use any candidate.
		note = " Export of " + strings.Join(u, ", ") + " could not be read: check first."
	} else if !s.present(t).VMware {
		// As on the LUN page: with no vCenter read, "no host uses it" proves nothing.
		note = " SANset reads no vCenter: check first."
	}
	if note != "" {
		// guardReclaim returned a copy: safe to change.
		for i := range items {
			if items[i].Safe {
				items[i].Safe = false
				items[i].Reason += note
			}
		}
		topology.SortReclaim(items)
	}
	q := r.URL.Query()
	kind, safe := q.Get("kind"), q.Get("safe")
	p := page(r)
	out := &reclaimResp{Totals: topology.ReclaimTotals(items), Risks: rc.Risks, FabricRead: rc.FabricRead, Rows: []topology.ReclaimItem{}}
	if out.Risks == nil {
		out.Risks = []topology.Risk{}
	}
	for _, it := range items {
		if (kind != "" && it.Kind != kind) || (safe == "1" && !it.Safe) || (safe == "0" && it.Safe) {
			continue
		}
		if out.Total >= p.Offset && len(out.Rows) < p.Limit {
			out.Rows = append(out.Rows, it)
		}
		out.Total++
	}
	return out, nil
}
