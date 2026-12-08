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
	// Wheres: rows per Where (array, vCenter, system or cluster) that match every filter but where.
	Wheres map[string]int
}

// reclaimPage filters (kind, safe=1|0, q, where; sort: filterReclaim) and pages the cached candidate list,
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
	p := page(r)
	out := &reclaimResp{Totals: topology.ReclaimTotals(items), Risks: rc.Risks, FabricRead: rc.FabricRead}
	if out.Risks == nil {
		out.Risks = []topology.Risk{}
	}
	rows, wheres := filterReclaim(items, q.Get("kind"), q.Get("safe"), q.Get("q"), q.Get("where"), q.Get("sort"))
	out.Total, out.Wheres = len(rows), wheres
	out.Rows = rows[min(p.Offset, len(rows)):min(p.Offset+p.Limit, len(rows))]
	return out, nil
}

// filterReclaim is the reclaim list's filters and order: kind, safe ("1" or
// "0"), text (name, device, where, detail), where (exact) and sort (""
// keeps the list's own order; name, where, size: allocated, else
// provisioned; "-" for descending). It returns the matching rows and the
// rows per Where that match every filter but where.
func filterReclaim(items []topology.ReclaimItem, kind, safe, text, where, sortBy string) ([]topology.ReclaimItem, map[string]int) {
	text = strings.ToLower(strings.TrimSpace(text))
	rows := []topology.ReclaimItem{}
	wheres := map[string]int{}
	for _, it := range items {
		if (kind != "" && it.Kind != kind) || (safe == "1" && !it.Safe) || (safe == "0" && it.Safe) {
			continue
		}
		if text != "" && !strings.Contains(strings.ToLower(it.Name+" "+it.Ref+" "+it.Where+" "+it.Array+" "+it.Detail), text) {
			continue
		}
		if it.Where != "" {
			wheres[it.Where]++
		}
		if where != "" && it.Where != where {
			continue
		}
		rows = append(rows, it)
	}
	size := func(x *topology.ReclaimItem) int64 {
		if x.AllocBytes != nil {
			return *x.AllocBytes
		}
		return x.SizeBytes
	}
	var cmp func(a, b *topology.ReclaimItem) int
	switch strings.TrimPrefix(sortBy, "-") {
	case "name":
		cmp = func(a, b *topology.ReclaimItem) int { return strings.Compare(a.Name, b.Name) }
	case "where":
		cmp = func(a, b *topology.ReclaimItem) int { return strings.Compare(a.Where, b.Where) }
	case "size":
		cmp = func(a, b *topology.ReclaimItem) int { return cmpFloat(float64(size(a)), float64(size(b))) }
	}
	if cmp != nil {
		desc := strings.HasPrefix(sortBy, "-")
		slices.SortStableFunc(rows, func(a, b topology.ReclaimItem) int {
			if desc {
				return -cmp(&a, &b)
			}
			return cmp(&a, &b)
		})
	}
	return rows, wheres
}
