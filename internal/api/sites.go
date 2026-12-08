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
// arrays and storage groups. SlowTotal counts the site's slow VMs.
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
		switch {
		case c.byVC != nil:
			// A cause can span sites (a fabric cause, a storage system both
			// sites use): count only this site's slow VMs, list only them.
			n := 0
			for v, k := range c.byVC {
				if vc[v] == site {
					n += k
				}
			}
			if keep = n > 0; keep {
				c.Count = n
				c.VMs = onSite(c.VMs, site, func(ref string) string { v, _ := splitVMKey(ref); return vc[v] })
			}
		case len(c.VMs) > 0:
			keep = vmAt(c.VMs[0])
		case c.Kind == "fabric":
			// No slow VM yet: at the site of its switches.
			for _, m := range c.Members {
				sw, _, _ := strings.Cut(m, " ")
				keep = keep || sys[sw] == site
			}
		default:
			keep = sys[c.Array] == site
		}
		if keep {
			out.Causes = append(out.Causes, c)
			out.SlowTotal += c.Count
		}
	}
	if e.slowByVC != nil {
		// Every slow VM of the site, also one with no cause named.
		out.SlowTotal = 0
		for v, k := range e.slowByVC {
			if vc[v] == site {
				out.SlowTotal += k
			}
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

// healthAt narrows the health scores to one site (the site picker): the
// arrays, systems and switches at it and the hosts of its vCenters. No site
// asked: set itself. A bad site is an error (400).
func healthAt(w http.ResponseWriter, r *http.Request, t *topology.Snapshot, set *healthSet) (*healthSet, error) {
	site, err := siteParam(w, r, t)
	if err != nil || site == "" {
		return set, err
	}
	ctx := r.Context()
	kinds := map[string]map[string]string{
		hkPowerMax:  t.SiteMap(ctx, topology.SiteArray),
		hkPowerFlex: t.SiteMap(ctx, topology.SitePFlex),
		hkNetApp:    t.SiteMap(ctx, topology.SiteONTAP),
		hkSwitch:    t.SiteMap(ctx, topology.SiteSwitch),
	}
	vcs := t.SiteMap(ctx, topology.SiteVCenter)
	out := &healthSet{all: []*HealthScore{}, by: set.by, errors: set.errors}
	for _, o := range set.all {
		at := ""
		if o.Kind == hkHost {
			vc, _ := splitVMKey(o.Name) // "vc/host"
			at = vcs[vc]
		} else if m := kinds[o.Kind]; m != nil {
			at = m[o.Name]
		}
		if at == site {
			out.all = append(out.all, o)
		}
	}
	return out, nil
}
