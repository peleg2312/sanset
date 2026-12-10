package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// Per-LUN numbers (docs/per-lun.md). A NetApp LUN has its own numbers in
// Harvest (lun_*), a PowerFlex volume in sanset_powerflex_volume_*, and a
// PowerMax device in sanset_powermax_device_* when the per-device pull is on
// (unisphere.device_metrics). A PowerMax device without numbers of its own
// shows its storage group's, with Scope "group" so the cell says so.

// lunFamily is one platform's per-LUN metrics: write and read latency (ms
// after scale) and IOPS, grouped by the labels that name one LUN.
type lunFamily struct {
	by          string   // "cluster, svm, volume, lun"
	write, read string   // metric names
	iops        []string // IOPS metrics, added up (PowerFlex: read and write)
	scale       string   // " / 1000" for Harvest microseconds
	key         func(l map[string]string) string
	sel         func(keys []topology.LUNStatKey) string
	statKey     func(k topology.LUNStatKey) string
	nsSel       func(keys []topology.LUNStatKey) string // NetApp: the namespace_* selector of the same rows (naBoth)
	platform    string
	// Load split: read and write IOPS and bytes (rb, wb) or one total (tb, unit bytesPer
	// bytes: PowerMax MB/s). "" where the source has none.
	rops, wops, rb, wb, tb string
	bytesPer               float64
}

func pick(keys []topology.LUNStatKey, f func(topology.LUNStatKey) string) string {
	var v []string
	for _, k := range keys {
		v = append(v, f(k))
	}
	return metricRE(uniq(v))
}

var lunFamilies = []lunFamily{
	{
		// Any template's LUN labels (lun as full path, vserver): ontaplabels.go.
		platform: "netapp", by: naLUNBy,
		write: "lun_avg_write_latency", read: "lun_avg_read_latency", iops: []string{"lun_total_ops"} /* read + write before Harvest 25.11 (naOps) */, scale: " / 1000",
		rops: "lun_read_ops", wops: "lun_write_ops", rb: "lun_read_data", wb: "lun_write_data", bytesPer: 1,
		key: naLUNKey,
		sel: func(ks []topology.LUNStatKey) string {
			var cl, vol, lun []string
			for _, k := range ks {
				cl, vol, lun = append(cl, k.Cluster), append(vol, k.Volume), append(lun, k.LUN)
			}
			return naLUNSel(cl, vol, lun)
		},
		statKey: func(k topology.LUNStatKey) string { return naKeyStr(k.Cluster, k.SVM, k.Volume, k.LUN) },
		nsSel: func(ks []topology.LUNStatKey) string {
			var cl, vol, lun []string
			for _, k := range ks {
				cl, vol, lun = append(cl, k.Cluster), append(vol, k.Volume), append(lun, k.LUN)
			}
			return naNSSel(cl, vol, lun)
		},
	},
	{
		platform: "powerflex", by: "system, volume",
		write: "sanset_powerflex_volume_write_latency_ms", read: "sanset_powerflex_volume_read_latency_ms",
		iops: []string{"sanset_powerflex_volume_read_iops", "sanset_powerflex_volume_write_iops"},
		rops: "sanset_powerflex_volume_read_iops", wops: "sanset_powerflex_volume_write_iops",
		rb: "sanset_powerflex_volume_read_bytes_per_second", wb: "sanset_powerflex_volume_write_bytes_per_second", bytesPer: 1,
		key: func(l map[string]string) string { return l["system"] + "/" + l["volume"] },
		sel: func(ks []topology.LUNStatKey) string {
			return fmt.Sprintf("{system=~%s,volume=~%s}", pick(ks, func(k topology.LUNStatKey) string { return k.System }),
				pick(ks, func(k topology.LUNStatKey) string { return k.PFVolume }))
		},
		statKey: func(k topology.LUNStatKey) string { return k.System + "/" + k.PFVolume },
	},
	{
		// VAST block volumes: by cluster and volume name (LUNStatKey.System, PFVolume).
		platform: "vast", by: "cluster, volume",
		write: "sanset_vast_volume_write_latency_ms", read: "sanset_vast_volume_read_latency_ms",
		iops: []string{"sanset_vast_volume_read_iops", "sanset_vast_volume_write_iops"},
		rops: "sanset_vast_volume_read_iops", wops: "sanset_vast_volume_write_iops",
		rb: "sanset_vast_volume_read_bytes_per_second", wb: "sanset_vast_volume_write_bytes_per_second", bytesPer: 1,
		key: func(l map[string]string) string { return l["cluster"] + "/" + l["volume"] },
		sel: func(ks []topology.LUNStatKey) string {
			return fmt.Sprintf("{cluster=~%s,volume=~%s}", pick(ks, func(k topology.LUNStatKey) string { return k.System }),
				pick(ks, func(k topology.LUNStatKey) string { return k.PFVolume }))
		},
		statKey: func(k topology.LUNStatKey) string { return k.System + "/" + k.PFVolume },
	},
	{
		platform: "powermax", by: "array, device",
		write: "sanset_powermax_device_write_response_time", read: "sanset_powermax_device_read_response_time", iops: []string{"sanset_powermax_device_io_rate"},
		tb: "sanset_powermax_device_host_mbs", bytesPer: 1 << 20, // no read and write split per device
		key: func(l map[string]string) string { return l["array"] + "/" + l["device"] },
		sel: func(ks []topology.LUNStatKey) string {
			return fmt.Sprintf("{array=~%s,device=~%s}", pick(ks, func(k topology.LUNStatKey) string { return k.Array }),
				pick(ks, func(k topology.LUNStatKey) string { return k.Device }))
		},
		statKey: func(k topology.LUNStatKey) string { return k.Array + "/" + k.Device },
	},
}

// lunStats is vmStats for LUNs: ?l=<naa> (up to 200), answered per NAA.
func (s *Server) lunStats(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	naas := uniq(r.URL.Query()["l"])
	if len(naas) > 200 {
		naas = naas[:200]
	}
	out := make(map[string]*VMStat, len(naas))
	if len(naas) == 0 {
		writeJSON(w, out)
		return
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	key := slices.Clone(naas)
	slices.Sort(key)
	raw, err := s.lunStatsCache.get(ref.SHA+"|"+strings.Join(key, "\x00"), held(s.Snaps, ref.Snap, func() (map[string]VMStat, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return s.loadLUNStats(ctx, ref.Snap, naas)
	}))
	if err != nil && !errors.Is(err, errPartialStats) {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	for _, n := range naas {
		if st, ok := raw[n]; ok {
			out[n] = &st
		}
	}
	dressAll(out, r)
	writeJSON(w, out)
}

// loadLUNStats reads each LUN's own numbers, else (PowerMax) its storage
// group's. errPartialStats: some reads failed.
func (s *Server) loadLUNStats(ctx context.Context, t *topology.Snapshot, naas []string) (map[string]VMStat, error) {
	keys, err := t.LUNStatKeys(ctx, naas)
	if err != nil {
		return nil, err
	}
	res := map[string]VMStat{}
	partial := false
	for _, f := range lunFamilies {
		var ks []topology.LUNStatKey
		for _, k := range keys {
			if k.Platform == f.platform && f.statKey(k) != "/" {
				ks = append(ks, k)
			}
		}
		if len(ks) == 0 {
			continue
		}
		got, err := s.loadFamilyStats(ctx, f, ks)
		if err != nil {
			partial = true
		}
		for _, k := range ks {
			if st, ok := got[f.statKey(k)]; ok && (st.Write != nil || st.IOPS != nil || st.Bps != nil) {
				st.Scope = "lun"
				res[k.NAA] = st
			}
		}
	}
	// PowerMax devices with no numbers of their own: their storage group's.
	var groups []string
	byGroup := map[string][]string{}
	for _, k := range keys {
		if _, ok := res[k.NAA]; ok || k.Platform != "powermax" || k.Group == "" {
			continue
		}
		g := k.Array + "/" + k.Group
		if byGroup[g] == nil {
			groups = append(groups, g)
		}
		byGroup[g] = append(byGroup[g], k.NAA)
	}
	if len(groups) > 0 {
		gs, err := s.loadGroupStats(ctx, groups)
		if err != nil {
			partial = true
		}
		for g, naas := range byGroup {
			if st, ok := gs[g]; ok {
				st.Scope = "group"
				for _, n := range naas {
					res[n] = st
				}
			}
		}
	}
	if partial {
		return res, errPartialStats
	}
	return res, nil
}

// loadFamilyStats is loadGroupStats for one per-LUN family, keyed by statKey.
func (s *Server) loadFamilyStats(ctx context.Context, f lunFamily, ks []topology.LUNStatKey) (map[string]VMStat, error) {
	sel := f.sel(ks)
	want := map[string]bool{}
	for _, k := range ks {
		want[f.statKey(k)] = true
	}
	end := time.Now().Truncate(time.Minute)
	nsSel := ""
	if f.nsSel != nil {
		nsSel = f.nsSel(ks)
	}
	// rd is fn(metric sel) of one metric: on NetApp over LUNs and NVMe namespaces (naBoth).
	readBoth := func(metric string, fn func(m, sel string) string) string {
		if nsSel == "" {
			return latAlt(metric, func(m string) string { return fn(m, sel) })
		}
		return naBoth(metric, func(m string, ns bool) string {
			if ns {
				return fn(m, nsSel)
			}
			return fn(m, sel)
		})
	}
	maxQ := func(metric, window string) string {
		return "max by (" + f.by + ") (" + readBoth(metric, func(m, sl string) string { return "avg_over_time(" + m + sl + "[" + window + "])" }) + ")" + f.scale
	}
	var (
		ser        []Series
		now, rd    map[string]float64
		wn, rn     map[string]float64
		e0, e1, e2 error
		e3         error
		eWn, eRn   error
	)
	var split [5]map[string]float64 // rops, wops, rb, wb, tb
	ios := make([]map[string]float64, len(f.iops))
	errs := make([]error, len(f.iops))
	loads := []func(){
		func() {
			ser, e0 = s.Metrics.QueryRange(ctx, maxQ(f.write, "30m"), end.Add(-24*time.Hour), end, 30*time.Minute)
		},
		func() { now, e1 = s.instant(ctx, maxQ(f.write, "15m"), f.key) },
		func() { rd, e2 = s.instant(ctx, maxQ(f.read, "15m"), f.key) },
		// Normals: the 4-week median; a failed read only leaves them out.
		func() {
			wn, eWn = s.instant(ctx, norm28("max by ("+f.by+") ("+readBoth(f.write, func(m, sl string) string { return "quantile_over_time(0.5, " + m + sl + "[28d])" })+")"+f.scale), f.key)
		},
		func() {
			rn, eRn = s.instant(ctx, norm28("max by ("+f.by+") ("+readBoth(f.read, func(m, sl string) string { return "quantile_over_time(0.5, " + m + sl + "[28d])" })+")"+f.scale), f.key)
		},
	}
	// The highest sample of the same 15 minutes (loadmax.go): a failed read only leaves the max out.
	iosMax := make([]map[string]float64, len(f.iops))
	var splitMax [5]map[string]float64
	for i, m := range f.iops {
		q := fmt.Sprintf("max by (%s) (avg_over_time(%s%s[15m]))", f.by, m, sel)
		if m == "lun_total_ops" { // Harvest before 25.11 has none: read + write
			q = "max by (" + f.by + ") " + naOps(func(x string) string { return "avg_over_time(" + x + sel + "[15m])" })
			if nsSel != "" {
				q = "max by (" + f.by + ") " + readBoth(m, func(x, sl string) string { return "avg_over_time(" + x + sl + "[15m])" })
			}
		}
		loads = append(loads, func() { ios[i], errs[i] = s.instant(ctx, q, f.key) },
			func() { iosMax[i], _ = s.instant(ctx, maxOf(q), f.key) })
	}
	for i, m := range []string{f.rops, f.wops, f.rb, f.wb, f.tb} {
		if m == "" {
			continue
		}
		q := fmt.Sprintf("max by (%s) (avg_over_time(%s%s[15m]))", f.by, m, sel)
		if nsSel != "" {
			q = "max by (" + f.by + ") " + readBoth(m, func(x, sl string) string { return "avg_over_time(" + x + sl + "[15m])" })
		}
		loads = append(loads, func() { // a failed read only leaves the split out
			split[i], _ = s.instant(ctx, q, f.key)
		}, func() { splitMax[i], _ = s.instant(ctx, maxOf(q), f.key) })
	}
	parallel(loads...)
	var io map[string]float64
	for i := range ios {
		if errs[i] != nil {
			e3 = errs[i]
		}
		for k, v := range ios[i] {
			if io == nil {
				io = map[string]float64{}
			}
			io[k] += v
		}
	}
	out := map[string]*VMStat{}
	get := func(k string) *VMStat {
		if out[k] == nil {
			out[k] = &VMStat{}
		}
		return out[k]
	}
	if e0 == nil {
		for _, x := range ser {
			if k := f.key(x.Labels); want[k] {
				st := get(k)
				if len(st.Spark) > 0 { // a second series for the LUN (same name in two qtrees): one line, not both end to end
					continue
				}
				for _, p := range x.Points {
					st.Spark = append(st.Spark, p[1])
				}
			}
		}
	}
	for k := range want {
		if ptr(now, k) == nil && ptr(io, k) == nil && ptr(rd, k) == nil && ptr(split[4], k) == nil && ptr(split[2], k) == nil {
			continue
		}
		st := get(k)
		st.Write, st.Read, st.IOPS = ptr(now, k), ptr(rd, k), ptr(io, k)
		st.WriteNormal, st.ReadNormal = ptr(wn, k), ptr(rn, k)
		st.NormalUnreadable = eWn != nil || eRn != nil
		st.ReadIOPS, st.WriteIOPS = ptr(split[0], k), ptr(split[1], k)
		st.ReadBps, st.WriteBps = scaled(ptr(split[2], k), f.bytesPer), scaled(ptr(split[3], k), f.bytesPer)
		if st.ReadBps != nil || st.WriteBps != nil {
			st.Bps = sumPtr(st.ReadBps, st.WriteBps)
		} else {
			st.Bps = scaled(ptr(split[4], k), f.bytesPer)
		}
		fillArrayMax(st, k, arrayMaxKind(f.platform), iosMax, splitMax, f.bytesPer)
	}
	res := make(map[string]VMStat, len(out))
	for k, st := range out {
		res[k] = *st
	}
	if e1 != nil || e2 != nil || e3 != nil || eWn != nil || eRn != nil {
		return res, errPartialStats
	}
	return res, nil
}
