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
	// A released PV also counts under the array that holds it.
	Wheres map[string]int
	// WhereNetApp: where names a NetApp cluster, so the page can say what it
	// checks there (LUNs hosts see but do not use; not volume or snapshot space).
	WhereNetApp bool `json:",omitempty"`
	// NoHost: the storage groups no host uses (masked to no host), the same set
	// and numbers as Capacity › Owners' "Not in use" (UX audit F110). Their
	// devices are mostly not reclaim candidates (a host's masking view may
	// still hold them), so the page shows them as their own line. Estate-wide
	// only: nil with a where or site filter.
	NoHost *OwnerCap `json:",omitempty"`
}

// reclaimPage filters (kind, safe=1|0, q, where; sort: filterReclaim) and pages the cached candidate list,
// after the replication check (deleteguard.go): a replicated device is never safe.
func (s *Server) reclaimPage(r *http.Request, t *topology.Snapshot, site string) (*reclaimResp, error) {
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
	if site != "" {
		// Before paging and totals, so Total, the tiles and every page are the site's own: the generic site
		// filter cuts a page after the fact, and the next page then came back short with an estate-wide Total.
		items = reclaimAtSite(items, site, nameSitesOf(r, t))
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
	if age := s.inventoryAge(); age != nil {
		changed := false
		for i := range items {
			if !items[i].Safe {
				continue
			}
			if h := age.text(items[i].Array, items[i].Where); h != "" {
				if !changed {
					items, changed = slices.Clone(items), true
				}
				items[i].Safe = false
				items[i].Reason += " " + h
			}
		}
		if changed {
			topology.SortReclaim(items)
		}
	}
	q := r.URL.Query()
	p := page(r)
	// Totals for the where filter (one array, vCenter or cluster), so the
	// page's "N TB back" and type tiles are that array's, as its list is.
	at := items
	if w := q.Get("where"); w != "" {
		at = nil
		for _, it := range items {
			if atWhere(it, w) {
				at = append(at, it)
			}
		}
	}
	out := &reclaimResp{Totals: topology.ReclaimTotals(at), Risks: rc.Risks, FabricRead: rc.FabricRead}
	if out.Risks == nil {
		out.Risks = []topology.Risk{}
	}
	rows, wheres := filterReclaim(items, q.Get("kind"), q.Get("safe"), q.Get("q"), q.Get("where"), q.Get("sort"))
	out.Total, out.Wheres = len(rows), wheres
	if w := q.Get("where"); w != "" {
		if cs, err := t.ONTAPClusters(r.Context()); err == nil {
			out.WhereNetApp = slices.Contains(cs, w)
		}
	}
	out.Rows = rows[min(p.Offset, len(rows)):min(p.Offset+p.Limit, len(rows))]
	if q.Get("where") == "" && site == "" {
		if b, err := s.breakdown(t); err == nil && b.summary.NotInUse.Devices > 0 {
			nh := b.summary.NotInUse
			out.NoHost = &nh
		}
	}
	return out, nil
}

// onOtherArray: the item is listed under a vCenter or cluster (a datastore,
// a released PV) but its space is on an array, so it counts there too:
// Capacity's "Reclaim" link for a pool opens the array, and an empty
// datastore is most of what that array gives back.
func onOtherArray(it topology.ReclaimItem) bool { return it.Array != "" && it.Array != it.Where }

// atWhere: the item is at where (its Where, or the array that holds it); "" is everywhere.
func atWhere(it topology.ReclaimItem, where string) bool {
	return where == "" || it.Where == where || onOtherArray(it) && it.Array == where
}

// filterReclaim is the reclaim list's filters and order: kind, safe ("1" or
// "0"), text (name, device, where, detail), where (exact; a PV or a
// datastore also matches the array that holds it) and sort ("" keeps the list's own order;
// name, where, size: allocated, rows with no allocated after the rest by
// provisioned, as the page shows them; "-" for descending). It returns the
// matching rows and the rows per Where that match every filter but where.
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
		if onOtherArray(it) {
			wheres[it.Array]++
		}
		if !atWhere(it, where) {
			continue
		}
		rows = append(rows, it)
	}
	var cmp func(a, b *topology.ReclaimItem) int
	switch strings.TrimPrefix(sortBy, "-") {
	case "name":
		cmp = func(a, b *topology.ReclaimItem) int { return strings.Compare(a.Name, b.Name) }
	case "where":
		cmp = func(a, b *topology.ReclaimItem) int { return strings.Compare(a.Where, b.Where) }
	case "size":
		cmp = func(a, b *topology.ReclaimItem) int {
			if a.AllocBytes != nil && b.AllocBytes != nil {
				return cmpFloat(float64(*a.AllocBytes), float64(*b.AllocBytes))
			}
			return cmpFloat(float64(a.SizeBytes), float64(b.SizeBytes))
		}
	}
	if cmp != nil {
		desc := strings.HasPrefix(sortBy, "-")
		bySize := strings.TrimPrefix(sortBy, "-") == "size"
		slices.SortStableFunc(rows, func(a, b topology.ReclaimItem) int {
			// The Back column shows allocated: rows with none ("–") come last either way.
			if bySize && (a.AllocBytes == nil) != (b.AllocBytes == nil) {
				if a.AllocBytes == nil {
					return 1
				}
				return -1
			}
			if desc {
				return -cmp(&a, &b)
			}
			return cmp(&a, &b)
		})
	}
	return rows, wheres
}

// reclaimAtSite keeps the candidates at site: its Where (vCenter, array, system or cluster) or the array
// that holds it is a name at that site. One that names nothing known stays, as in the generic site filter.
func reclaimAtSite(items []topology.ReclaimItem, site string, names map[string]string) []topology.ReclaimItem {
	out := make([]topology.ReclaimItem, 0, len(items))
	for _, it := range items {
		at := siteOfName(it.Where, names)
		if at == "" {
			at = siteOfName(it.Array, names)
		}
		if at == "" || at == site {
			out = append(out, it)
		}
	}
	return out
}
