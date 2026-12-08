package api

// Sites (data centers, docs/sites.md): the list for the site picker, and
// the site= filter every site-aware endpoint reads.

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// SiteHeader is set on answers that a site= filter narrowed, so the UI can
// tell a page that follows the site picker from one that shows every site.
const SiteHeader = "X-Sanset-Site"

func (s *Server) siteRoutes(mux *http.ServeMux) {
	// The configured sites in order, with what each holds. Empty list: no
	// sites configured (the picker hides).
	mux.HandleFunc("GET /api/sites", s.snapCached("sites", func(ctx context.Context, t *topology.Snapshot) (any, error) {
		sites, err := t.Sites(ctx)
		if sites == nil {
			sites = []topology.SiteInfo{}
		}
		return map[string]any{"Sites": sites}, err
	}))
}

// siteParam reads site= ("" = every site). A site that is not configured
// is a 400, so a typo never shows an empty estate as if it were real.
// When set, the answer carries SiteHeader.
func siteParam(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (string, error) {
	v := strings.TrimSpace(r.URL.Query().Get("site"))
	if v == "" {
		return "", nil
	}
	n, ok := t.HasSite(r.Context(), v)
	if !ok {
		return "", httpErr{http.StatusBadRequest, errors.New("unknown site " + v)}
	}
	if w != nil {
		w.Header().Set(SiteHeader, n)
	}
	return n, nil
}

// onSite keeps the rows at site (never nil: an empty list is an answer).
func onSite[T any](rows []T, site string, of func(T) string) []T {
	out := []T{}
	for _, r := range rows {
		if of(r) == site {
			out = append(out, r)
		}
	}
	return out
}
