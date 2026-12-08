package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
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
}

// vmMetric is one estate-wide VM metric keyed by vmKeyOf (series without a
// vCenter under "/name": read it with vmIndex.get or canon). Only answers
// that are cached themselves read it, so it is never served stale (getFresh).
func (s *Server) vmMetric(key string) (map[string]float64, error) {
	return s.vmMetricCache.getFresh(key, func() (map[string]float64, error) {
		// not the request's context: other requests may be waiting on this load
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		vk := vmKeyOf
		if key != "iops" {
			return s.instant(ctx, vmMetricSorts[key], vk)
		}
		var ri map[string]float64
		var rerr error
		done := make(chan struct{})
		go func() { // read and write side by side: each is one query over every VM
			defer close(done)
			ri, rerr = s.instant(ctx, "sum by (vc, vm) (avg_over_time(sanset_vm_read_iops[15m]))", vk)
		}()
		wi, err := s.instant(ctx, "sum by (vc, vm) (avg_over_time(sanset_vm_write_iops[15m]))", vk)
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
		return wi, nil
	})
}

// VMAppRow is a VM list row with its app.
type VMAppRow struct {
	topology.VMRow
	App string `json:",omitempty"`
}

// listVMs is the VM list with each row's app; app=<name> (or - for none) filters.
func (s *Server) listVMs(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	ai, err := s.appIndexFor(t, r.URL.Query().Get("app"))
	if err != nil {
		return nil, err
	}
	v, err := s.listVMRows(r, t, ai)
	if err != nil {
		return nil, err
	}
	lr, ok := v.(listResp[topology.VMRow])
	if !ok {
		return v, nil
	}
	out := make([]VMAppRow, len(lr.Rows))
	for i, row := range lr.Rows {
		out[i] = VMAppRow{row, ai.vmApp(row.VC, row.Name)}
	}
	return list(out, lr.Total), nil
}

func (s *Server) listVMRows(r *http.Request, t *topology.Snapshot, ai *appIndex) (any, error) {
	q := r.URL.Query()
	f := topology.VMFilter{Q: q.Get("q"), VC: q.Get("vc"), Cluster: q.Get("cluster"), Host: q.Get("host"),
		HasRDM: q.Get("rdm") == "1", Problems: q.Get("problems") == "1"}
	app := q.Get("app")
	if app != "" {
		f.IDs = ai.vmIDs(app)
	}
	p := page(r)
	key := strings.TrimPrefix(p.Sort, "-")
	if _, ok := vmMetricSorts[key]; !ok {
		rows, total, err := t.ListVMs(r.Context(), f, p)
		return list(rows, total), err
	}
	if s.Metrics == nil {
		return nil, httpErr{http.StatusServiceUnavailable, errors.New("metrics store not configured: cannot sort by " + key)}
	}
	ctx := r.Context()
	// The sorted list is kept as long as the metric map, so scrolling down a
	// 36k-VM list costs one slice and one page read per 100 rows.
	sha, _ := s.Snaps.Info()
	_, gen := s.appConf()
	ck := fmt.Sprintf("%s|%s|%s|%s|%s|%s|%t|%t|%q|%d", sha, p.Sort, f.Q, f.VC, f.Cluster, f.Host, f.HasRDM, f.Problems, app, gen)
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
		keys, err := t.VMKeys(lctx, kf)
		if err != nil {
			return nil, err
		}
		sortVMKeys(keys, vals, s.vmNameIndex(t), strings.HasPrefix(p.Sort, "-"))
		return keys, nil
	}))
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
	rows, _, err := t.ListVMs(ctx, f, topology.Page{Limit: 500})
	if err != nil {
		return nil, err
	}
	byKey := make(map[topology.VMKey]topology.VMRow, len(rows))
	for _, row := range rows {
		byKey[topology.VMKey{VC: row.VC, Name: row.Name}] = row
	}
	out := make([]topology.VMRow, 0, len(pg))
	for _, k := range pg {
		if row, ok := byKey[k]; ok {
			out = append(out, row)
		}
	}
	return list(out, len(keys)), nil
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
