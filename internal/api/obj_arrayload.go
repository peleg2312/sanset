package api

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// array-load: how busy each pool and each front-end port of an array is
// (or of every array, without array=). The array page's Capacity and Front
// end tabs read it, and so does the "Array ports" page:
//   - pools: NetApp aggregates (headroom used, disk busy, worst volume
//     latency), PowerMax SRPs (response time), PowerFlex pools (worst volume
//     latency, rebuild);
//   - ports: NetApp FC ports (% busy) and FC LIFs (IOPS, MB/s, their port's
//     busy), PowerMax FE ports and FE directors (% busy, MB/s);
//   - a 24-hour heatmap of the ports: one line per port, one point per hour.
// Every number is one query for all members (grouped by the member).

func init() {
	regObj("array-load", objArrayLoad)
}

type loadPort struct {
	array, kind, name, owner, href string
	busy, mbs, iops, peak          float64
	hasBusy, hasMBs, hasIOPS       bool
	hours                          map[float64]float64
	// lifs: a NetApp FC port's LIFs, nested under its row (UX audit F68:
	// a busy port was listed twice, once as the port and once as its LIF).
	lifs []*loadPort
}

func busyTone(v, warn, bad float64) string {
	switch {
	case bad > 0 && v >= bad:
		return "crit"
	case warn > 0 && v >= warn:
		return "warn"
	}
	return ""
}

func objArrayLoad(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	array, platform := q.Get("array"), q.Get("platform")
	p := &ObjPage{Kind: "array-load", KindLabel: "Array ports", Name: "Array ports", // the title is the menu label
		Sub: "Every NetApp FC port and LIF and every PowerMax front-end port and director, busiest first"}
	if array != "" {
		p.KindLabel, p.Name, p.Sub = "Array load", array, "How busy its pools and front-end ports are"
		p.Up = []ObjLink{{Kind: "Array", Name: array, Href: arrayHrefOf(array)}}
	}
	if s.Metrics == nil {
		p.Verdict = ObjVerdict{Tone: "unknown", Title: "No metrics database"}
		return p, nil
	}
	na := platform == "" || platform == "ontap"
	pm := platform == "" || platform == "powermax"
	pf := array != "" && (platform == "" || platform == "powerflex")
	nsel, psel, fsel := "", "", ""
	if array != "" {
		nsel, psel, fsel = "{cluster="+promQ(array)+"}", "{array="+promQ(array)+"}", "{system="+promQ(array)+"}"
	}
	th := lim()
	var ports []*loadPort
	var pools []ObjRow
	end := evalAt(ctx)
	hourly := func(expr string, key func(map[string]string) string) map[string]map[float64]float64 {
		out := map[string]map[float64]float64{}
		ser, err := s.Metrics.QueryRange(ctx, expr, end.Add(-24*time.Hour), end, time.Hour)
		if err != nil {
			return out
		}
		for _, x := range ser {
			k := key(x.Labels)
			if out[k] == nil {
				out[k] = map[float64]float64{}
			}
			for _, pt := range x.Points {
				if !math.IsNaN(pt[1]) && pt[1] > out[k][pt[0]] {
					out[k][pt[0]] = pt[1]
				}
			}
		}
		return out
	}
	var naUtil, naLIFIO, naLIFR, naLIFW, pmBusy, pmMBs, pmIO, pmDir map[string]float64
	var naHours, pmHours, pmDirHours map[string]map[float64]float64
	naPortKey := func(l map[string]string) string { return l["cluster"] + "\x00" + l["node"] + "\x00" + l["port"] }
	naLIFKey := func(l map[string]string) string {
		svm := l["svm"]
		if svm == "" {
			svm = l["vserver"]
		}
		return l["cluster"] + "\x00" + svm + "\x00" + l["lif"] + "\x00" + l["node"] + "\x00" + l["port"]
	}
	pmKey := func(l map[string]string) string { return l["array"] + "\x00" + l["id"] }
	var fns []func()
	if na {
		fns = append(fns,
			func() {
				naUtil, _ = s.instant(ctx, "max by (cluster, node, port) (avg_over_time(fcp_util_percent"+nsel+"[15m]))", naPortKey)
			},
			func() {
				naHours = hourly("max by (cluster, node, port) (max_over_time(fcp_util_percent"+nsel+"[1h]))", naPortKey)
			},
			func() {
				naLIFIO, _ = s.instant(ctx, "max by (cluster, svm, vserver, lif, node, port) (avg_over_time(fcp_lif_total_ops"+nsel+"[15m]))", naLIFKey)
			},
			func() {
				naLIFR, _ = s.instant(ctx, "max by (cluster, svm, vserver, lif, node, port) (avg_over_time(fcp_lif_read_data"+nsel+"[15m]))", naLIFKey)
			},
			func() {
				naLIFW, _ = s.instant(ctx, "max by (cluster, svm, vserver, lif, node, port) (avg_over_time(fcp_lif_write_data"+nsel+"[15m]))", naLIFKey)
			})
	}
	if pm {
		fns = append(fns,
			func() {
				pmBusy, _ = s.instant(ctx, "max by (array, id) (avg_over_time(sanset_powermax_fe_port_percent_busy"+psel+"[15m]))", pmKey)
			},
			func() {
				pmHours = hourly("max by (array, id) (max_over_time(sanset_powermax_fe_port_percent_busy"+psel+"[1h]))", pmKey)
			},
			func() {
				pmMBs, _ = s.instant(ctx, "max by (array, id) (avg_over_time(sanset_powermax_fe_port_host_mbs"+psel+"[15m]))", pmKey)
			},
			func() {
				pmIO, _ = s.instant(ctx, "max by (array, id) (avg_over_time(sanset_powermax_fe_port_host_ios"+psel+"[15m]))", pmKey)
			},
			func() {
				pmDir, _ = s.instant(ctx, "max by (array, id) (avg_over_time(sanset_powermax_fe_director_percent_busy"+psel+"[15m]))", pmKey)
			},
			func() {
				pmDirHours = hourly("max by (array, id) (max_over_time(sanset_powermax_fe_director_percent_busy"+psel+"[1h]))", pmKey)
			})
	}
	if array != "" {
		fns = append(fns, func() { pools = s.loadPools(ctx, t, array, na, pm, pf, nsel, psel, fsel) })
	}
	parallel(fns...)

	peakOf := func(h map[float64]float64) float64 {
		var m float64
		for _, v := range h {
			m = math.Max(m, v)
		}
		return m
	}
	// One row per NetApp FC port, its LIFs nested under it: the port's MB/s and IOPS are its LIFs' sum.
	naPorts := map[string]*loadPort{}
	for k, v := range naUtil {
		x := strings.Split(k, "\x00")
		lp := &loadPort{array: x[0], kind: "NetApp FC port", name: x[1] + " " + x[2], owner: x[1], href: naNodeHref(x[0], x[1]),
			busy: v, hasBusy: true, hours: naHours[k], peak: peakOf(naHours[k])}
		naPorts[k] = lp
		ports = append(ports, lp)
	}
	for k, v := range naLIFIO {
		x := strings.Split(k, "\x00")
		lp := &loadPort{array: x[0], kind: "NetApp FC LIF", name: x[1] + "/" + x[2], owner: strings.TrimSpace(x[3] + " " + x[4]), href: naLIFHref(x[0], x[1], x[2]),
			iops: v, hasIOPS: true}
		if r, ok := naLIFR[k]; ok {
			lp.mbs, lp.hasMBs = r/1048576, true
		}
		if w, ok := naLIFW[k]; ok {
			lp.mbs, lp.hasMBs = lp.mbs+w/1048576, true
		}
		pk := x[0] + "\x00" + x[3] + "\x00" + x[4]
		port := naPorts[pk]
		if port == nil {
			// A LIF whose port has no busy number: the port row still holds it.
			port = &loadPort{array: x[0], kind: "NetApp FC port", name: strings.TrimSpace(x[3] + " " + x[4]), owner: x[3], href: naNodeHref(x[0], x[3])}
			naPorts[pk] = port
			ports = append(ports, port)
		}
		port.lifs = append(port.lifs, lp)
		if lp.hasIOPS {
			port.iops, port.hasIOPS = port.iops+lp.iops, true
		}
		if lp.hasMBs {
			port.mbs, port.hasMBs = port.mbs+lp.mbs, true
		}
	}
	for _, np := range naPorts {
		sort.Slice(np.lifs, func(i, j int) bool { return np.lifs[i].iops > np.lifs[j].iops })
	}
	for k, v := range pmBusy {
		x := strings.Split(k, "\x00")
		lp := &loadPort{array: x[0], kind: "PowerMax FE port", name: x[1], owner: pmaxDir(x[1]), href: objHref("pmax-port", "array", x[0], "port", x[1]),
			busy: v, hasBusy: true, hours: pmHours[k], peak: peakOf(pmHours[k])}
		if m, ok := pmMBs[k]; ok {
			lp.mbs, lp.hasMBs = m, true
		}
		if io, ok := pmIO[k]; ok {
			lp.iops, lp.hasIOPS = io, true
		}
		ports = append(ports, lp)
	}
	for k, v := range pmDir {
		x := strings.Split(k, "\x00")
		dp := &loadPort{array: x[0], kind: "PowerMax FE director", name: x[1], owner: x[1], href: objHref("pmax-director", "array", x[0], "director", x[1]),
			busy: v, hasBusy: true, hours: pmDirHours[k], peak: peakOf(pmDirHours[k])}
		// A director's MB/s and IOPS: the sum of its ports' (Unisphere gives busy only).
		for pk := range pmBusy {
			if a, id, _ := strings.Cut(pk, "\x00"); a == x[0] && pmaxDir(id) == x[1] {
				if m, ok := pmMBs[pk]; ok {
					dp.mbs, dp.hasMBs = dp.mbs+m, true
				}
				if io, ok := pmIO[pk]; ok {
					dp.iops, dp.hasIOPS = dp.iops+io, true
				}
			}
		}
		ports = append(ports, dp)
	}
	sort.Slice(ports, func(i, j int) bool {
		a, b := ports[i], ports[j]
		if a.busy != b.busy {
			return a.busy > b.busy
		}
		if a.iops != b.iops {
			return a.iops > b.iops
		}
		return a.array+a.name < b.array+b.name
	})

	pt := ObjTable{Key: "ports", Title: "Front-end ports, busiest first", Tab: "ports", Open: true, Total: len(ports),
		Note: "% busy now is the 15-minute average; peak is the highest 5-minute sample of the last 24 hours. A NetApp FC port's MB/s and IOPS are the sum of its LIFs, listed under it. A director's MB/s and IOPS are the sum of its ports'; the totals row adds the ports only.",
		Cols: []ObjCol{{Key: "port", Label: "Port"}, {Key: "kind", Label: "What"}, {Key: "on", Label: "On"},
			{Key: "busy", Label: "% busy now", Unit: "%"}, {Key: "peak", Label: "Peak (24 h)", Unit: "%", Title: "The highest 5-minute sample of the last 24 hours"},
			{Key: "mbs", Label: "MB/s", Unit: "MB/s"}, {Key: "iops", Label: "IOPS", Unit: "iops"}}}
	if array == "" {
		pt.Cols = append([]ObjCol{{Key: "array", Label: "Array"}}, pt.Cols...)
	}
	hot := 0
	for _, lp := range ports {
		row := ObjRow{}
		if array == "" {
			row.Cells = append(row.Cells, cLink(lp.array, arrayHrefOf(lp.array)))
		}
		row.Cells = append(row.Cells, cLink(lp.name, lp.href), cText(lp.kind), cText(lp.owner))
		warn, bad := th.FEBusyWarn, th.FEBusyBad
		if strings.HasSuffix(lp.kind, "director") {
			warn, bad = th.DirBusyWarn, th.DirBusyBad
		}
		if strings.HasPrefix(lp.kind, "NetApp") {
			warn, bad = 70, 90
		}
		bc := ObjCell{}
		if lp.hasBusy {
			bc = cNum(lp.busy)
			bc.Tone = busyTone(lp.busy, warn, bad)
			if bc.Tone == "crit" {
				row.Tone = "crit"
			}
			if bc.Tone != "" {
				hot++
				if hot <= 8 {
					p.Problems = append(p.Problems, ObjLine{Tone: bc.Tone, Text: fmt.Sprintf("%s %s%s is %.0f%% busy", lp.kind, lp.name, onArray(array, lp.array), lp.busy), Href: lp.href, LinkText: "Open it"})
				}
			}
		}
		pc := ObjCell{}
		if lp.peak > 0 {
			pc = cNum(lp.peak)
			pc.Tone = busyTone(lp.peak, warn, bad)
		}
		mc, ic := ObjCell{}, ObjCell{}
		if lp.hasMBs {
			mc = cNum(lp.mbs)
		}
		if lp.hasIOPS {
			ic = cNum(lp.iops)
		}
		row.Cells = append(row.Cells, bc, pc, mc, ic)
		for _, l := range lp.lifs {
			sub := ObjRow{}
			if array == "" {
				sub.Cells = append(sub.Cells, ObjCell{})
			}
			lm, li := ObjCell{}, ObjCell{}
			if l.hasMBs {
				lm = cNum(l.mbs)
			}
			if l.hasIOPS {
				li = cNum(l.iops)
			}
			sub.Cells = append(sub.Cells, cLink(l.name, l.href), cText("FC LIF on it"), cText(strings.SplitN(l.name, "/", 2)[0]), ObjCell{}, ObjCell{}, lm, li)
			row.Sub = append(row.Sub, sub)
		}
		pt.Rows = append(pt.Rows, row)
	}
	loadPortTotals(&pt, ports)
	if len(pt.Rows) > 400 {
		pt.Rows = pt.Rows[:400]
	}
	if hot > 8 {
		p.Problems = append(p.Problems, ObjLine{Tone: "warn", Text: fmt.Sprintf("and %d more busy ports", hot-8)})
	}

	// The 24-hour heatmap: the ports with the busiest hour, at most 40 rows.
	var heat []*loadPort
	for _, lp := range ports {
		if len(lp.hours) > 0 {
			heat = append(heat, lp)
		}
	}
	sort.SliceStable(heat, func(i, j int) bool { return heat[i].peak > heat[j].peak })
	hs := ObjSeriesSet{Key: "heat", Title: "% busy by hour, last 24 hours", Unit: "%", Tab: "ports",
		Note: "One row per port, one cell per hour (that hour's average). The ports with the busiest hour are on top."}
	if len(heat) > 40 {
		hs.Others = len(heat) - 40
		heat = heat[:40]
	}
	for _, lp := range heat {
		name := lp.name
		if array == "" {
			name = arrayName(lp.array) + " " + lp.name
		}
		l := memberLine(name, lp.hours, 1)
		l.Href = lp.href
		hs.Lines = append(hs.Lines, l)
	}
	if len(hs.Lines) > 0 {
		p.Series = append(p.Series, hs)
	}
	if array != "" {
		p.Tables = append(p.Tables, ObjTable{Key: "pools", Title: "Pools by load", Tab: "members", Open: true, Total: len(pools), Rows: pools,
			Note: "Headroom used is the share of the optimal point (100%: latency climbs faster than throughput). Worst latency is the slowest volume's write latency on it (NetApp, PowerFlex) or the SRP's own response time (PowerMax), 15-minute average.",
			Cols: []ObjCol{{Key: "pool", Label: "Pool"}, {Key: "head", Label: "Headroom used", Unit: "%"}, {Key: "disk", Label: "Disk busy", Unit: "%"},
				{Key: "lat", Label: "Worst latency", Unit: "ms"}, {Key: "rebuild", Label: "Rebuild", Unit: "MB/s"}, {Key: "why", Label: "Why it is marked"}}})
	}
	p.Tables = append(p.Tables, pt)
	p.Verdict = loadVerdict(p, len(ports), hot, pools)
	// Every number here is a fixed window (15-minute average, peak of the
	// last 24 hours), whatever range is picked: the page says so and the UI
	// hides the range picker (UX audit F68).
	p.Range = "fixed"
	p.Notes = append(p.Notes, "Numbers on this page: % busy now and pool load are 15-minute averages; peaks and the heatmap are the last 24 hours. The page has no time range to pick.")
	return p, nil
}

// loadVerdict is the array-load page's answer: its busy front-end ports and
// its pools past a limit (UX audit F68: the pools table marked two
// aggregates past their optimal point while the verdict spoke of ports
// only). Pool lines go to the problems, linked to the pool.
func loadVerdict(p *ObjPage, nPorts, hot int, pools []ObjRow) ObjVerdict {
	var hotPools, critPools int
	for _, r := range pools {
		if len(r.Cells) == 0 {
			continue
		}
		why := r.Cells[len(r.Cells)-1]
		if why.Tone != "crit" && why.Tone != "warn" {
			continue
		}
		hotPools++
		if why.Tone == "crit" {
			critPools++
		}
		if hotPools <= 8 {
			p.Problems = append(p.Problems, ObjLine{Tone: why.Tone, Text: fmt.Sprintf("Pool %s: %s", r.Cells[0].Text, why.Text), Href: r.Cells[0].Href, LinkText: "Open it"})
		}
	}
	var parts []string
	if hotPools > 0 {
		parts = append(parts, fmt.Sprintf("%s past a limit", nWord(hotPools, "pool")))
	}
	if hot > 0 {
		parts = append(parts, fmt.Sprintf("%s busy", nWord(hot, "front-end port")))
	}
	switch {
	case nPorts == 0 && len(pools) == 0:
		return ObjVerdict{Tone: "unknown", Title: "No port or pool numbers from the sources yet"}
	case len(parts) > 0:
		v := ObjVerdict{Tone: "warn", Title: capFirst(joinAnd(parts))}
		if hot > 3 || critPools > 0 {
			v.Tone = "crit"
		}
		return v
	case len(pools) > 0:
		return ObjVerdict{Tone: "ok", Title: "No pool past a limit and no front-end port busy"}
	}
	return ObjVerdict{Tone: "ok", Title: "No front-end port is busy"}
}

func onArray(page, array string) string {
	if page != "" {
		return ""
	}
	return " on " + arrayName(array) // full label: "on PowerMax 000197900412", not a bare serial
}

// loadPools is a row per pool of one array with its load, worst first.
func (s *Server) loadPools(ctx context.Context, t *topology.Snapshot, array string, na, pm, pf bool, nsel, psel, fsel string) []ObjRow {
	type pool struct {
		name, href                  string
		head, disk, lat, rebuild    float64
		hasHead, hasDisk, hasLat, r bool
		ownLat                      bool // the latency is the pool's own (an SRP), not its slowest volume's: it marks the pool
	}
	by := map[string]*pool{}
	get := func(n, href string) *pool {
		if by[n] == nil {
			by[n] = &pool{name: n, href: href}
		}
		return by[n]
	}
	th := lim()
	if na {
		var head, disk, vlat map[string]float64
		parallel(
			func() {
				head = s.instantBy(ctx, "max by (aggr) (avg_over_time(headroom_aggr_current_utilization"+nsel+"[15m]) / avg_over_time(headroom_aggr_optimal_point_utilization"+nsel+"[15m])) * 100", "aggr")
			},
			func() { disk = s.instantBy(ctx, "max by (aggr) (avg_over_time(aggr_disk_busy"+nsel+"[15m]))", "aggr") },
			func() {
				// Write latency of its volumes' LUNs, as the note says and the array page lists them (UX audit F59).
				vlat = s.instantBy(ctx, naWorstWriteQ(nsel, "15m"), "volume")
			},
		)
		for a, v := range head {
			x := get(a, naAggrHref(array, a))
			x.head, x.hasHead = v, true
		}
		for a, v := range disk {
			x := get(a, naAggrHref(array, a))
			x.disk, x.hasDisk = v, true
		}
		if len(vlat) > 0 {
			if rows, err := t.Rows(ctx, `SELECT name, COALESCE(aggr,'') AS aggr FROM ontap_volumes WHERE cluster = ?`, array); err == nil {
				for _, r := range rows {
					a := rowStr(r, "aggr")
					if v, ok := vlat[rowStr(r, "name")]; ok && a != "" {
						x := get(a, naAggrHref(array, a))
						if !x.hasLat || v > x.lat {
							x.lat, x.hasLat = v, true
						}
					}
				}
			}
		}
	}
	if pm {
		for srp, v := range s.instantBy(ctx, "max by (srp) (avg_over_time(sanset_powermax_srp_response_time"+psel+"[15m]))", "srp") {
			if srp == "" {
				continue
			}
			x := get(srp, objHref("pmax-srp", "array", array, "srp", srp))
			x.lat, x.hasLat, x.ownLat = v, true, true
		}
	}
	if pf {
		var lat, reb map[string]float64
		parallel(
			func() {
				lat = s.instantBy(ctx, "max by (pool) (avg_over_time(sanset_powerflex_volume_write_latency_ms"+fsel+"[15m]))", "pool")
			},
			func() {
				reb = s.instantBy(ctx, "max by (pool) (avg_over_time(sanset_powerflex_pool_rebuild_bytes_per_second"+fsel+"[15m]))", "pool")
			},
		)
		for pl, v := range lat {
			if pl == "" {
				continue
			}
			x := get(pl, objHref("pflex-pool", "system", array, "pool", pl))
			x.lat, x.hasLat = v, true
		}
		for pl, v := range reb {
			if pl == "" {
				continue
			}
			x := get(pl, objHref("pflex-pool", "system", array, "pool", pl))
			x.rebuild, x.r = v/1048576, true
		}
	}
	type scored struct {
		row  ObjRow
		rank int
		key  float64
	}
	var out []scored
	for _, x := range by {
		row := ObjRow{Cells: []ObjCell{cLink(x.name, x.href)}}
		var why []string
		rank := 0
		cell := func(has bool, v float64, tone string, w string) ObjCell {
			if !has {
				return ObjCell{}
			}
			c := cNum(v)
			c.Tone = tone
			if tone == "crit" {
				rank = max(rank, 2)
			} else if tone == "warn" {
				rank = max(rank, 1)
			}
			if tone != "" {
				why = append(why, w)
			}
			return c
		}
		row.Cells = append(row.Cells,
			cell(x.hasHead, x.head, busyTone(x.head, 85, 100), fmt.Sprintf("headroom %.0f%% used", x.head)),
			cell(x.hasDisk, x.disk, busyTone(x.disk, naDiskWarn, naDiskBad), fmt.Sprintf("disks %.0f%% busy", x.disk)),
			cell(x.hasLat, x.lat, latMark(x.ownLat, x.lat, th.SlowMs), fmt.Sprintf("response time %s", fmtUnit(x.lat, "ms"))),
			cell(x.r, x.rebuild, busyTone(x.rebuild, 50, 200), "rebuilding"))
		row.Cells = append(row.Cells, cText(strings.Join(why, ", ")))
		switch rank {
		case 2:
			row.Tone = "crit"
			row.Cells[len(row.Cells)-1].Tone = "crit"
		case 1:
			row.Cells[len(row.Cells)-1].Tone = "warn"
		}
		out = append(out, scored{row, rank, math.Max(x.head, x.disk) + x.lat})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].rank != out[j].rank {
			return out[i].rank > out[j].rank
		}
		if out[i].key != out[j].key {
			return out[i].key > out[j].key
		}
		return out[i].row.Cells[0].Text < out[j].row.Cells[0].Text
	})
	rows := make([]ObjRow, 0, len(out))
	for _, x := range out {
		rows = append(rows, x.row)
	}
	return rows
}

// latMark tones a pool's latency only when it is the pool's own; one slow
// volume does not make its pool busy (the volume's page says why it is slow).
func latMark(own bool, v, slow float64) string {
	if !own {
		return ""
	}
	return busyTone(v, slow, 4*slow)
}
