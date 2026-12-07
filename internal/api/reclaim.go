package api

import (
	"net/http"

	"github.com/peleg2312/sanset/internal/topology"
)

type reclaimResp struct {
	Totals     map[string]topology.ReclaimTotal
	Risks      []topology.Risk
	FabricRead bool
	Rows       []topology.ReclaimItem
	Total      int // rows matching the filter
}

// reclaimPage filters (kind, safe=1|0) and pages the cached candidate list.
func reclaimPage(r *http.Request, t *topology.Snapshot) (*reclaimResp, error) {
	rc, err := t.Reclaim(r.Context())
	if err != nil {
		return nil, err
	}
	q := r.URL.Query()
	kind, safe := q.Get("kind"), q.Get("safe")
	p := page(r)
	out := &reclaimResp{Totals: rc.Totals, Risks: rc.Risks, FabricRead: rc.FabricRead, Rows: []topology.ReclaimItem{}}
	if out.Risks == nil {
		out.Risks = []topology.Risk{}
	}
	for _, it := range rc.Items {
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
