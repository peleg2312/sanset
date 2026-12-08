package api

import (
	"context"
	"net/http"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// facets is GET /api/facets?vc=&array=&cluster=&site=: the options of the
// list filters, each counted under the other filters (docs/ui-filters.md).
// The vCenter x cluster x array table is built once per snapshot; every
// filter mix after that is answered from memory.
func (s *Server) facets(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	site, err := siteParam(w, r, t)
	if err != nil {
		return nil, err
	}
	ft, err := s.pageCache.get(t, "facets", func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		return t.FacetTable(ctx)
	})
	if err != nil {
		return nil, err
	}
	q := r.URL.Query()
	return ft.(*topology.FacetTable).Filter(topology.FacetFilter{VC: q.Get("vc"), Array: q.Get("array"), Cluster: q.Get("cluster"), Site: site}), nil
}
