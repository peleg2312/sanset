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

// Per-LUN load (IOPS and throughput) for the VM page's Disks tab: /api/lunload?l=<naa>.
// The numbers are the ARRAY's for the LUN (a datastore LUN's include every VM on it),
// never a VM's per-disk numbers: Aria does not collect those. Answered as VMStat
// with only ReadIOPS, WriteIOPS, IOPS, ReadBps, WriteBps, Bps and Scope set:
// "lun" its own numbers, "group" its PowerMax storage group's. A side the source
// does not split (PowerMax devices) stays nil, with only the total.

// loadSrc names one platform's load metrics. An empty name: the source has none.
type loadSrc struct {
	rIOPS, wIOPS, tIOPS string
	rBps, wBps, tBps    string
	bpsScale            float64 // bytes in one unit of the bps metrics
}

var (
	naLoad = loadSrc{rIOPS: "lun_read_ops", wIOPS: "lun_write_ops", rBps: "lun_read_data", wBps: "lun_write_data", bpsScale: 1}
	pfLoad = loadSrc{rIOPS: "sanset_powerflex_volume_read_iops", wIOPS: "sanset_powerflex_volume_write_iops",
		rBps: "sanset_powerflex_volume_read_bytes_per_second", wBps: "sanset_powerflex_volume_write_bytes_per_second", bpsScale: 1}
	pmDevLoad = loadSrc{tIOPS: "sanset_powermax_device_io_rate", tBps: "sanset_powermax_device_host_mbs", bpsScale: 1 << 20}
	pmSGLoad  = loadSrc{rIOPS: "sanset_powermax_storage_group_host_reads", wIOPS: "sanset_powermax_storage_group_host_writes",
		tIOPS: "sanset_powermax_storage_group_host_ios", tBps: "sanset_powermax_storage_group_host_mbs", bpsScale: 1 << 20}
)

func (s *Server) lunLoad(w http.ResponseWriter, r *http.Request) {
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
	raw, err := s.lunStatsCache.get("load|"+ref.SHA+"|"+strings.Join(key, "\x00"), held(s.Snaps, ref.Snap, func() (map[string]VMStat, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return s.loadLUNLoad(ctx, ref.Snap, naas)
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
	writeJSON(w, out)
}

// loadLUNLoad reads each LUN's own load, else (PowerMax) its storage group's.
func (s *Server) loadLUNLoad(ctx context.Context, t *topology.Snapshot, naas []string) (map[string]VMStat, error) {
	keys, err := t.LUNStatKeys(ctx, naas)
	if err != nil {
		return nil, err
	}
	res := map[string]VMStat{}
	partial := false
	srcOf := map[string]loadSrc{"netapp": naLoad, "powerflex": pfLoad, "powermax": pmDevLoad}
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
		got, err := s.loadLoad(ctx, srcOf[f.platform], f.by, f.sel(ks), f.key)
		if err != nil {
			partial = true
		}
		for _, k := range ks {
			if st, ok := got[f.statKey(k)]; ok {
				st.Scope = "lun"
				res[k.NAA] = st
			}
		}
	}
	// PowerMax devices with no numbers of their own: their storage group's.
	var arrays, ids, groups []string
	byGroup := map[string][]string{}
	for _, k := range keys {
		if _, ok := res[k.NAA]; ok || k.Platform != "powermax" || k.Group == "" {
			continue
		}
		g := k.Array + "/" + k.Group
		if byGroup[g] == nil {
			groups, arrays, ids = append(groups, g), append(arrays, k.Array), append(ids, k.Group)
		}
		byGroup[g] = append(byGroup[g], k.NAA)
	}
	if len(groups) > 0 {
		sel := fmt.Sprintf("{array=~%s,id=~%s}", metricRE(uniq(arrays)), metricRE(uniq(ids)))
		gs, err := s.loadLoad(ctx, pmSGLoad, "array, id", sel, func(l map[string]string) string { return l["array"] + "/" + l["id"] })
		if err != nil {
			partial = true
		}
		for g, ns := range byGroup {
			if st, ok := gs[g]; ok {
				st.Scope = "group"
				for _, n := range ns {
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

// loadLoad runs the six reads of one source side by side and folds them into
// VMStat load fields by key. A metric the source lacks, or that has no series,
// leaves its field nil.
func (s *Server) loadLoad(ctx context.Context, src loadSrc, by, sel string, key func(map[string]string) string) (map[string]VMStat, error) {
	names := [6]string{src.rIOPS, src.wIOPS, src.tIOPS, src.rBps, src.wBps, src.tBps}
	var vals [6]map[string]float64
	var errs [6]error
	var loads []func()
	for i, m := range names {
		if m == "" {
			continue
		}
		loads = append(loads, func() {
			vals[i], errs[i] = s.instant(ctx, fmt.Sprintf("max by (%s) (avg_over_time(%s%s[15m]))", by, m, sel), key)
		})
	}
	parallel(loads...)
	err := errors.Join(errs[:]...)
	return foldLoad(vals, src.bpsScale), partialIf(err)
}

func partialIf(err error) error {
	if err != nil {
		return errPartialStats
	}
	return nil
}

// foldLoad turns the six maps (read IOPS, write IOPS, IOPS, read bps, write
// bps, bps; each keyed by object) into one VMStat per object that has any.
// The totals are the metric's own when it has one, else read + write when
// both are known: half a total is no total.
func foldLoad(v [6]map[string]float64, bpsScale float64) map[string]VMStat {
	keys := map[string]bool{}
	for _, m := range v {
		for k := range m {
			keys[k] = true
		}
	}
	out := make(map[string]VMStat, len(keys))
	for k := range keys {
		var st VMStat
		st.ReadIOPS, st.WriteIOPS, st.IOPS = ptr(v[0], k), ptr(v[1], k), ptr(v[2], k)
		st.ReadBps, st.WriteBps, st.Bps = scaled(ptr(v[3], k), bpsScale), scaled(ptr(v[4], k), bpsScale), scaled(ptr(v[5], k), bpsScale)
		if st.IOPS == nil && st.ReadIOPS != nil && st.WriteIOPS != nil {
			t := *st.ReadIOPS + *st.WriteIOPS
			st.IOPS = &t
		}
		if st.Bps == nil && st.ReadBps != nil && st.WriteBps != nil {
			t := *st.ReadBps + *st.WriteBps
			st.Bps = &t
		}
		out[k] = st
	}
	return out
}

func scaled(p *float64, f float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p * f
	return &v
}
