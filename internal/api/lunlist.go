package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// groupMetric is one estate-wide storage group number, keyed "array/group":
// "lat" write response time, "iops" host IOs, "mbps" host throughput in bytes per
// second, all 15-minute averages.
func (s *Server) groupMetric(key string) (map[string]float64, error) {
	return s.vmMetricCache.getFresh("group:"+key, func() (map[string]float64, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		gk := func(l map[string]string) string { return l["array"] + "/" + l["id"] }
		key, isMax := strings.CutSuffix(key, "max") // "iopsmax", "mbpsmax": the highest sample of the 15 minutes
		q := func(x string) string {
			if isMax {
				return maxOf(x)
			}
			return x
		}
		if key == "iops" {
			return s.instant(ctx, q("max by (array, id) (avg_over_time(sanset_powermax_storage_group_host_ios[15m]))"), gk)
		}
		if key == "mbps" {
			// MB/s to bytes in Go: the same number from every metrics store (the demo's reads no arithmetic).
			m, err := s.instant(ctx, q("max by (array, id) (avg_over_time(sanset_powermax_storage_group_host_mbs[15m]))"), gk)
			for k, v := range m {
				m[k] = v * (1 << 20)
			}
			return m, err
		}
		return s.instant(ctx, q("max by (array, id) (avg_over_time(sanset_powermax_storage_group_write_response_time[15m]))"), gk)
	})
}

// lunPartialKey marks a lunMetric answer missing a platform's numbers; the rest of the key names them.
const lunPartialKey = "!partial|"

// lunPartial names the platforms a lunMetric answer lacks ("" when complete).
func lunPartial(m map[string]float64) string {
	for k := range m {
		if strings.HasPrefix(k, lunPartialKey) {
			return k[len(lunPartialKey):]
		}
	}
	return ""
}

// lunSorted is the LUN list's order and which platforms' numbers it lacks.
type lunSorted struct {
	Keys    []topology.LUNKey
	Partial string
}

// lunMetric is the LUN list's sort number for every LUN that has one: its
// own (NetApp "na|cluster/svm/volume/lun", PowerFlex "pf|system/volume",
// PowerMax device "pm|array/device", the key lunstats reads: an NVMe device's
// NAA is eui.<NGUID>, not its series' naa label) and the PowerMax storage groups' ("g|array/sg"),
// for devices with no numbers of their own. The group read must work; the
// per-LUN reads only add (a failed one leaves those LUNs on their group or
// last).
func (s *Server) lunMetric(key string) (map[string]float64, error) {
	return s.vmMetricCache.getFresh("lun:"+key, func() (map[string]float64, error) {
		g, err := s.groupMetric(key)
		if err != nil {
			return nil, err
		}
		out := make(map[string]float64, len(g))
		for k, v := range g {
			out["g|"+k] = v
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var na, pf, pm, vs map[string]float64
		var naErr, pfErr, pmErr, vsErr error
		vsk := func(l map[string]string) string { return "vs|" + l["cluster"] + "/" + l["volume"] }
		// Any template's LUN labels, and NVMe namespaces (namespace_*, path only): naLUNKey reads both.
		nak := func(l map[string]string) string { return "na|" + naLUNKey(l) }
		naOne := func(metric, fn, tail string) string { // fn(metric[15m]) of LUNs and namespaces
			return naBoth(metric, func(m string, _ bool) string { return fn + "(" + m + tail + ")" })
		}
		pfk := func(l map[string]string) string { return "pf|" + l["system"] + "/" + l["volume"] }
		pmk := func(l map[string]string) string { return "pm|" + l["array"] + "/" + l["device"] }
		base, isMax := strings.CutSuffix(key, "max") // "iopsmax", "mbpsmax": the highest sample of the 15 minutes
		instant := func(ctx context.Context, q string, k func(map[string]string) string) (map[string]float64, error) {
			if isMax {
				q = maxOf(q)
			}
			return s.instant(ctx, q, k)
		}
		switch base {
		case "mbps":
			// bytes per second: NetApp, PowerFlex and VAST read + write, PowerMax the device's total (MB/s).
			// Sums and units in Go, not in the query: the same number from every metrics store.
			sumOf := func(k func(map[string]string) string, scale float64, qs ...string) (map[string]float64, error) {
				out := map[string]float64{}
				var err error
				for _, q := range qs {
					v, e := instant(ctx, q, k)
					if e != nil {
						err = e
					}
					for key, x := range v {
						out[key] += x * scale
					}
				}
				return out, err
			}
			parallel(
				func() {
					na, naErr = sumOf(nak, 1, "max by ("+naLUNBy+") "+naOne("lun_read_data", "avg_over_time", "[15m]"), "max by ("+naLUNBy+") "+naOne("lun_write_data", "avg_over_time", "[15m]"))
				},
				func() {
					pf, pfErr = sumOf(pfk, 1, "max by (system, volume) (avg_over_time(sanset_powerflex_volume_read_bytes_per_second[15m]))", "max by (system, volume) (avg_over_time(sanset_powerflex_volume_write_bytes_per_second[15m]))")
				},
				func() {
					pm, pmErr = sumOf(pmk, 1<<20, "max by (array, device) (avg_over_time(sanset_powermax_device_host_mbs[15m]))")
				},
				func() {
					vs, vsErr = sumOf(vsk, 1, "max by (cluster, volume) (avg_over_time(sanset_vast_volume_read_bytes_per_second[15m]))", "max by (cluster, volume) (avg_over_time(sanset_vast_volume_write_bytes_per_second[15m]))")
				})
		case "iops":
			parallel(
				func() {
					na, naErr = instant(ctx, "max by ("+naLUNBy+") "+naOne("lun_total_ops", "avg_over_time", "[15m]"), nak)
				},
				func() {
					// read + write IOPS, added up
					pf = map[string]float64{}
					for _, m := range []string{"sanset_powerflex_volume_read_iops", "sanset_powerflex_volume_write_iops"} {
						v, err := instant(ctx, "max by (system, volume) (avg_over_time("+m+"[15m]))", pfk)
						if err != nil {
							pfErr = err
						}
						for k, x := range v {
							pf[k] += x
						}
					}
				},
				func() {
					pm, pmErr = instant(ctx, "max by (array, device) (avg_over_time(sanset_powermax_device_io_rate[15m]))", pmk)
				},
				func() {
					vs, vsErr = instant(ctx, "max by (cluster, volume) (avg_over_time(sanset_vast_volume_read_iops[15m]) + avg_over_time(sanset_vast_volume_write_iops[15m]))", vsk)
				})
		default:
			parallel(
				func() {
					na, naErr = instant(ctx, "max by ("+naLUNBy+") "+naOne("lun_avg_write_latency", "avg_over_time", "[15m]")+" / 1000", nak)
				},
				func() {
					pf, pfErr = instant(ctx, "max by (system, volume) (avg_over_time(sanset_powerflex_volume_write_latency_ms[15m]))", pfk)
				},
				func() {
					pm, pmErr = instant(ctx, "max by (array, device) (avg_over_time(sanset_powermax_device_write_response_time[15m]))", pmk)
				},
				func() {
					vs, vsErr = instant(ctx, "max by (cluster, volume) (avg_over_time(sanset_vast_volume_write_latency_ms[15m]))", vsk)
				})
		}
		for _, m := range []map[string]float64{na, pf, pm, vs} {
			for k, v := range m {
				out[k] = v
			}
		}
		// A platform whose read failed sorts as if it had no numbers: say so,
		// and (lunPartial) keep the answer for seconds only, not a minute.
		var down []string
		for _, f := range []struct {
			err  error
			name string
		}{{naErr, "NetApp"}, {pfErr, "PowerFlex"}, {pmErr, "PowerMax"}, {vsErr, "VAST"}} {
			if f.err != nil {
				down = append(down, f.name)
			}
		}
		if len(down) > 0 {
			out[lunPartialKey+strings.Join(down, ", ")] = 1
		}
		return out, nil
	})
}

// listLUNs is the LUN list.
func (s *Server) listLUNs(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	return s.listLUNRows(r, t)
}

// groupKeys makes ?group= values "array/storage group": group names repeat
// across arrays, so a bare name only counts with ?array= (old links sent
// ?array=X&group=SG); without it the caller expands it to every array that has one.
func groupKeys(gs []string, array string) []string {
	out := make([]string, 0, len(gs))
	for _, g := range gs {
		if !strings.Contains(g, "/") && array != "" {
			g = array + "/" + g
		}
		out = append(out, g)
	}
	return out
}

func (s *Server) listLUNRows(r *http.Request, t *topology.Snapshot) (any, error) {
	q := r.URL.Query()
	f := topology.LUNFilter{Q: q.Get("q"), Kind: q.Get("kind"), Array: q.Get("array"), Platform: normPlatform(q.Get("platform")), PFVolume: q.Get("pfvolume"), VC: q.Get("vc")}
	// mingb: only LUNs of at least this many GiB.
	if gb, err := strconv.ParseFloat(q.Get("mingb"), 64); err == nil && gb > 0 && gb < 1<<30 {
		f.MinBytes = int64(gb * (1 << 30))
	}
	// The cache keys below end in appKey, so filters added later ride on it.
	site, err := siteParam(nil, r, t)
	if err != nil {
		return nil, err
	}
	f.Site = site
	appKey := fmt.Sprintf("|%q|%d|%q|%q|%q", f.PFVolume, f.MinBytes, f.Site, f.VC, f.Platform)
	if q.Get("slow") == "1" {
		// Devices in storage groups that are slow now, slowest group first.
		if s.Metrics == nil {
			return nil, httpErr{http.StatusServiceUnavailable, errors.New("metrics store not configured")}
		}
		e, err := s.estateFor(t, false)
		if err != nil {
			return nil, httpErr{http.StatusBadGateway, err}
		}
		f.Groups = []string{}
		for _, g := range e.Groups {
			f.Groups = append(f.Groups, g.Array+"/"+g.Name)
		}
	}
	if gs := q["group"]; len(gs) > 0 && f.Groups == nil {
		f.Groups = groupKeys(gs, f.Array) // array/storage group
		// A bare name in several arrays is each of them (every row says its
		// array), not an empty list that reads "no devices".
		var all []string
		for _, g := range f.Groups {
			if strings.Contains(g, "/") {
				all = append(all, g)
				continue
			}
			arrs, err := t.GroupArrays(r.Context(), g)
			if err != nil || len(arrs) == 0 {
				all = append(all, g)
			}
			for _, a := range arrs {
				all = append(all, a+"/"+g)
			}
		}
		f.Groups = all
	}
	p := page(r)
	key := strings.TrimPrefix(p.Sort, "-")
	if key == "size" || key == "group" {
		// Size and first group are worked out per LUN (57k at full scale): keep
		// the order for the snapshot and read one page at a time.
		ck := fmt.Sprintf("%s|%s|%s|%s|%t|%q", p.Sort, f.Q, f.Kind, f.Array, f.Groups != nil, f.Groups) + appKey
		naas, err := s.lunOrderCache.get(t, ck, func() ([]string, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			naas, err := t.LUNOrder(ctx, f, p.Sort)
			if naas == nil && err == nil {
				naas = []string{} // cached: no match is an answer too
			}
			return naas, err
		})
		if err != nil {
			return nil, err
		}
		keys := make([]topology.LUNKey, len(naas))
		for i, n := range naas {
			keys[i].NAA = n
		}
		return lunPage(r.Context(), t, keys, p)
	}
	if key != "lat" && key != "iops" && key != "mbps" && key != "iopsmax" && key != "mbpsmax" {
		// One page, cached a minute: the count and the ordered pick run over
		// all 57k LUNs (with the slow filter, against every slow group), and on
		// a bad day many people page the same slow-device list.
		sha, _ := s.Snaps.Info()
		ck := fmt.Sprintf("%s|%s|%s|%s|%s|%t|%q|%d|%d", sha, p.Sort, f.Q, f.Kind, f.Array, f.Groups != nil, f.Groups, p.Offset, p.Limit) + appKey
		return s.lunListCache.get(ck, held(s.Snaps, t, func() (any, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			rows, total, err := t.ListLUNs(ctx, f, p)
			if err != nil {
				return nil, err
			}
			return list(rows, total), nil
		}))
	}
	if s.Metrics == nil {
		return nil, httpErr{http.StatusServiceUnavailable, errors.New("metrics store not configured: cannot sort by " + key)}
	}
	ctx := r.Context()
	sha, _ := s.Snaps.Info()
	ck := fmt.Sprintf("%s|%s|%s|%s|%s|%t|%q", sha, p.Sort, f.Q, f.Kind, f.Array, f.Groups != nil, f.Groups) + appKey // nil (no slow filter) and empty (no slow groups) print alike
	sorted, err := s.lunSortCache.get(ck, held(s.Snaps, t, func() (lunSorted, error) {
		vals, err := s.lunMetric(key)
		if err != nil {
			return lunSorted{}, httpErr{http.StatusBadGateway, err}
		}
		// not the request's context: other requests (and background
		// refreshes) wait on this load
		lctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		keys, err := t.LUNKeys(lctx, f)
		if err != nil {
			return lunSorted{}, err
		}
		sortLUNKeys(keys, vals, strings.HasPrefix(p.Sort, "-"))
		return lunSorted{keys, lunPartial(vals)}, nil
	}))
	keys := sorted.Keys
	if note, ok := metricsDown(err); ok {
		// Slowest group first is the default order: with the metrics database down the list still opens.
		p.Sort = "naa"
		rows, total, lerr := t.ListLUNs(ctx, f, p)
		if lerr != nil {
			return nil, lerr
		}
		return noted(rows, total, strings.Replace(note, "name order", "NAA order", 1)), nil
	}
	if err != nil {
		return nil, err
	}
	res, err := lunPage(ctx, t, keys, p)
	if lr, ok := res.(listResp[topology.LUNRow]); ok && err == nil && sorted.Partial != "" {
		return noted(lr.Rows, lr.Total, "The order lacks "+sorted.Partial+" numbers (the metrics query failed); those LUNs are listed last. It retries within a minute."), nil
	}
	return res, err
}

// lunPage reads the rows of one page of LUNs listed in order.
func lunPage(ctx context.Context, t *topology.Snapshot, keys []topology.LUNKey, p topology.Page) (any, error) {
	lim := p.Limit
	if lim <= 0 || lim > 500 {
		lim = 50
	}
	from := min(p.Offset, len(keys))
	pg := keys[from:min(from+lim, len(keys))]
	if len(pg) == 0 {
		return list([]topology.LUNRow(nil), len(keys)), nil
	}
	// The keys already match every filter: fetch the page's rows by NAA only.
	// Passing the filter on made SQLite redo it (with slow=1, a rank join over
	// every slow group plus a count): 120-200 ms a page on a bad day.
	page := topology.LUNFilter{NAAs: make([]string, len(pg))}
	for i, k := range pg {
		page.NAAs[i] = k.NAA
	}
	rows, _, err := t.ListLUNs(ctx, page, topology.Page{Limit: 500})
	if err != nil {
		return nil, err
	}
	byNAA := make(map[string]topology.LUNRow, len(rows))
	for _, row := range rows {
		byNAA[row.NAA] = row
	}
	out := make([]topology.LUNRow, 0, len(pg))
	for _, k := range pg {
		if row, ok := byNAA[k.NAA]; ok {
			out = append(out, row)
		}
	}
	return list(out, len(keys)), nil
}

// sortLUNKeys orders LUNs by their own number (NetApp LUN, PowerFlex volume,
// PowerMax device), else their storage group's. LUNs with no number go last
// either way; ties keep NAA order.
func sortLUNKeys(keys []topology.LUNKey, vals map[string]float64, desc bool) {
	val := func(k topology.LUNKey) (float64, bool) {
		if k.Dev != "" {
			if v, ok := vals["pm|"+k.Dev]; ok {
				return v, true
			}
		}
		if k.Group != "" {
			v, ok := vals["g|"+k.Array+"/"+k.Group]
			return v, ok
		}
		if k.Sys == "" || k.Vol == "" {
			return 0, false
		}
		if v, ok := vals["na|"+k.Sys+"/"+k.Vol]; ok {
			return v, true
		}
		if v, ok := vals["pf|"+k.Sys+"/"+k.Vol]; ok {
			return v, true
		}
		v, ok := vals["vs|"+k.Sys+"/"+k.Vol]
		return v, ok
	}
	sortByValue(keys, val, desc)
}
