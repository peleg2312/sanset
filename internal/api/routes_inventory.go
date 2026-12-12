package api

import (
	"context"
	"net/http"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// Inventory pages (search, VMs, hosts, LUNs, groups): answers from the topology snapshot.
// Routes live by area so parallel work on different pages does not edit one list (docs/dev-areas.md).
func (s *Server) inventoryRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/summary", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		site, err := siteParam(w, r, t)
		if err != nil {
			return nil, err
		}
		sm, err := s.pageCache.get(t, "summary|"+site, func() (any, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			return t.SummaryAt(ctx, site)
		})
		if err != nil {
			return nil, err
		}
		sha, loaded := s.Snaps.Info()
		// Present is read per request: a config reload adds or removes source kinds without a new snapshot.
		return map[string]any{"Summary": sm, "Snapshot": map[string]any{"SHA256": sha, "Loaded": loaded}, "Present": s.present(t)}, nil
	}))
	mux.HandleFunc("GET /api/search", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		t0 := time.Now()
		// One hit more than asked says whether there are more (14 vCenters may share a VM name).
		limit := intParam(r, "limit", 20, 100)
		hits, err := t.Search(r.Context(), r.URL.Query().Get("q"), limit+1)
		if sha, _ := s.Snaps.Info(); err == nil && s.arrayCache().peek("arrays|"+sha) {
			if set, aerr := s.arraysFor(t); aerr == nil {
				// Arrays known from their numbers only (NetApp from Harvest) come first: few, and what was named.
				hits = append(arraySearchHits(set, r.URL.Query().Get("q"), hits), hits...)
			}
		}
		if err == nil {
			// PowerMax SRPs: not in the topology, named by their capacity series (search_srp.go).
			hits = append(s.srpSearchHits(r.URL.Query().Get("q")), hits...)
		}
		more := len(hits) > limit
		if more {
			hits = hits[:limit]
		}
		return map[string]any{"Hits": hits, "More": more, "TookMs": time.Since(t0).Milliseconds()}, err
	}))
	mux.HandleFunc("GET /api/vms", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		if _, err := siteParam(w, r, t); err != nil {
			return nil, err
		}
		return s.listVMs(w, r, t)
	}))
	mux.HandleFunc("GET /api/clusters", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		site, err := siteParam(w, r, t)
		if err != nil {
			return nil, err
		}
		all, err := s.pageCache.get(t, "clusters", func() (any, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			return t.Clusters(ctx)
		})
		if err != nil || site == "" {
			return all, err
		}
		out := []topology.Cluster{}
		for _, c := range all.([]topology.Cluster) {
			if c.Site == site {
				out = append(out, c)
			}
		}
		return out, nil
	}))
	mux.HandleFunc("GET /api/vms/{vc}/{name}", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		return s.vmDetail(t, r.PathValue("vc"), r.PathValue("name"))
	}))
	mux.HandleFunc("GET /api/vms/{vc}/{name}/pflexlimits", s.snap(s.vmPflexLimits)) // PowerFlex per-host I/O limits vs last-hour peak
	mux.HandleFunc("GET /api/facets", s.snap(s.facets))
	mux.HandleFunc("GET /api/groupstats", s.groupStats)
	mux.HandleFunc("GET /api/lunstats", s.lunStats)
	mux.HandleFunc("GET /api/lunload", s.lunLoad)
	mux.HandleFunc("GET /api/groups", s.snapCached("groups", func(ctx context.Context, t *topology.Snapshot) (any, error) {
		return t.ArrayGroups(ctx)
	}))
	mux.HandleFunc("GET /api/hosts", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		q := r.URL.Query()
		site, err := siteParam(w, r, t)
		if err != nil {
			return nil, err
		}
		// paths=problem: hosts with no path, one fabric only, or an HBA down (sort=paths puts them first).
		// ~170 ms a page at full scale: each page is kept per snapshot.
		pg := page(r)
		return s.listCache.get(t, "hosts|"+site+"|"+q.Encode(), func() (any, error) {
			ctx := context.WithoutCancel(r.Context())
			rows, total, err := t.ListHostsFilter(ctx, topology.HostFilter{Q: q.Get("q"), VC: q.Get("vc"), Cluster: q.Get("cluster"),
				Site: site, Paths: q.Get("paths")}, pg)
			if err != nil {
				return nil, err
			}
			addHostReleases(ctx, t, rows)
			return list(rows, total), nil
		})
	}))
	mux.HandleFunc("GET /api/hosts/{vc}/{name}", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		d, err := t.Host(r.Context(), r.PathValue("vc"), r.PathValue("name"))
		if d != nil {
			d.URL = s.vcenterLink(d.VC, d.URL)
			d.ESXi, _ = t.HostESXiOf(r.Context(), d.VC, d.Name)
		}
		return d, err
	}))
	mux.HandleFunc("GET /api/luns", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		if _, err := siteParam(w, r, t); err != nil {
			return nil, err
		}
		return s.listLUNs(w, r, t)
	}))
	// ONTAP volumes with no LUN in the LUN list (NAS volumes): the LUN list
	// of a NetApp cluster shows them under its table.
	mux.HandleFunc("GET /api/ontap/volumes", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		q := r.URL.Query()
		rows, total, err := t.ONTAPVolumesNoLUN(r.Context(), q.Get("cluster"), q.Get("q"), 100)
		return list(rows, total), err
	}))
	mux.HandleFunc("GET /api/luns/{naa}", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		return s.lunDetail(r.Context(), t, r.PathValue("naa"))
	}))
	// NVMe-oF subsystems and paths (docs/nvme-paths.md): the NVMe page, and the NVMe sections of the host and LUN pages.
	mux.HandleFunc("GET /api/nvme/subsystems", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		// ~200 ms at full scale: one answer per snapshot and search.
		q := r.URL.Query().Get("q")
		return s.listCache.get(t, "nvme-subsystems|"+q, func() (any, error) { return t.NVMeSubsystems(context.WithoutCancel(r.Context()), q) })
	}))
	mux.HandleFunc("GET /api/nvme/paths", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		q, p := r.URL.Query(), page(r)
		rows, total, err := t.NVMePaths(r.Context(), topology.NVMeFilter{NQN: q.Get("nqn"), VC: q.Get("vc"), Host: q.Get("host"), NAA: q.Get("naa"),
			State: q.Get("state"), Transport: q.Get("transport")}, p.Limit, p.Offset)
		return list(rows, total), err
	}))
	// Hosts whose NVMe namespaces are on one usable controller or none (docs/nvme-paths.md).
	mux.HandleFunc("GET /api/nvme/hosts", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		v, err := s.listCache.get(t, "nvme-hosts", func() (any, error) { return t.NVMeHosts(context.WithoutCancel(r.Context())) })
		if err != nil {
			return nil, err
		}
		rows := v.([]topology.NVMeHost)
		p := page(r)
		total := len(rows)
		off := min(p.Offset, total)
		return list(rows[off:min(off+p.Limit, total)], total), nil
	}))
}
