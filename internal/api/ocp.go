package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// OpenShift volumes page: /api/ocp (per-cluster summary), /api/ocp/pvs (the
// paged PV list) and /api/pflexstats (PowerFlex volume latency cells).

func (s *Server) ocpRoutes(mux *http.ServeMux) {
	// Whole-estate sums over ~12k PVs (~100 ms): once per snapshot.
	mux.HandleFunc("GET /api/ocp", s.snapCached("ocp", func(ctx context.Context, t *topology.Snapshot) (any, error) {
		return t.OpenShift(ctx)
	}))
	mux.HandleFunc("GET /api/ocp/pvs", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		q := r.URL.Query()
		f := topology.PVFilter{Q: q.Get("q"), Cluster: q.Get("cluster"), Namespace: q.Get("ns"), Backend: q.Get("backend"),
			StorageClass: q.Get("class"), Health: q.Get("health")}
		p := page(r)
		if k := strings.TrimPrefix(p.Sort, "-"); k == "lat" {
			rows, total, err := s.pvsByLatency(r.Context(), t, f, p)
			if err == nil {
				return list(rows, total), nil
			}
			// No metrics: still list them, in claim order.
			slog.Warn("pv latency order", "err", err)
			p.Sort = ""
		}
		rows, total, err := t.ListPVs(r.Context(), f, p)
		return list(rows, total), err
	}))
	mux.HandleFunc("GET /api/pflexstats", s.pflexStats)
	mux.HandleFunc("GET /api/ontapstats", s.ontapStats)
}

// pvsByLatency orders the matching PVs by the write latency now of their
// storage group (PowerMax), volume (PowerFlex) or NVMe namespace / LUN
// (Trident on ONTAP, from Harvest), slowest first; PVs with no
// number go last. One latency read for every group and volume, cached.
func (s *Server) pvsByLatency(ctx context.Context, t *topology.Snapshot, f topology.PVFilter, p topology.Page) ([]topology.PVRow, int, error) {
	if s.Metrics == nil {
		return nil, 0, errors.New("metrics store not configured")
	}
	lat, err := s.latCache.get("all", func() (map[string]float64, error) {
		c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		g, err := s.instant(c, "max by (array, id) (avg_over_time(sanset_powermax_storage_group_write_response_time[15m]))",
			func(l map[string]string) string { return l["array"] + "/" + l["id"] })
		if err != nil {
			return nil, err
		}
		v, err := s.instant(c, "max by (system, volume) (avg_over_time(sanset_powerflex_volume_write_latency_ms[15m]))",
			func(l map[string]string) string { return "pf:" + l["system"] + "/" + l["volume"] })
		if err != nil {
			return nil, err
		}
		for k, x := range v {
			g[k] = x
		}
		// Trident ontap-san FlexVols, through Harvest (optional: no Harvest, no numbers).
		if n, err := s.instant(c, "max by (path) (avg_over_time(namespace_avg_write_latency[15m])) / 1000",
			func(l map[string]string) string { return "na:" + flexVolOf(l["path"]) }); err == nil {
			for k, x := range n {
				g[k] = max(g[k], x)
			}
		}
		if n, err := s.instant(c, "max by (volume) (avg_over_time(lun_avg_write_latency[15m])) / 1000",
			func(l map[string]string) string { return "na:" + l["volume"] }); err == nil {
			for k, x := range n {
				g[k] = max(g[k], x)
			}
		}
		return g, nil
	})
	if err != nil {
		return nil, 0, err
	}
	// The PVs and their keys depend only on the snapshot and the filter.
	all, err := s.pvKeyCache.get(t, fmt.Sprintf("%#v", f), func() ([]topology.PVKey, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		keys, err := t.PVKeys(ctx, f)
		if keys == nil && err == nil {
			keys = []topology.PVKey{}
		}
		return keys, err
	})
	if err != nil {
		return nil, 0, err
	}
	keys := slices.Clone(all) // sorted below; the cached order stays
	val := func(k topology.PVKey) (float64, bool) {
		if k.Volume != "" {
			v, ok := lat["pf:"+k.Volume]
			return v, ok
		}
		if k.Group != "" {
			v, ok := lat[k.Group]
			return v, ok
		}
		if k.ONTAP != "" {
			v, ok := lat["na:"+k.ONTAP]
			return v, ok
		}
		return 0, false
	}
	sortByValue(keys, val, strings.HasPrefix(p.Sort, "-"))
	p.Limit = max(1, min(p.Limit, 500))
	from := min(max(p.Offset, 0), len(keys))
	to := min(from+p.Limit, len(keys))
	ids := make([]int64, 0, to-from)
	for _, k := range keys[from:to] {
		ids = append(ids, k.ID)
	}
	rows, err := t.PVsByID(ctx, ids)
	return rows, len(keys), err
}

// pflexStats is groupStats for PowerFlex volumes: ?v=system/volume (up to 200).
func (s *Server) pflexStats(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	keys := uniq(r.URL.Query()["v"])
	if len(keys) > 200 {
		keys = keys[:200]
	}
	out := map[string]*VMStat{}
	var vols []string
	for _, k := range keys {
		if _, v, ok := strings.Cut(k, "/"); ok {
			out[k] = &VMStat{}
			vols = append(vols, v)
		}
	}
	if len(vols) == 0 {
		writeJSON(w, out)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	sel := fmt.Sprintf("{volume=~%s}", metricRE(uniq(vols)))
	vk := func(l map[string]string) string { return l["system"] + "/" + l["volume"] }
	end := time.Now().Truncate(time.Minute)
	var (
		ser                 []Series
		now, rd, rio, wio   map[string]float64
		err, e1, e2, e3, e4 error
	)
	parallel(
		func() {
			ser, err = s.Metrics.QueryRange(ctx, "max by (system, volume) (avg_over_time(sanset_powerflex_volume_write_latency_ms"+sel+"[30m]))", end.Add(-24*time.Hour), end, 30*time.Minute)
		},
		func() {
			now, e1 = s.instant(ctx, "max by (system, volume) (avg_over_time(sanset_powerflex_volume_write_latency_ms"+sel+"[15m]))", vk)
		},
		func() {
			rd, e2 = s.instant(ctx, "max by (system, volume) (avg_over_time(sanset_powerflex_volume_read_latency_ms"+sel+"[15m]))", vk)
		},
		func() {
			rio, e3 = s.instant(ctx, "sum by (system, volume) (avg_over_time(sanset_powerflex_volume_read_iops"+sel+"[15m]))", vk)
		},
		func() {
			wio, e4 = s.instant(ctx, "sum by (system, volume) (avg_over_time(sanset_powerflex_volume_write_iops"+sel+"[15m]))", vk)
		},
	)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	for _, x := range ser {
		if st := out[vk(x.Labels)]; st != nil {
			for _, p := range x.Points {
				st.Spark = append(st.Spark, p[1])
			}
		}
	}
	for k, st := range out {
		if e1 == nil {
			st.Write = ptr(now, k)
		}
		if e2 == nil {
			st.Read = ptr(rd, k)
		}
	}
	for _, n := range []struct {
		m   map[string]float64
		err error
	}{{rio, e3}, {wio, e4}} {
		if n.err != nil {
			continue
		}
		for k, st := range out {
			if v, ok := n.m[k]; ok {
				if st.IOPS != nil {
					v += *st.IOPS
				}
				st.IOPS = &v
			}
		}
	}
	writeJSON(w, out)
}

// OntapStat is a Trident ontap-san PV's NVMe namespace or LUN, found in
// Harvest's metrics by the FlexVol Trident made for it, with its numbers.
type OntapStat struct {
	VMStat
	Kind      string // nvme (namespace) or lun; "" when Harvest has neither
	Cluster   string // ONTAP cluster
	SVM, Path string // namespace path or LUN path ("/vol/<flexvol>/<name>")
	Subsystem string // NVMe subsystem, when Harvest's namespace_labels names it
}

// flexVolOf is the FlexVol in an ONTAP path: "/vol/<flexvol>/<namespace or lun>".
func flexVolOf(path string) string {
	f := strings.Split(path, "/")
	if len(f) >= 3 && f[1] == "vol" {
		return f[2]
	}
	return ""
}

// ontapStats is pflexStats for Trident ontap-san PVs: ?v=<flexvol> (up to
// 200). Trident puts one NVMe namespace (sanType nvme) or one LUN (iscsi,
// fcp) in a FlexVol of its own, so the FlexVol name finds it in Harvest:
// namespace_* by path (/vol/<flexvol>/...), lun_* by volume. Harvest reports
// latency in microseconds.
func (s *Server) ontapStats(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	vols := uniq(r.URL.Query()["v"])
	if len(vols) > 200 {
		vols = vols[:200]
	}
	out := map[string]*OntapStat{}
	for _, v := range vols {
		out[v] = &OntapStat{}
	}
	if len(vols) == 0 {
		writeJSON(w, out)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	re := metricRE(vols)
	nsSel := `{path=~"/vol/(` + strings.Trim(re, `"`) + `)/.*"}`
	lunSel := "{volume=~" + re + "}"
	end := time.Now().Truncate(time.Minute)
	type kind struct {
		name, sel, by string
		vol           func(map[string]string) string
		path          func(map[string]string) string
	}
	kinds := []kind{
		{"namespace", nsSel, "cluster, svm, path", func(l map[string]string) string { return flexVolOf(l["path"]) }, func(l map[string]string) string { return l["path"] }},
		{"lun", lunSel, "cluster, svm, volume, lun", func(l map[string]string) string { return l["volume"] },
			func(l map[string]string) string { return "/vol/" + l["volume"] + "/" + l["lun"] }},
	}
	for _, k := range kinds {
		ser, err := s.Metrics.QueryRange(ctx, "max by ("+k.by+") (avg_over_time("+k.name+"_avg_write_latency"+k.sel+"[30m])) / 1000", end.Add(-24*time.Hour), end, 30*time.Minute)
		if err != nil {
			continue
		}
		for _, x := range ser {
			st := out[k.vol(x.Labels)]
			if st == nil || st.Kind != "" {
				continue
			}
			st.Kind, st.Cluster, st.SVM, st.Path = map[string]string{"namespace": "nvme", "lun": "lun"}[k.name], x.Labels["cluster"], x.Labels["svm"], k.path(x.Labels)
			for _, p := range x.Points {
				st.Spark = append(st.Spark, p[1])
			}
		}
		key := func(l map[string]string) string { return k.vol(l) }
		if now, err := s.instant(ctx, "max by ("+k.by+") (avg_over_time("+k.name+"_avg_write_latency"+k.sel+"[15m])) / 1000", key); err == nil {
			for v, st := range out {
				if x, ok := now[v]; ok && st.Write == nil {
					st.Write = &x
				}
			}
		}
		if rd, err := s.instant(ctx, "max by ("+k.by+") (avg_over_time("+k.name+"_avg_read_latency"+k.sel+"[15m])) / 1000", key); err == nil {
			for v, st := range out {
				if x, ok := rd[v]; ok && st.Read == nil {
					st.Read = &x
				}
			}
		}
		for _, op := range []string{"read", "write"} {
			io, err := s.instant(ctx, "sum by ("+k.by+") (avg_over_time("+k.name+"_"+op+"_ops"+k.sel+"[15m]))", key)
			if err != nil {
				continue
			}
			for v, st := range out {
				if x, ok := io[v]; ok && st.Kind == map[string]string{"namespace": "nvme", "lun": "lun"}[k.name] {
					if st.IOPS != nil && op == "write" {
						x += *st.IOPS
					}
					st.IOPS = &x
				}
			}
		}
	}
	// The NVMe subsystem the namespace is mapped to (Harvest's REST namespace template).
	if sub, err := s.Metrics.QueryRange(ctx, "max by (path, subsystem) (last_over_time(namespace_labels"+nsSel+"[2h]))", end, end, time.Minute); err == nil {
		for _, x := range sub {
			if st := out[flexVolOf(x.Labels["path"])]; st != nil && x.Labels["subsystem"] != "" {
				st.Subsystem = x.Labels["subsystem"]
			}
		}
	}
	writeJSON(w, out)
}
