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
	mux.HandleFunc("GET /api/sites/objects", s.snap(s.siteObjects))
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

// estateAt narrows the estate to one site: slow VMs of its vCenters, the
// causes whose slow VMs (else whose storage or switch) are there, and its
// arrays and storage groups. SlowTotal is the sum of the kept causes.
func estateAt(ctx context.Context, t *topology.Snapshot, e *Estate, site string) *Estate {
	vc := t.SiteMap(ctx, topology.SiteVCenter)
	sys := map[string]string{}
	for _, k := range []string{topology.SiteSwitch, topology.SiteONTAP, topology.SitePFlex, topology.SiteArray} {
		for n, s := range t.SiteMap(ctx, k) {
			sys[n] = s
		}
	}
	vmAt := func(ref string) bool {
		v, _, _ := strings.Cut(ref, "/")
		return vc[v] == site
	}
	out := *e
	out.Slow = onSite(e.Slow, site, func(v SlowVM) string { return vc[v.VC] })
	out.Causes = []Cause{}
	out.SlowTotal, out.SlowOutside = 0, 0
	for _, c := range e.Causes {
		keep := false
		if len(c.VMs) > 0 {
			keep = vmAt(c.VMs[0])
		} else {
			keep = sys[c.Array] == site
		}
		if keep {
			out.Causes = append(out.Causes, c)
			out.SlowTotal += c.Count
		}
	}
	if out.SlowTotal < len(out.Slow) {
		out.SlowTotal = len(out.Slow)
	}
	out.Arrays = onSite(e.Arrays, site, func(a ArrayHealth) string { return sys[a.Array] })
	out.Groups = onSite(e.Groups, site, func(g GroupHealth) string { return sys[g.Array] })
	return &out
}

// sameSite keeps the switches at sw's site: each site has its own fabrics
// A and B, so a switch's fabric twin is at its own site. No sites: all.
func sameSite(ctx context.Context, t *topology.Snapshot, sw string, fabrics map[string]string) map[string]string {
	sites := t.SiteMap(ctx, topology.SiteSwitch)
	if len(sites) == 0 {
		return fabrics
	}
	out := map[string]string{}
	for n, f := range fabrics {
		if sites[n] == sites[sw] {
			out[n] = f
		}
	}
	return out
}

// atSite is the fabric page of one site: its own fabrics A and B, their
// switches, port maps and problem ports. h is cached and shared: a copy.
func (h *FabricHealth) atSite(site string) *FabricHealth {
	if site == "" {
		return h
	}
	out := *h
	out.Sides = h.siteSides[site]
	out.Maps = map[string][]PortCell{}
	out.MapCounts = map[string]map[string]int{}
	out.PortsSeen = 0 // the site's ports, not every port ("6 switches · 6,456 ports")
	for sw, m := range h.Maps {
		if h.swSite[sw] == site {
			out.Maps[sw], out.MapCounts[sw] = m, h.MapCounts[sw]
			out.PortsSeen += len(m)
		}
	}
	out.Problems = onSite(h.Problems, site, func(p ProblemPort) string { return h.swSite[p.Switch] })
	return &out
}
