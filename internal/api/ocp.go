package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// OpenShift volumes page: /api/ocp (per-cluster summary), /api/ocp/pvs (the
// paged PV list) and /api/pflexstats (PowerFlex volume latency cells).

func (s *Server) ocpRoutes(mux *http.ServeMux) {
	// Whole-estate sums over ~12k PVs (~100 ms): once per snapshot.
	mux.HandleFunc("GET /api/ocp", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		site, err := siteParam(w, r, t)
		if err != nil {
			return nil, err
		}
		v, err := s.pageCache.get(t, "ocp", func() (any, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			return t.OpenShift(ctx)
		})
		if err != nil {
			return v, err
		}
		all := s.ocpWithReasons(v.(*topology.OCPSummary))
		if site == "" {
			return all, nil
		}
		// One site: its clusters, and the namespaces of those clusters.
		out := *all
		out.Clusters = onSite(all.Clusters, site, func(c topology.OCPCluster) string { return c.Site })
		keep := map[string]bool{}
		for _, c := range out.Clusters {
			keep[c.Name] = true
		}
		out.Namespaces = nil
		for _, n := range all.Namespaces {
			if keep[n.Cluster] {
				out.Namespaces = append(out.Namespaces, n)
			}
		}
		return &out, nil
	}))
	mux.HandleFunc("GET /api/ocp/pvs", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		q := r.URL.Query()
		f := topology.PVFilter{Q: q.Get("q"), Cluster: q.Get("cluster"), Namespace: q.Get("ns"), Backend: q.Get("backend"),
			StorageClass: q.Get("class"), Health: q.Get("health")}
		site, err := siteParam(w, r, t)
		if err != nil {
			return nil, err
		}
		f.Site = site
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
	mux.HandleFunc("GET /api/vaststats", s.vastStats)
	mux.HandleFunc("GET /api/ocp/pvs/why", s.snap(s.pvWhy))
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
		// Read per cluster and SVM: a PV knows only its FlexVol name, so a
		// name found on two clusters gets no number rather than the other's.
		na := map[string]float64{}
		if n, err := s.instant(c, "max by (cluster, svm, path) (avg_over_time(namespace_avg_write_latency[15m])) / 1000",
			func(l map[string]string) string { return naKeyStr(l["cluster"], l["svm"], flexVolOf(l["path"])) }); err == nil {
			maps.Copy(na, n)
		}
		if n, err := s.instant(c, "max by (cluster, svm, volume) ((avg_over_time(lun_avg_write_latency[15m]) or avg_over_time(lun_average_write_latency[15m]))) / 1000",
			func(l map[string]string) string { return naKeyStr(l["cluster"], l["svm"], l["volume"]) }); err == nil {
			for k, x := range n {
				na[k] = max(na[k], x)
			}
		}
		for k, x := range byFlexVol(na) {
			g["na:"+k] = x
		}
		for k, x := range s.vastLatAll(c) {
			g["vs:"+k] = x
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
		if k.VAST != "" {
			v, ok := lat["vs:"+k.VAST]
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
	dressAll(out, r)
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
	// Ambiguous: asked by FlexVol name alone, and Harvest has that name on
	// more than one cluster or SVM ("cluster/svm" each), so no numbers.
	Ambiguous []string `json:",omitempty"`
}

// flexVolOf is the FlexVol in an ONTAP path: "/vol/<flexvol>/<namespace or lun>".
func flexVolOf(path string) string {
	f := strings.Split(path, "/")
	if len(f) >= 3 && f[1] == "vol" {
		return f[2]
	}
	return ""
}

// byFlexVol turns ONTAP numbers keyed "cluster/svm/flexvol" into numbers
// keyed by FlexVol name alone, for what knows only the name (a Trident PV).
// A name found in more than one cluster or SVM is left out: the numbers of
// one would be shown for the other.
func byFlexVol(m map[string]float64) map[string]float64 {
	out, owner := map[string]float64{}, map[string]string{}
	for k, v := range m {
		i := strings.LastIndex(k, "/")
		name, where := k[i+1:], k[:i]
		if o, ok := owner[name]; ok && o != where {
			owner[name] = "\x00" // ambiguous
			continue
		}
		owner[name] = where
		out[name] = v
	}
	for name, o := range owner {
		if o == "\x00" {
			delete(out, name)
		}
	}
	return out
}

// ontapStats is pflexStats for Trident ontap-san PVs: ?v=<flexvol> or
// ?v=<cluster>/<svm>/<flexvol> (up to 200). Trident puts one NVMe namespace
// (sanType nvme) or one LUN (iscsi, fcp) in a FlexVol of its own, so the
// FlexVol name finds it in Harvest: namespace_* by path (/vol/<flexvol>/...),
// lun_* by volume. Harvest reports latency in microseconds. Every number is
// read per cluster and SVM: a bare FlexVol name that Harvest has on more than
// one cluster or SVM gets no numbers and lists them in Ambiguous.
func (s *Server) ontapStats(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	keys := uniq(r.URL.Query()["v"])
	if len(keys) > 200 {
		keys = keys[:200]
	}
	out := map[string]*OntapStat{}
	var vols []string
	for _, k := range keys {
		out[k] = &OntapStat{}
		vols = append(vols, k[strings.LastIndex(k, "/")+1:])
	}
	if len(vols) == 0 {
		writeJSON(w, out)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	re := metricRE(uniq(vols))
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
	// Where (cluster/svm) each requested key is: the one it names, else the
	// only place Harvest has its FlexVol.
	where := map[string]string{}
	{
		places := map[string]map[string]bool{} // flexvol -> cluster/svm
		for _, k := range kinds {
			ser, err := s.Metrics.QueryRange(ctx, "max by (cluster, svm, "+map[string]string{"namespace": "path", "lun": "volume"}[k.name]+") (last_over_time("+k.name+"_avg_write_latency"+k.sel+"[2h]))", end, end, time.Minute)
			if err != nil {
				continue
			}
			for _, x := range ser {
				v := k.vol(x.Labels)
				if places[v] == nil {
					places[v] = map[string]bool{}
				}
				places[v][naKeyStr(x.Labels["cluster"], x.Labels["svm"])] = true
			}
		}
		for key, st := range out {
			if i := strings.LastIndex(key, "/"); i >= 0 {
				where[key] = key[:i]
				continue
			}
			switch len(places[key]) {
			case 0:
			case 1:
				for p := range places[key] {
					where[key] = p
				}
			default:
				for p := range places[key] {
					st.Ambiguous = append(st.Ambiguous, p)
				}
				sort.Strings(st.Ambiguous)
			}
		}
	}
	// stat finds the entry a series belongs to: the key that names its
	// cluster/svm/flexvol, or its bare FlexVol name when that is the only place.
	stat := func(k kind, l map[string]string) (string, *OntapStat) {
		v, at := k.vol(l), naKeyStr(l["cluster"], l["svm"])
		if st := out[naKeyStr(at, v)]; st != nil {
			return naKeyStr(at, v), st
		}
		if st := out[v]; st != nil && where[v] == at {
			return v, st
		}
		return "", nil
	}
	label := map[string]string{"namespace": "nvme", "lun": "lun"}
	for _, k := range kinds {
		ser, err := s.Metrics.QueryRange(ctx, "max by ("+k.by+") (avg_over_time("+k.name+"_avg_write_latency"+k.sel+"[30m])) / 1000", end.Add(-24*time.Hour), end, 30*time.Minute)
		if err != nil {
			continue
		}
		for _, x := range ser {
			_, st := stat(k, x.Labels)
			if st == nil || st.Kind != "" {
				continue
			}
			st.Kind, st.Cluster, st.SVM, st.Path = label[k.name], x.Labels["cluster"], x.Labels["svm"], k.path(x.Labels)
			for _, p := range x.Points {
				st.Spark = append(st.Spark, p[1])
			}
		}
		key := func(l map[string]string) string { id, _ := stat(k, l); return id }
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
				if x, ok := io[v]; ok && st.Kind == label[k.name] {
					if st.IOPS != nil && op == "write" {
						x += *st.IOPS
					}
					st.IOPS = &x
				}
			}
		}
	}
	// The NVMe subsystem the namespace is mapped to (Harvest's REST namespace template).
	if sub, err := s.Metrics.QueryRange(ctx, "max by (cluster, svm, path, subsystem) (last_over_time(namespace_labels"+nsSel+"[2h]))", end, end, time.Minute); err == nil {
		for _, x := range sub {
			if _, st := stat(kinds[0], x.Labels); st != nil && x.Labels["subsystem"] != "" {
				st.Subsystem = x.Labels["subsystem"]
			}
		}
	}
	slim := r.URL.Query().Get("slim") == "1"
	for _, st := range out {
		st.VMStat.dress()
		if slim {
			st.Spark = nil
		}
	}
	writeJSON(w, out)
}
