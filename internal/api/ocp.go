package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// OpenShift volumes page: /api/ocp (per-cluster summary), /api/ocp/pvs (the
// paged PV list) and /api/pflexstats (PowerFlex volume latency cells).

func (s *Server) ocpRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/ocp", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		return t.OpenShift(r.Context())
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
}

// pvsByLatency orders the matching PVs by the write latency now of their
// storage group (PowerMax) or volume (PowerFlex), slowest first; PVs with no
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
		return g, nil
	})
	if err != nil {
		return nil, 0, err
	}
	keys, err := t.PVKeys(ctx, f)
	if err != nil {
		return nil, 0, err
	}
	val := func(k topology.PVKey) (float64, bool) {
		if k.Volume != "" {
			v, ok := lat["pf:"+k.Volume]
			return v, ok
		}
		if k.Group != "" {
			v, ok := lat[k.Group]
			return v, ok
		}
		return 0, false
	}
	asc := !strings.HasPrefix(p.Sort, "-")
	sort.SliceStable(keys, func(i, j int) bool {
		a, aok := val(keys[i])
		b, bok := val(keys[j])
		if aok != bok {
			return aok
		}
		if asc {
			return a < b
		}
		return a > b
	})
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
	ser, err := s.Metrics.QueryRange(ctx, "max by (system, volume) (avg_over_time(sanset_powerflex_volume_write_latency_ms"+sel+"[30m]))", end.Add(-24*time.Hour), end, 30*time.Minute)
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
	if now, err := s.instant(ctx, "max by (system, volume) (avg_over_time(sanset_powerflex_volume_write_latency_ms"+sel+"[15m]))", vk); err == nil {
		for k, st := range out {
			st.Write = ptr(now, k)
		}
	}
	if rd, err := s.instant(ctx, "max by (system, volume) (avg_over_time(sanset_powerflex_volume_read_latency_ms"+sel+"[15m]))", vk); err == nil {
		for k, st := range out {
			st.Read = ptr(rd, k)
		}
	}
	for _, m := range []string{"read", "write"} {
		n, err := s.instant(ctx, "sum by (system, volume) (avg_over_time(sanset_powerflex_volume_"+m+"_iops"+sel+"[15m]))", vk)
		if err != nil {
			continue
		}
		for k, st := range out {
			if v, ok := n[k]; ok {
				if st.IOPS != nil {
					v += *st.IOPS
				}
				st.IOPS = &v
			}
		}
	}
	writeJSON(w, out)
}
