package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// Metric sorts for the VM list. The topology has no metrics, so for these the
// API takes every VM that matches the filters (36k at most, names only), sorts
// them by one cached estate-wide query, and then reads just the page it needs.
var vmMetricSorts = map[string]string{
	"lat":  "max by (vc, vm) (avg_over_time(sanset_vm_write_latency_ms[15m]))",
	"rlat": "max by (vc, vm) (avg_over_time(sanset_vm_read_latency_ms[15m]))",
	"iops": "", // write + read, two queries summed
	"mbps": "", // write + read throughput in bytes/s, two queries summed
	// The highest of the last 15 minutes, read + write (loadmax.go): Aria's
	// peaks, else the highest 5-minute averages.
	"iopsmax": "",
	"mbpsmax": "",
}

// vmSumParts are the read and write series that vmMetric sums for the keys
// whose map value is empty. kbps is vSphere KBps (1024 bytes); the sum for
// "mbps" is in bytes per second so the list and the page share one unit.
var vmSumParts = map[string]struct {
	read, write string
	scale       float64
}{
	"iops": {"sanset_vm_read_iops", "sanset_vm_write_iops", 1},
	"mbps": {"sanset_vm_read_kbps", "sanset_vm_write_kbps", vmKBpsBytes},
}

// vmKBpsBytes: one vSphere KBps in bytes per second.
const vmKBpsBytes = 1024

// vmMetric is one estate-wide VM metric keyed by vmKeyOf (series without a
// vCenter under "/name": read it with vmIndex.get or canon). Only answers
// that are cached themselves read it, so it is never served stale (getFresh).
func (s *Server) vmMetric(key string) (map[string]float64, error) {
	return s.vmMetricCache.getFresh(key, func() (map[string]float64, error) {
		// not the request's context: other requests may be waiting on this load
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		vk := vmKeyOf
		switch key {
		case "iopsmax", "mbpsmax":
			sides, scale := vmIOPSSides, 1.0
			if key == "mbpsmax" {
				sides, scale = vmKBpsSides, vmKBpsBytes
			}
			m, err := s.loadVMMax(ctx, sides, "", scale)
			if err != nil {
				return nil, err
			}
			return m.total(), nil
		}
		parts, summed := vmSumParts[key]
		if !summed {
			return s.instant(ctx, vmMetricSorts[key], vk)
		}
		var ri map[string]float64
		var rerr error
		done := make(chan struct{})
		go func() { // read and write side by side: each is one query over every VM
			defer close(done)
			ri, rerr = s.instant(ctx, "max by (vc, vm) (avg_over_time("+parts.read+"[15m]))", vk)
		}()
		wi, err := s.instant(ctx, "max by (vc, vm) (avg_over_time("+parts.write+"[15m]))", vk)
		<-done
		if err == nil {
			err = rerr
		}
		if err != nil {
			return nil, err
		}
		for k, v := range ri {
			wi[k] += v
		}
		if parts.scale != 1 {
			for k := range wi {
				wi[k] *= parts.scale
			}
		}
		return wi, nil
	})
}

// listVMs is the VM list.
func (s *Server) listVMs(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	return s.listVMRows(r, t)
}

func (s *Server) listVMRows(r *http.Request, t *topology.Snapshot) (any, error) {
	q := r.URL.Query()
	f := topology.VMFilter{Q: q.Get("q"), VC: q.Get("vc"), Cluster: q.Get("cluster"), Host: q.Get("host"),
		HasRDM: q.Get("rdm") == "1", Problems: q.Get("problems") == "1", Problem: q.Get("tile"), Array: q.Get("array")}
	site, err := siteParam(nil, r, t)
	if err != nil {
		return nil, err
	}
	f.Site = site
	if f.Groups, err = groupFilter(r.Context(), q, t); err != nil {
		return nil, err
	}
	// minlat: only VMs whose write latency (15-minute average) is at least this many ms.
	minLat, _ := strconv.ParseFloat(q.Get("minlat"), 64)
	if minLat < 0 || math.IsNaN(minLat) || math.IsInf(minLat, 0) {
		minLat = 0
	}
	p := page(r)
	key := strings.TrimPrefix(p.Sort, "-")
	byMetric := true
	if _, ok := vmMetricSorts[key]; !ok {
		if minLat == 0 {
			rows, total, err := t.ListVMs(r.Context(), f, p)
			return list(rows, total), err
		}
		// A latency floor needs the metric but keeps the asked order
		// (name, cluster, ...): the list is filtered, not re-sorted.
		key, byMetric = "lat", false
	}
	if s.Metrics == nil {
		return nil, httpErr{http.StatusServiceUnavailable, errors.New("metrics store not configured: cannot sort or filter by " + key)}
	}
	ctx := r.Context()
	// The sorted list is kept as long as the metric map, so scrolling down a
	// 36k-VM list costs one slice and one page read per 100 rows.
	sha, _ := s.Snaps.Info()
	ck := fmt.Sprintf("%s|%s|%s|%s|%s|%s|%t|%t|%q|%g|%q|%v", sha, p.Sort, f.Q, f.VC, f.Cluster, f.Host, f.HasRDM, f.Problems, f.Array, minLat, f.Site, f.Groups)
	// The load gets its own copy of the filter: it may run later, in a
	// background refresh, after this request has narrowed f to one page's
	// names below. Sharing f made a refresh cache only that page's VMs, so
	// "slowest first" then listed 100 VMs (or 5, after an Ask call) of 36k.
	kf := f
	kf.Names = nil
	keys, err := s.vmSortCache.get(ck, held(s.Snaps, t, func() ([]topology.VMKey, error) {
		vals, err := s.vmMetric(key)
		if err != nil {
			return nil, httpErr{http.StatusBadGateway, err}
		}
		// not the request's context: other requests (and background
		// refreshes) wait on this load
		lctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var keys []topology.VMKey
		if byMetric {
			keys, err = t.VMKeys(lctx, kf)
		} else {
			keys, err = t.VMKeysSorted(lctx, kf, p.Sort)
		}
		if err != nil {
			return nil, err
		}
		vi := s.vmNameIndex(t)
		if minLat > 0 {
			lat := vals
			if key != "lat" {
				if lat, err = s.vmMetric("lat"); err != nil {
					return nil, httpErr{http.StatusBadGateway, err}
				}
			}
			keys = slices.DeleteFunc(keys, func(k topology.VMKey) bool {
				v, ok := vi.get(lat, k.VC, k.Name)
				return !ok || v < minLat
			})
		}
		if byMetric {
			sortVMKeys(keys, vals, vi, strings.HasPrefix(p.Sort, "-"))
		}
		return keys, nil
	}))
	if note, ok := metricsDown(err); ok && byMetric {
		// Slowest first is the default order: with the metrics database down the list still opens.
		p.Sort = "name"
		rows, total, lerr := t.ListVMs(ctx, f, p)
		if lerr != nil {
			return nil, lerr
		}
		return noted(rows, total, note), nil
	}
	if err != nil {
		return nil, err
	}
	lim := p.Limit
	if lim <= 0 || lim > 500 {
		lim = 50
	}
	from := min(p.Offset, len(keys))
	pg := keys[from:min(from+lim, len(keys))]
	names := make([]string, len(pg))
	for i, k := range pg {
		names[i] = k.Name
	}
	f.Names, f.IDs = names, nil
	// The same VM name can live in several vCenters, so 100 names can match
	// more than 500 rows (limit=500 lost ~2% of a 36k list): read them all,
	// in a total order (vCenter, name), page by page.
	byKey := make(map[topology.VMKey]topology.VMRow, len(pg))
	for off := 0; ; off += 500 {
		rows, _, err := t.ListVMs(ctx, f, topology.Page{Limit: 500, Offset: off, Sort: "vc"})
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			byKey[topology.VMKey{VC: row.VC, Name: row.Name}] = row
		}
		if len(rows) < 500 {
			break
		}
	}
	out := make([]vmListRow, 0, len(pg))
	vals, _ := s.vmMetric(key) // cached: the map the list was sorted by
	vi := s.vmNameIndex(t)
	for _, k := range pg {
		if row, ok := byKey[k]; ok {
			lr := vmListRow{VMRow: row}
			if v, ok := vi.get(vals, k.VC, k.Name); ok {
				lr.setSorted(key, v)
			}
			out = append(out, lr)
		}
	}
	return list(out, len(keys)), nil
}

// vmListRow is a VM list row with the number it was sorted by (or filtered
// on), so a list sorted by MB/s shows each VM's MB/s.
type vmListRow struct {
	topology.VMRow
	LatencyMs     *float64 `json:",omitempty"` // write latency, 15-minute average
	ReadLatencyMs *float64 `json:",omitempty"`
	IOPS          *float64 `json:",omitempty"` // read + write, 15-minute average
	MBps          *float64 `json:",omitempty"` // read + write, 15-minute average
	IOPSMax       *float64 `json:",omitempty"` // the highest of the last 15 minutes
	MBpsMax       *float64 `json:",omitempty"`
}

// setSorted puts v (in the sort's own unit: MB/s keys come in bytes/s) in
// the row's field for that sort.
func (r *vmListRow) setSorted(key string, v float64) {
	v = math.Round(v*100) / 100
	switch key {
	case "lat":
		r.LatencyMs = &v
	case "rlat":
		r.ReadLatencyMs = &v
	case "iops":
		r.IOPS = &v
	case "iopsmax":
		r.IOPSMax = &v
	case "mbps", "mbpsmax":
		mb := math.Round(v/1e6*100) / 100
		if key == "mbps" {
			r.MBps = &mb
		} else {
			r.MBpsMax = &mb
		}
	}
}

// groupFilter is the storage-group filter: group=<array>/<sg>[,<array>/<sg>...]
// (an incident's storage groups, an RDF group's slow groups), or
// director=<array>/<director> (the groups masked to its ports). nil: no filter.
func groupFilter(ctx context.Context, q url.Values, t *topology.Snapshot) ([]topology.GroupKey, error) {
	g, d := q.Get("group"), q.Get("director")
	if g == "" && d == "" {
		return nil, nil
	}
	out := []topology.GroupKey{}
	for _, s := range strings.Split(g, ",") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		a, sg, ok := strings.Cut(s, "/")
		if !ok || a == "" || sg == "" {
			return nil, httpErr{http.StatusBadRequest, fmt.Errorf("group %q: want <array>/<storage group>", s)}
		}
		out = append(out, topology.GroupKey{Array: a, Group: sg})
	}
	if d != "" {
		a, dir, ok := strings.Cut(d, "/")
		if !ok || a == "" || dir == "" {
			return nil, httpErr{http.StatusBadRequest, fmt.Errorf("director %q: want <array>/<director>", d)}
		}
		gp, err := t.GroupPorts(ctx)
		if err != nil {
			return nil, err
		}
		for k, ports := range gp {
			if k.Array == a && slices.ContainsFunc(ports, func(p string) bool { return topology.Director(p) == dir }) {
				out = append(out, k)
			}
		}
	}
	slices.SortFunc(out, func(x, y topology.GroupKey) int {
		return cmp.Or(cmp.Compare(x.Array, y.Array), cmp.Compare(x.Group, y.Group))
	})
	return slices.Compact(out), nil
}

// sortVMKeys orders VMs by a metric. VMs with no value go last either way, so
// "slowest first" never opens on VMs Aria has no numbers for; ties keep name order.
func sortVMKeys(keys []topology.VMKey, vals map[string]float64, vi vmIndex, desc bool) {
	sortByValue(keys, func(k topology.VMKey) (float64, bool) {
		return vi.get(vals, k.VC, k.Name)
	}, desc)
}

// sortByValue stable-sorts items by a number looked up once per item (not
// twice per comparison: 36k VMs take ~0.6M comparisons). Items with no
// number go last either way; ties keep their order.
func sortByValue[T any](items []T, val func(T) (float64, bool), desc bool) {
	type kv struct {
		v  float64
		ok bool
		i  int
	}
	tmp := make([]kv, len(items))
	for i, it := range items {
		v, ok := val(it)
		tmp[i] = kv{v, ok, i}
	}
	slices.SortStableFunc(tmp, func(a, b kv) int {
		switch {
		case a.ok != b.ok:
			if a.ok {
				return -1
			}
			return 1
		case !a.ok || a.v == b.v:
			return 0
		case desc:
			return cmp.Compare(b.v, a.v)
		default:
			return cmp.Compare(a.v, b.v)
		}
	})
	sorted := make([]T, len(items))
	for i, x := range tmp {
		sorted[i] = items[x.i]
	}
	copy(items, sorted)
}

// httpErr is an error a snap handler returns with its own status and message.
type httpErr struct {
	code int
	err  error
}

func (e httpErr) Error() string { return e.err.Error() }
