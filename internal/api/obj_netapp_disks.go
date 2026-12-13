package api

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// naAggrDisks is the aggregate page's per-disk table: each disk's busy now
// (15 minutes) against its 7-day median, its RAID group and its user read and
// write latency, busiest first. From Harvest's per-disk series (disk_busy,
// disk_user_read_latency, disk_user_write_latency: the Disk template with
// export_data on; the default template exports only the aggregate's
// Aggregator and Max numbers). ok is false when no disk series exist.
func (s *Server) naAggrDisks(ctx context.Context, cluster, aggr string) (ObjTable, *ObjLine, bool) {
	if s.Metrics == nil {
		return ObjTable{}, nil, false
	}
	sel := "{cluster=" + strconv.Quote(cluster) + ",aggr=" + strconv.Quote(aggr) + "}"
	dk := func(l map[string]string) string { return l["disk"] }
	var busy, norm, rl, wl, rg map[string]float64
	parallel(
		func() { busy, _ = s.instant(ctx, "max by (disk) (avg_over_time(disk_busy"+sel+"[15m]))", dk) },
		func() { norm, _ = s.instant(ctx, "max by (disk) (quantile_over_time(0.5, disk_busy"+sel+"[7d]))", dk) },
		func() {
			rl, _ = s.instant(ctx, "max by (disk) (avg_over_time(disk_user_read_latency"+sel+"[15m])) / 1000", dk)
		},
		func() {
			wl, _ = s.instant(ctx, "max by (disk) (avg_over_time(disk_user_write_latency"+sel+"[15m])) / 1000", dk)
		},
		func() {
			rg, _ = s.instant(ctx, "max by (disk, raid_group) (last_over_time(disk_busy"+sel+"[1h]))", func(l map[string]string) string { return l["disk"] + "\x00" + l["raid_group"] })
		},
	)
	if len(busy) == 0 {
		return ObjTable{}, nil, false
	}
	return naDiskTable(busy, norm, rl, wl, rg), naDiskLagLine(busy), true
}

// naDiskLagLine is the aggregate page's problem for one disk far busier
// than its peers (the VM verdict's na-slow-disk, the same limits: at least
// naDiskMax busy and naDiskSkew times the aggregate's average); nil when
// no disk lags.
func naDiskLagLine(busy map[string]float64) *ObjLine {
	if len(busy) < 2 {
		return nil
	}
	top, sum := "", 0.0
	for d, v := range busy {
		sum += v
		if top == "" || v > busy[top] || v == busy[top] && d < top {
			top = d
		}
	}
	b, avg := busy[top], sum/float64(len(busy))
	if b < naDiskMax || avg <= 0 || b < naDiskSkew*avg {
		return nil
	}
	peers := (sum - b) / float64(len(busy)-1)
	return &ObjLine{Tone: "crit", Text: fmt.Sprintf("Disk %s is %.0f%% busy while its peers average %.0f%%: one slow or failing disk holds back every stripe of the aggregate (storage disk show -broken; statit on its node)", top, b, peers)}
}

// naDiskTable builds the per-disk table from the per-disk numbers. Pure, for tests.
func naDiskTable(busy, norm, rl, wl, rgOf map[string]float64) ObjTable {
	group := map[string]string{}
	for k := range rgOf {
		for i := 0; i < len(k); i++ {
			if k[i] == 0 {
				group[k[:i]] = k[i+1:]
				break
			}
		}
	}
	disks := make([]string, 0, len(busy))
	var sum float64
	for d, v := range busy {
		disks = append(disks, d)
		sum += v
	}
	avg := sum / float64(len(disks))
	sort.Slice(disks, func(i, j int) bool {
		if busy[disks[i]] != busy[disks[j]] {
			return busy[disks[i]] > busy[disks[j]]
		}
		return disks[i] < disks[j]
	})
	tb := ObjTable{Key: "disks", Title: "Disks of this aggregate, busiest first", Total: len(disks), Open: true,
		Note: fmt.Sprintf("Busy now (15 minutes) against each disk's normal (median of 7 days). The disks of a RAID group share every stripe: one disk far busier than its group (here the average is %.0f%%) holds the group back.", avg),
		Cols: []ObjCol{{Key: "disk", Label: "Disk"}, {Key: "rg", Label: "RAID group"}, {Key: "busy", Label: "Busy", Unit: "%"}, {Key: "norm", Label: "Normal", Unit: "%"},
			{Key: "x", Label: "vs normal", Unit: "x", Agg: "max"}, {Key: "rlat", Label: "Read latency", Unit: "ms"}, {Key: "wlat", Label: "Write latency", Unit: "ms"}}}
	for _, d := range disks {
		b := busy[d]
		bc := cNum(b)
		switch {
		case b >= naDiskMax:
			bc.Tone = "crit"
		case b >= naDiskMaxWarn || avg > 0 && b >= naDiskSkew*avg && b >= naDiskWarn:
			bc.Tone = "warn"
		}
		xc := ObjCell{}
		if n, ok := norm[d]; ok && n > 0 {
			xc = cNum(b / n)
			if b/n >= 2 && b >= naDiskWarn {
				xc.Tone = "warn"
			}
		}
		tb.Rows = append(tb.Rows, ObjRow{Cells: []ObjCell{cText(d), cText(group[d]), bc, cOpt(norm, d), xc, cOpt(rl, d), cOpt(wl, d)}})
	}
	return tb
}

// naLUNNormRose reads the LUNs' 7-day median IOPS and, over the page range
// (at most 6 hours), when each rose: the first 5-minute point at
// riseFactor times its range median and riseMin IOPS over it.
func (s *Server) naLUNNormRose(ctx context.Context, ls string, rng time.Duration) (map[string]float64, map[string]time.Time) {
	var norm map[string]float64
	rose := map[string]time.Time{}
	by := "max by (" + naLUNBy + ") "
	end := evalAt(ctx)
	parallel(
		func() {
			norm, _ = s.instant(ctx, by+naOps(func(m string) string { return "quantile_over_time(0.5, " + m + ls + "[7d])" }), naLUNKey)
		},
		func() {
			ser, err := s.Metrics.QueryRange(ctx, by+naOps(func(m string) string { return m + ls }), end.Add(-min(rng, 6*time.Hour)), end, 5*time.Minute)
			if err != nil {
				return
			}
			byKey := map[string][]Series{}
			for _, x := range ser {
				k := naLUNKey(x.Labels)
				byKey[k] = append(byKey[k], x)
			}
			for k, xs := range byKey {
				if at, ok := firstRise(mergeSeriesMax(xs, 1), riseFactor, riseMin); ok {
					rose[k] = at
				}
			}
		},
	)
	return norm, rose
}

const (
	riseFactor = 1.5
	riseMin    = 500.0
)

// firstRise is the time of the first point at factor times the series'
// median and at least minAbs over it.
func firstRise(pts [][2]float64, factor, minAbs float64) (time.Time, bool) {
	m := objMedian(pts)
	if m == nil || *m <= 0 {
		return time.Time{}, false
	}
	for _, pt := range pts {
		if pt[1] >= factor**m && pt[1]-*m >= minAbs {
			return time.Unix(int64(pt[0]), 0), true
		}
	}
	return time.Time{}, false
}

// lunXCell is now / normal, toned from 1.5x.
func lunXCell(now, norm map[string]float64, k string) ObjCell {
	n, ok1 := now[k]
	d, ok2 := norm[k]
	if !ok1 || !ok2 || d <= 0 {
		return ObjCell{}
	}
	c := cNum(n / d)
	switch {
	case n/d >= 2 && n-d >= riseMin:
		c.Tone = "crit"
	case n/d >= riseFactor:
		c.Tone = "warn"
	}
	return c
}

func lunRoseCell(rose map[string]time.Time, k string) ObjCell {
	if at, ok := rose[k]; ok {
		return cText(at.Local().Format("15:04"))
	}
	return ObjCell{}
}

// qosUseText is "9.9k of 12k IOPS (83%)" for a volume under a QoS max: its
// IOPS (and MB/s) now against the policy's limits, toned at 85% and 95%.
func qosUseText(ms []ObjMetric, pg naQoSPolicy) (string, string, bool) {
	var parts []string
	worst := 0.0
	if io := metricOf(ms, "iops"); io != nil && io.Now != nil && pg.MaxIOPS > 0 {
		r := *io.Now / pg.MaxIOPS
		worst = max(worst, r)
		parts = append(parts, fmt.Sprintf("%s of %s IOPS (%.0f%%)", kNum(*io.Now), kNum(pg.MaxIOPS), r*100))
	}
	rm, wm := metricOf(ms, "rmbps"), metricOf(ms, "wmbps")
	if rm != nil && wm != nil && rm.Now != nil && wm.Now != nil && pg.MaxMBs > 0 {
		mb := *rm.Now + *wm.Now
		r := mb / pg.MaxMBs
		worst = max(worst, r)
		parts = append(parts, fmt.Sprintf("%.0f of %.0f MB/s (%.0f%%)", mb, pg.MaxMBs, r*100))
	}
	if len(parts) == 0 {
		return "", "", false
	}
	tone := ""
	switch {
	case worst >= 0.95:
		tone = "crit"
	case worst >= 0.85:
		tone = "warn"
	}
	return strings.Join(parts, ", "), tone, true
}
