package api

// PowerFlex object pages: system, protection domain, storage pool, SDS,
// SDC and volume (docs/objects.md). Numbers from the PowerFlex collector
// (pool rebuild and rebalance traffic, degraded data, capacity, volume and
// SDS disk latency); inventory from the topology snapshot.

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

func init() {
	regObj("pflex-system", dellObj(objPflexSystem))
	regObj("pflex-pd", dellObj(objPflexPD))
	regObj("pflex-pool", dellObj(objPflexPool))
	regObj("pflex-sds", dellObj(objPflexSDS))
	regObj("pflex-sdc", dellObj(objPflexSDC))
	regObj("pflex-volume", dellObj(objPflexVolume))
}

const pflexPlat = "powerflex"

func pfSysUp(sys string) ObjLink {
	return ObjLink{Kind: "PowerFlex", Name: sys, Href: objHref("pflex-system", "system", sys)}
}

// pfPoolPD is the protection domain name of a pool ("" when not known).
func pfPoolPD(ctx context.Context, t *topology.Snapshot, sys, pool string) string {
	r, _ := t.Rows(ctx, `SELECT COALESCE(d.name,'') AS pd FROM pflex_pools p LEFT JOIN pflex_pds d ON d.source = p.source AND d.pd_id = p.pd_id WHERE p.system = ? AND p.name = ? LIMIT 1`, sys, pool)
	if len(r) == 0 {
		return ""
	}
	return rowStr(r[0], "pd")
}

// pfVolumesTable is volumes with latency and IOPS now, busiest first. where filters pflex_volumes (alias v).
func (s *Server) pfVolumesTable(ctx context.Context, t *topology.Snapshot, sys, where string, args []any, title string) (ObjTable, []string) {
	tb := ObjTable{Key: "volumes", Title: title, Open: true, Cols: []ObjCol{{Key: "vol", Label: "Volume"}, {Key: "pool", Label: "Pool"},
		{Key: "io", Label: "IOPS", Unit: "iops"}, {Key: "x", Label: "vs its normal", Unit: "x"}, {Key: "w", Label: "Write ms", Unit: "ms"}, {Key: "r", Label: "Read ms", Unit: "ms"},
		{Key: "size", Label: "Size", Unit: "bytes"}, {Key: "sdcs", Label: "SDCs", Unit: "count"}, {Key: "lun", Label: "Host device id"}}}
	rows, err := t.Rows(ctx, `SELECT v.name, COALESCE(v.pool,'') AS pool, COALESCE(v.size_bytes,0) AS size, v.sdc_count AS sdcs, COALESCE(l.naa,'') AS naa
 FROM pflex_volumes v LEFT JOIN luns l ON l.id = v.lun_id WHERE v.system = ? AND v.snapshot = 0 AND `+where+` ORDER BY v.name`, append([]any{sys}, args...)...)
	if err != nil {
		return tb, nil
	}
	ssel := "{system=" + promQ(sys) + "}"
	// read + write per volume, added in Go: the same numbers as the pool,
	// system and array totals (pfVolIOPS).
	var vio, ion, iow, w, r map[string]float64
	parallel(
		func() { vio = s.pfVolIOPS(ctx, ssel) },
		func() {
			ion = s.instantBy(ctx, "max by (volume) (quantile_over_time(0.5, sanset_powerflex_volume_write_iops"+ssel+"[7d]))", "volume")
		},
		func() {
			iow = s.instantBy(ctx, "max by (volume) (avg_over_time(sanset_powerflex_volume_write_iops"+ssel+"[15m]))", "volume")
		},
		func() {
			w = s.instantBy(ctx, "max by (volume) (avg_over_time(sanset_powerflex_volume_write_latency_ms"+ssel+"[15m]))", "volume")
		},
		func() {
			r = s.instantBy(ctx, "max by (volume) (avg_over_time(sanset_powerflex_volume_read_latency_ms"+ssel+"[15m]))", "volume")
		},
	)
	_, _, byVol := pfIOPSRollup(vio)
	io := map[string]float64{}
	for k, v := range byVol {
		io[strings.TrimPrefix(k, sys+"\x00")] = v
	}
	th := lim()
	var naas []string
	for _, x := range rows {
		n := rowStr(x, "name")
		lun := ObjCell{}
		if naa := rowStr(x, "naa"); naa != "" {
			lun = cLink(naa, lunHref(naa))
			naas = append(naas, naa)
		}
		v, ok := io[n]
		xc := ObjCell{}
		if nv := ion[n]; nv >= 1 && iow[n] > 0 {
			xc = cNum(iow[n] / nv)
			if iow[n]/nv >= th.IOPSJump && iow[n]-nv >= 300 {
				xc.Tone = "warn"
			}
		}
		wv, wok := w[n]
		rv, rok := r[n]
		tb.Rows = append(tb.Rows, ObjRow{Cells: []ObjCell{cLink(n, objHref("pflex-volume", "system", sys, "volume", n)),
			cLink(rowStr(x, "pool"), objHref("pflex-pool", "system", sys, "pool", rowStr(x, "pool"))), optNum(v, ok, ""), xc,
			optNum(wv, wok, toneOver(wv, th.SlowMs, 4*th.SlowMs)), optNum(rv, rok, toneOver(rv, th.SlowMs, 4*th.SlowMs)),
			cNum(rowFloat(x, "size")), cNum(rowFloat(x, "sdcs")), lun}})
	}
	tb.Rows = objTop(tb.Rows, 2, 0)
	tb.Total = len(tb.Rows)
	objTotals(&tb) // over every volume, before any cut
	// Every volume is sent (the UI pages them 50 at a time): a pool of
	// 1,536 volumes was cut at 300 with no way to see the rest. A whole
	// system's list stays bounded.
	if len(tb.Rows) > 5000 {
		tb.Rows = tb.Rows[:5000]
	}
	return tb, naas
}

// pfSDSTable lists SDSs (where filters pflex_sds alias x) with state and disk latency.
func (s *Server) pfSDSTable(ctx context.Context, t *topology.Snapshot, sys, pool, where string, args []any) ObjTable {
	tb := ObjTable{Key: "sds", Title: "Storage servers (SDS)", Cols: []ObjCol{{Key: "sds", Label: "SDS"}, {Key: "state", Label: "State"}, {Key: "pd", Label: "Protection domain"},
		{Key: "fs", Label: "Fault set"}, {Key: "w", Label: "Disk write ms (worst)", Unit: "ms"}, {Key: "bytes", Label: "Gives the pool", Unit: "bytes"}}}
	q := `SELECT x.name, COALESCE(x.state,'') AS state, COALESCE(d.name,'') AS pd, COALESCE(x.fault_set,'') AS fs, COALESCE(x.mdm_conn,'') AS mdm,
 COALESCE((SELECT sum(sp.bytes) FROM pflex_sds_pools sp JOIN pflex_pools p ON p.source = sp.source AND p.pool_id = sp.pool_id WHERE sp.source = x.source AND sp.sds_id = x.sds_id AND (?2 = '' OR p.name = ?2)),0) AS bytes
 FROM pflex_sds x LEFT JOIN pflex_pds d ON d.source = x.source AND d.pd_id = x.pd_id WHERE x.system = ?1 AND ` + where + ` ORDER BY x.name`
	rows, err := t.Rows(ctx, q, append([]any{sys, pool}, args...)...)
	if err != nil {
		return tb
	}
	sel := "{system=" + promQ(sys)
	if pool != "" {
		sel += ",pool=" + promQ(pool)
	}
	sel += "}"
	lat := s.instantBy(ctx, "max by (sds) (avg_over_time(sanset_powerflex_sds_disk_write_latency_ms"+sel+"[15m]))", "sds")
	for _, r := range rows {
		n := rowStr(r, "name")
		st := rowStr(r, "state")
		stc := cText(st)
		if st != "" && !pfStateOK(st) {
			stc.Tone = "crit"
		}
		l, ok := lat[n]
		tb.Rows = append(tb.Rows, ObjRow{Cells: []ObjCell{cLink(n, objHref("pflex-sds", "system", sys, "sds", n)), stc, cText(rowStr(r, "pd")), cText(rowStr(r, "fs")),
			optNum(l, ok, toneOver(l, 5, 20)), cNum(rowFloat(r, "bytes"))}})
	}
	tb.Rows = objTop(tb.Rows, 4, 0)
	tb.Total = len(tb.Rows)
	return tb
}

// pfStateOK: a PowerFlex state that means working.
func pfStateOK(st string) bool {
	s := strings.ToLower(st)
	return s == "" || strings.Contains(s, "normal") || s == "connected" || s == "active" || s == "ok" || s == "up" || s == "activeprotected" || strings.Contains(s, "operational")
}

func objPflexPool(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	sys, pool := q.Get("system"), q.Get("pool")
	if sys == "" || pool == "" {
		return nil, objBad("system and pool are needed")
	}
	sel := "{system=" + promQ(sys) + ",pool=" + promQ(pool) + "}"
	specs := []metricSpec{
		{Key: "rebuild", Label: "Rebuild traffic", Unit: "MB/s", Group: "Rebuild and rebalance", Q: "max(sanset_powerflex_pool_rebuild_bytes_per_second" + sel + ")", Scale: 1.0 / 1048576, Warn: 50, Bad: 200,
			Note: "copying lost data back after a disk or SDS failed: it competes with application I/O"},
		{Key: "rebalance", Label: "Rebalance traffic", Unit: "MB/s", Group: "Rebuild and rebalance", Q: "max(sanset_powerflex_pool_rebalance_bytes_per_second" + sel + ")", Scale: 1.0 / 1048576, Warn: 100, Bad: 300},
		{Key: "degraded", Label: "Data with one copy only", Unit: "bytes", Group: "Data with one copy only", Q: "max(sanset_powerflex_pool_degraded_bytes" + sel + ")", Warn: 1, Bad: 1 << 40, NoNormal: true,
			Note: "a second failure now would lose it"},
		pfWorstSpec(s, sel, nil),
		{Key: "r", Label: "Volume read latency (worst)", Unit: "ms", Group: "latency", Q: "max(sanset_powerflex_volume_read_latency_ms" + sel + ")", Max: true, Warn: lim().SlowMs, Bad: 4 * lim().SlowMs},
		{Key: "rio", Label: "Read IOPS", Unit: "iops", Group: "iops", Total: true, Q: "max(sanset_powerflex_pool_read_iops" + sel + ")"},
		{Key: "wio", Label: "Write IOPS", Unit: "iops", Group: "iops", Total: true, Q: "max(sanset_powerflex_pool_write_iops" + sel + ")"},
		{Key: "disk", Label: "SDS disk write latency (worst)", Unit: "ms", Group: "SDS disks", Q: "max(sanset_powerflex_sds_disk_write_latency_ms" + sel + ")", Max: true, Warn: 5, Bad: 20},
	}
	specs = append(specs, pfTotalSpecs(sel)...)
	inv, _ := t.Rows(ctx, `SELECT p.pool_id, COALESCE(d.name,'') AS pd, p.spare_pct, p.raw_bytes, p.degraded_bytes, p.rebuild_bps, p.health_read, p.read_at, p.scheme
 FROM pflex_pools p LEFT JOIN pflex_pds d ON d.source = p.source AND d.pd_id = p.pd_id WHERE p.system = ? AND p.name = ?`, sys, pool)
	p := &ObjPage{Kind: "pflex-pool", KindLabel: "PowerFlex storage pool", Name: pool, Sub: "On PowerFlex " + sys}
	s.objPrefetchHealth(t)
	metricsWait := s.objMetricsGo(ctx, specs, rng) // read while the tables load
	vt, naas := s.pfVolumesTable(ctx, t, sys, "v.pool = ?", []any{pool}, "Volumes in it, busiest first")
	if len(inv) == 0 && len(vt.Rows) == 0 && len(metricsWait()) == 0 {
		return nil, errObjNotFound
	}
	p.Up = []ObjLink{pfSysUp(sys)}
	if len(inv) > 0 {
		r := inv[0]
		if pd := rowStr(r, "pd"); pd != "" {
			p.Up = append(p.Up, ObjLink{Kind: "Protection domain", Name: pd, Href: objHref("pflex-pd", "system", sys, "pd", pd)})
		}
		if sc := rowStr(r, "scheme"); sc != "" {
			p.Facts = append(p.Facts, ObjFact{Label: "Data layout", Value: sc})
		}
		p.Facts = append(p.Facts, ObjFact{Label: "Spare", Value: fmt.Sprintf("%d%%", rowInt(r, "spare_pct"))})
	}
	cp := s.objCapPool(pflexPlat, sys, pool)
	if len(inv) > 0 {
		p.Facts = append(p.Facts, pfRawFact(rowFloat(inv[0], "raw_bytes"), cp))
	}
	f, probs := capFacts(cp)
	p.Facts, p.Problems = append(p.Facts, f...), append(p.Problems, probs...)
	p.Capacity = objCapacityOf(cp)
	p.Facts = append(p.Facts, ObjFact{Label: "Volumes", Value: fmt.Sprint(vt.Total)})
	if _, byPool, _ := pfIOPSRollup(s.pfVolIOPS(ctx, "{system="+promQ(sys)+"}")); byPool[sys+"\x00"+pool] > 0 {
		p.Facts = append(p.Facts, ObjFact{Label: "IOPS now", Value: pfIOPSText(byPool[sys+"\x00"+pool])})
	}
	p.Metrics = metricsWait()
	if rb, ok := metricNow(p.Metrics, "rebuild"); ok && rb >= 1 {
		p.Problems = append(p.Problems, ObjLine{Tone: "crit", Text: fmt.Sprintf("Rebuilding at %.0f MB/s: a disk or SDS failed and PowerFlex is copying its data again; every volume in the pool shares the back end with it", rb)})
	}
	if dg, ok := metricNow(p.Metrics, "degraded"); ok && dg > 0 {
		p.Problems = append(p.Problems, ObjLine{Tone: "crit", Text: fmt.Sprintf("%s of data has one copy only until the rebuild ends", objBytes(dg))})
	}
	sds := s.pfSDSTable(ctx, t, sys, pool, "x.sds_id IN (SELECT sp.sds_id FROM pflex_sds_pools sp JOIN pflex_pools pp ON pp.source = sp.source AND pp.pool_id = sp.pool_id WHERE pp.system = ?1 AND pp.name = ?2)", nil)
	for _, r := range sds.Rows {
		if r.Cells[1].Tone == "crit" {
			p.Problems = append(p.Problems, ObjLine{Tone: "crit", Text: fmt.Sprintf("SDS %s is %s", r.Cells[0].Text, r.Cells[1].Text), Href: r.Cells[0].Href, LinkText: "Open the SDS"})
		}
	}
	vms, _ := vmsOnDevices(ctx, t, naas)
	pw, okw := metricNow(p.Metrics, "wio")
	pr, okr := metricNow(p.Metrics, "rio")
	vmt := s.objTopVMsOn(ctx, t, vms, naas, pw+pr, okw && okr, "")
	if c := vmCulprit(vmt); c != nil {
		p.Problems = append(p.Problems, *c)
	}
	p.Tables = append(p.Tables, vt, vmt, sds)
	p.Tables = withOCPUsers(p.Tables, objOCPUsers(ctx, t, "p.pflex_volume IN (SELECT v.id FROM pflex_volumes v WHERE v.system = ? AND v.pool = ?)", sys, pool))
	if ds := objDatastores(ctx, t, naas); len(ds.Rows) > 0 {
		p.Tables = append(p.Tables, ds)
	}
	// Rebuilding: the verdict says it once, in the words of the cause.
	if rb, ok := metricNow(p.Metrics, "rebuild"); ok && rb >= 1 {
		v := ObjVerdict{Tone: "crit", Title: fmt.Sprintf("%s is rebuilding at %.0f MB/s: a disk or SDS failed and PowerFlex is copying its data again.", pool, rb)}
		if dg, ok := metricNow(p.Metrics, "degraded"); ok && dg > 0 {
			v.Lines = append(v.Lines, ObjLine{Tone: "crit", Text: fmt.Sprintf("%s of data has one copy only until it ends: a second failure now would lose it.", objBytes(dg))})
		}
		for _, m := range p.Metrics {
			if m.Key == "w" && m.Now != nil {
				x := ""
				if m.Normal != nil && *m.Normal > 0 {
					x = fmt.Sprintf(" (%.1f times its normal %.1f ms)", *m.Now / *m.Normal, *m.Normal)
				}
				v.Lines = append(v.Lines, ObjLine{Tone: m.Tone, Text: fmt.Sprintf("Every volume in the pool shares the disks with the rebuild: worst volume write latency is %.1f ms%s.", *m.Now, x)})
			}
		}
		v.Lines = append(v.Lines, ObjLine{Tone: "info", Text: "The latency comes from the rebuild, not from a VM's load (unless the VM table below shows one far over its normal), and ends when the rebuild ends. The SDS table shows which server is down or slow."})
		p.Verdict = v
	}
	p.Actions = []ObjLink{{Name: "Capacity", Href: capHref(p.Capacity)}, {Name: "System page", Href: arrHref(pflexPlat, sys)}}
	pfHealthProblems(ctx, s, t, sys, p, false)
	return p, nil
}

func objPflexVolume(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	sys, vol := q.Get("system"), q.Get("volume")
	if sys == "" || vol == "" {
		return nil, objBad("system and volume are needed")
	}
	inv, _ := t.Rows(ctx, `SELECT v.id, v.vol_id, COALESCE(v.pool,'') AS pool, COALESCE(v.size_bytes,0) AS size, COALESCE(v.alloc_bytes,-1) AS alloc, COALESCE(v.type,'') AS type,
 v.snapshot, v.sdc_count, COALESCE(l.naa,'') AS naa FROM pflex_volumes v LEFT JOIN luns l ON l.id = v.lun_id WHERE v.system = ? AND v.name = ? LIMIT 1`, sys, vol)
	sel := "{system=" + promQ(sys) + ",volume=" + promQ(vol) + "}"
	th := lim()
	specs := []metricSpec{
		{Key: "w", Label: "Write latency", Unit: "ms", Group: "latency", Q: "max(sanset_powerflex_volume_write_latency_ms" + sel + ")", Warn: th.SlowMs, Bad: 4 * th.SlowMs},
		{Key: "r", Label: "Read latency", Unit: "ms", Group: "latency", Q: "max(sanset_powerflex_volume_read_latency_ms" + sel + ")", Warn: th.SlowMs, Bad: 4 * th.SlowMs},
		{Key: "rio", Label: "Read IOPS", Unit: "iops", Group: "iops", Q: "max(sanset_powerflex_volume_read_iops" + sel + ")"},
		{Key: "wio", Label: "Write IOPS", Unit: "iops", Group: "iops", Q: "max(sanset_powerflex_volume_write_iops" + sel + ")"},
		{Key: "wmb", Label: "Write MB/s", Unit: "MB/s", Group: "mbps", Q: "max(sanset_powerflex_volume_write_bytes_per_second" + sel + ")", Scale: 1.0 / 1048576},
		{Key: "rmb", Label: "Read MB/s", Unit: "MB/s", Group: "mbps", Q: "max(sanset_powerflex_volume_read_bytes_per_second" + sel + ")", Scale: 1.0 / 1048576},
	}
	p := &ObjPage{Kind: "pflex-volume", KindLabel: "PowerFlex volume", Name: vol, Sub: "On PowerFlex " + sys}
	p.Metrics = s.objMetrics(ctx, specs, rng)
	if len(inv) == 0 && len(p.Metrics) == 0 {
		return nil, errObjNotFound
	}
	p.Up = []ObjLink{pfSysUp(sys)}
	var naas []string
	if len(inv) > 0 {
		r := inv[0]
		pool := rowStr(r, "pool")
		if pd := pfPoolPD(ctx, t, sys, pool); pd != "" {
			p.Up = append(p.Up, ObjLink{Kind: "Protection domain", Name: pd, Href: objHref("pflex-pd", "system", sys, "pd", pd)})
		}
		if pool != "" {
			p.Up = append(p.Up, ObjLink{Kind: "Pool", Name: pool, Href: objHref("pflex-pool", "system", sys, "pool", pool)})
			// The pool's state matters to every volume in it.
			psel := "{system=" + promQ(sys) + ",pool=" + promQ(pool) + "}"
			if rb, ok := s.instant1(ctx, "max(avg_over_time(sanset_powerflex_pool_rebuild_bytes_per_second"+psel+"[15m]))"); ok && rb >= 1<<20 {
				p.Problems = append(p.Problems, ObjLine{Tone: "crit", Text: fmt.Sprintf("Its pool %s is rebuilding at %.0f MB/s: the rebuild competes with this volume's I/O", pool, rb/(1<<20)),
					Href: objHref("pflex-pool", "system", sys, "pool", pool), LinkText: "Open the pool"})
			}
			if l, ok := pfVolumeLoadLine(p.Metrics, pool); ok {
				p.Problems = append(p.Problems, l)
			}
		}
		p.Facts = append(p.Facts, ObjFact{Label: "Pool", Value: pool, Href: objHref("pflex-pool", "system", sys, "pool", pool)},
			ObjFact{Label: "Size", Value: objBytes(rowFloat(r, "size"))}, ObjFact{Label: "Volume id", Value: rowStr(r, "vol_id")})
		if a := rowFloat(r, "alloc"); a >= 0 {
			p.Facts = append(p.Facts, ObjFact{Label: "Space held in the pool", Value: objBytes(a)})
		}
		if ty := rowStr(r, "type"); ty != "" {
			p.Facts = append(p.Facts, ObjFact{Label: "Type", Value: ty})
		}
		if naa := rowStr(r, "naa"); naa != "" {
			naas = []string{naa}
			p.Facts = append(p.Facts, ObjFact{Label: "Host device id", Value: naa, Href: lunHref(naa)})
			p.Actions = append(p.Actions, ObjLink{Name: "LUN page", Href: lunHref(naa)})
		}
		// SDCs mapped, with their hosts.
		maps, _ := t.Rows(ctx, `SELECT m.sdc, COALESCE(m.ip,'') AS ip, COALESCE(m.limit_iops,-1) AS limit_iops, COALESCE(m.limit_mbps,-1) AS limit_mbps, COALESCE(x.state,'') AS state, COALESCE(h.name,'') AS host, COALESCE(c.name,'') AS vc
 FROM pflex_maps m LEFT JOIN pflex_sdcs x ON x.system = ? AND (x.name = m.sdc OR x.sdc_id = m.sdc) LEFT JOIN hosts h ON h.id = x.host_id LEFT JOIN vcenters c ON c.id = h.vc_id
 WHERE m.volume = ? ORDER BY m.sdc`, sys, rowInt(r, "id"))
		mt := ObjTable{Key: "sdcs", Title: "Mapped to (SDCs)", Cols: []ObjCol{{Key: "sdc", Label: "SDC"}, {Key: "ip", Label: "IP"}, {Key: "state", Label: "State"}, {Key: "host", Label: "ESXi host"}, {Key: "limit", Label: "I/O limit on this SDC"}}}
		pi, pm := s.pfPeaks(ctx, []string{sys}, []string{vol})
		for _, m := range maps {
			sdc := rowStr(m, "sdc")
			c := cText(sdc)
			if !strings.HasPrefix(sdc, "all SDCs") {
				c.Href = objHref("pflex-sdc", "system", sys, "sdc", sdc)
			}
			hc := ObjCell{}
			if h := rowStr(m, "host"); h != "" {
				hc = cLink(h, hostHref(rowStr(m, "vc"), h))
			}
			st := cText(rowStr(m, "state"))
			if !pfStateOK(st.Text) {
				st.Tone = "crit"
			}
			mt.Rows = append(mt.Rows, ObjRow{Cells: []ObjCell{c, cText(rowStr(m, "ip")), st, hc,
				pfLimitCell(m, int(rowInt(r, "sdc_count")), ptr(pi, sys+"\x00"+vol), ptr(pm, sys+"\x00"+vol))}})
		}
		mt.Total = len(mt.Rows)
		vms, _ := vmsOnDevices(ctx, t, naas)
		vw, okw := metricNow(p.Metrics, "wio")
		vr, okr := metricNow(p.Metrics, "rio")
		p.Tables = append(p.Tables, s.objTopVMsOn(ctx, t, vms, naas, vw+vr, okw && okr, ""), mt)
		p.Tables = withOCPUsers(p.Tables, objOCPUsers(ctx, t, "p.pflex_volume = ?", rowInt(r, "id")))
		if ds := objDatastores(ctx, t, naas); len(ds.Rows) > 0 {
			p.Tables = append(p.Tables, ds)
		}
	}
	p.Actions = append(p.Actions, ObjLink{Name: "System page", Href: arrHref(pflexPlat, sys)})
	return p, nil
}

func objPflexSystem(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	sys := q.Get("system")
	if sys == "" {
		return nil, objBad("system is needed")
	}
	sel := "{system=" + promQ(sys) + "}"
	specs := []metricSpec{
		{Key: "rebuild", Label: "Rebuild traffic", Unit: "MB/s", Group: "Rebuild and rebalance", Q: "sum(sanset_powerflex_pool_rebuild_bytes_per_second" + sel + ")", Scale: 1.0 / 1048576, Warn: 50, Bad: 200},
		{Key: "degraded", Label: "Data with one copy only", Unit: "bytes", Group: "Data with one copy only", Q: "sum(sanset_powerflex_pool_degraded_bytes" + sel + ")", Warn: 1, Bad: 1 << 40, NoNormal: true},
		pfWorstSpec(s, sel, nil),
		{Key: "rio", Label: "Read IOPS", Unit: "iops", Group: "iops", Total: true, Q: "sum(sanset_powerflex_pool_read_iops" + sel + ")"},
		{Key: "wio", Label: "Write IOPS", Unit: "iops", Group: "iops", Total: true, Q: "sum(sanset_powerflex_pool_write_iops" + sel + ")"},
	}
	specs = append(specs, pfTotalSpecs(sel)...)
	p := &ObjPage{Kind: "pflex-system", KindLabel: "PowerFlex system", Name: sys}
	s.objPrefetchHealth(t)
	metricsWait := s.objMetricsGo(ctx, specs, rng) // read while the tables load
	defer func() { p.Metrics = metricsWait() }()
	pools, _ := t.Rows(ctx, `SELECT p.name, COALESCE(d.name,'') AS pd, p.raw_bytes, p.degraded_bytes, p.rebuild_bps FROM pflex_pools p LEFT JOIN pflex_pds d ON d.source = p.source AND d.pd_id = p.pd_id
 WHERE p.system = ? ORDER BY d.name, p.name`, sys)
	cnt, _ := t.Rows(ctx, `SELECT count(*) AS n FROM pflex_volumes WHERE system = ? AND snapshot = 0`, sys)
	if len(pools) == 0 && (len(cnt) == 0 || rowInt(cnt[0], "n") == 0) && len(metricsWait()) == 0 {
		return nil, errObjNotFound
	}
	p.Up = []ObjLink{{Kind: "Arrays", Name: "PowerFlex " + sys, Href: arrHref(pflexPlat, sys)}}
	if len(cnt) > 0 {
		p.Facts = append(p.Facts, ObjFact{Label: "Volumes", Value: fmt.Sprint(rowInt(cnt[0], "n"))})
	}
	if bySys, _, _ := pfIOPSRollup(s.pfVolIOPS(ctx, sel)); bySys[sys] > 0 {
		p.Facts = append(p.Facts, ObjFact{Label: "IOPS now", Value: pfIOPSText(bySys[sys])})
	}
	if n, _ := t.Rows(ctx, `SELECT count(*) AS n, sum(CASE WHEN host_id IS NOT NULL THEN 1 ELSE 0 END) AS h FROM pflex_sdcs WHERE system = ?`, sys); len(n) > 0 {
		p.Facts = append(p.Facts, ObjFact{Label: "SDCs", Value: fmt.Sprintf("%d (%d matched to ESXi hosts)", rowInt(n[0], "n"), rowInt(n[0], "h"))})
	}
	p.Tables = append(p.Tables, s.pfPoolsTable(ctx, sys, pools))
	pds, _ := t.Rows(ctx, `SELECT name, COALESCE(state,'') AS state FROM pflex_pds WHERE system = ? ORDER BY name`, sys)
	if len(pds) > 0 {
		pt := ObjTable{Key: "pds", Title: "Protection domains", Cols: []ObjCol{{Key: "pd", Label: "Protection domain"}, {Key: "state", Label: "State"}}}
		for _, r := range pds {
			st := cText(rowStr(r, "state"))
			if !pfStateOK(st.Text) {
				st.Tone = "crit"
				p.Problems = append(p.Problems, ObjLine{Tone: "crit", Text: fmt.Sprintf("Protection domain %s is %s", rowStr(r, "name"), st.Text)})
			}
			pt.Rows = append(pt.Rows, ObjRow{Cells: []ObjCell{cLink(rowStr(r, "name"), objHref("pflex-pd", "system", sys, "pd", rowStr(r, "name"))), st}})
		}
		pt.Total = len(pt.Rows)
		p.Tables = append(p.Tables, pt)
	}
	sds := s.pfSDSTable(ctx, t, sys, "", "1=1", nil)
	for _, r := range sds.Rows {
		if r.Cells[1].Tone == "crit" {
			p.Problems = append(p.Problems, ObjLine{Tone: "crit", Text: fmt.Sprintf("SDS %s is %s", r.Cells[0].Text, r.Cells[1].Text), Href: r.Cells[0].Href, LinkText: "Open the SDS"})
		}
	}
	vt, _ := s.pfVolumesTable(ctx, t, sys, "1=1", nil, "Volumes, busiest first")
	vt.Open = false
	p.Tables = append(p.Tables, vt, sds)
	p.Actions = []ObjLink{{Name: "System page", Href: arrHref(pflexPlat, sys)}}
	// One verdict for the system (UX audit F82): its array page's health
	// reasons are its problems here too.
	pfHealthProblems(ctx, s, t, sys, p, true)
	return p, nil
}

// pfWorstSpec is the "Volume write latency (worst)" tile of a set of
// volumes (sel), judged against the normal of the volume slowest now, the
// same normal the array page shows for it (normal.go).
func pfWorstSpec(s *Server, sel string, norms *latNorms) metricSpec {
	sp := metricSpec{Key: "w", Label: "Volume write latency (worst)", Unit: "ms", Group: "latency", Q: "max(sanset_powerflex_volume_write_latency_ms" + sel + ")", Max: true, Warn: lim().SlowMs, Bad: 4 * lim().SlowMs}
	if s.Metrics != nil {
		lazy := func(ctx context.Context) (float64, string, bool) {
			n := norms
			if n == nil {
				n = s.latNormsOf(ctx)
			}
			return s.worstNormal("pflex", "max by (system, volume) (avg_over_time(sanset_powerflex_volume_write_latency_ms"+sel+"[15m]))",
				func(l map[string]string) string { return l["system"] }, func(l map[string]string) string { return l["volume"] }, n)(ctx)
		}
		sp.NormalOf = lazy
	}
	return sp
}

// pfHealthProblems puts the system's health reasons (its array page's
// "Why", healthscore.go) on a PowerFlex page: as problems on the system's
// own page (own), as one line pointing at the system on its protection
// domains' and pools' pages.
func pfHealthProblems(ctx context.Context, s *Server, t *topology.Snapshot, sys string, p *ObjPage, own bool) {
	if s.Metrics == nil {
		return
	}
	lines, hs, ready := s.objHealthLines(ctx, t, hkPowerFlex, sys)
	switch {
	case !ready:
		p.Notes = append(p.Notes, "The system's health score is still being worked out: its array page shows it when ready.")
	case hs == nil:
	case own:
		p.Problems = append(p.Problems, lines...)
		p.Facts = append(p.Facts, healthFact(hs, arrHref(pflexPlat, sys)))
	case len(lines) > 0:
		p.Problems = append(p.Problems, ObjLine{Tone: "info", Text: fmt.Sprintf("The system's health is %d · %s: %s", hs.Score, hs.Color, lowerFirst(lines[0].Text)),
			Href: objHref("pflex-system", "system", sys), LinkText: "Open the system"})
	}
}

// pfPoolsTable lists pools with capacity and rebuild state now.
func (s *Server) pfPoolsTable(ctx context.Context, sys string, pools []map[string]any) ObjTable {
	tb := ObjTable{Key: "pools", Title: "Storage pools", Open: true, Cols: []ObjCol{{Key: "pool", Label: "Pool"}, {Key: "pd", Label: "Protection domain"},
		{Key: "used", Label: "Used", Unit: "%"}, {Key: "reb", Label: "Rebuild MB/s", Unit: "MB/s"}, {Key: "deg", Label: "One copy only", Unit: "bytes"}, {Key: "io", Label: "IOPS (its volumes)", Unit: "iops"}}}
	sel := "{system=" + promQ(sys) + "}"
	// used and capacity read apart and divided here: one plain series each.
	var ub, cb, reb, deg map[string]float64
	var vio map[string]float64
	parallel(
		func() {
			ub = s.instantBy(ctx, "max by (pool) (last_over_time(sanset_powerflex_pool_used_bytes"+sel+"[1h]))", "pool")
		},
		func() {
			cb = s.instantBy(ctx, "max by (pool) (last_over_time(sanset_powerflex_pool_capacity_bytes"+sel+"[1h]))", "pool")
		},
		func() {
			reb = s.instantBy(ctx, "max by (pool) (avg_over_time(sanset_powerflex_pool_rebuild_bytes_per_second"+sel+"[15m]))", "pool")
		},
		func() {
			deg = s.instantBy(ctx, "max by (pool) (last_over_time(sanset_powerflex_pool_degraded_bytes"+sel+"[1h]))", "pool")
		},
		func() { vio = s.pfVolIOPS(ctx, sel) },
	)
	used := map[string]float64{}
	for k, u := range ub {
		if c := cb[k]; c > 0 {
			used[k] = u * 100 / c
		}
	}
	// IOPS: its volumes' read + write added up, so the pools add up to the
	// system and array totals (the pool's own counters can count other I/O).
	_, byPool, _ := pfIOPSRollup(vio)
	wio := map[string]float64{}
	for k, v := range byPool {
		wio[strings.TrimPrefix(k, sys+"\x00")] = v
	}
	seen := map[string]bool{}
	add := func(name, pd string) {
		seen[name] = true
		u, uok := used[name]
		r, rok := reb[name]
		d, dok := deg[name]
		w, wok := wio[name]
		tb.Rows = append(tb.Rows, ObjRow{Cells: []ObjCell{cLink(name, objHref("pflex-pool", "system", sys, "pool", name)), cText(pd),
			optNum(u, uok, toneOver(u, 80, 90)), optNum(r/(1<<20), rok, toneOver(r, 1<<20, 50<<20)), optNum(d, dok, toneOver(d, 1, 1<<40)), optNum(w, wok, "")}})
	}
	for _, r := range pools {
		add(rowStr(r, "name"), rowStr(r, "pd"))
	}
	for k := range used {
		if len(pools) == 0 && !seen[k] && k != "" { // pools only the metrics know (no inventory yet)
			add(k, "")
		}
	}
	tb.Total = len(tb.Rows)
	return tb
}

func objPflexPD(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	sys, pd := q.Get("system"), q.Get("pd")
	if sys == "" || pd == "" {
		return nil, objBad("system and pd are needed")
	}
	r, _ := t.Rows(ctx, `SELECT pd_id, COALESCE(state,'') AS state FROM pflex_pds WHERE system = ? AND name = ? LIMIT 1`, sys, pd)
	if len(r) == 0 {
		return nil, errObjNotFound
	}
	pdID := rowStr(r[0], "pd_id")
	p := &ObjPage{Kind: "pflex-pd", KindLabel: "PowerFlex protection domain", Name: pd, Sub: "On PowerFlex " + sys, Up: []ObjLink{pfSysUp(sys)}}
	st := rowStr(r[0], "state")
	p.Facts = append(p.Facts, ObjFact{Label: "State", Value: orStr(st, "not reported")})
	if !pfStateOK(st) {
		p.Problems = append(p.Problems, ObjLine{Tone: "crit", Text: "Protection domain state: " + st})
	}
	pools, _ := t.Rows(ctx, `SELECT p.name, ? AS pd FROM pflex_pools p WHERE p.system = ? AND p.pd_id = ? ORDER BY p.name`, pd, sys, pdID)
	var names []string
	for _, x := range pools {
		names = append(names, rowStr(x, "name"))
	}
	if len(names) > 0 {
		re := metricRE(names)
		sel := "{system=" + promQ(sys) + ",pool=~" + re + "}"
		s.objPrefetchHealth(t)
		metricsWait := s.objMetricsGo(ctx, append([]metricSpec{
			{Key: "rebuild", Label: "Rebuild traffic", Unit: "MB/s", Group: "Rebuild and rebalance", Q: "sum(sanset_powerflex_pool_rebuild_bytes_per_second" + sel + ")", Scale: 1.0 / 1048576, Warn: 50, Bad: 200},
			{Key: "degraded", Label: "Data with one copy only", Unit: "bytes", Group: "Data with one copy only", Q: "sum(sanset_powerflex_pool_degraded_bytes" + sel + ")", Warn: 1, Bad: 1 << 40, NoNormal: true},
			{Key: "wio", Label: "Write IOPS", Unit: "iops", Group: "iops", Total: true, Q: "sum(sanset_powerflex_pool_write_iops" + sel + ")"},
			pfWorstSpec(s, sel, nil),
			{Key: "rio", Label: "Read IOPS", Unit: "iops", Group: "iops", Total: true, Q: "sum(sanset_powerflex_pool_read_iops" + sel + ")"},
		}, pfTotalSpecs(sel)...), rng) // read while the tables load
		defer func() { p.Metrics = metricsWait() }()
	}
	p.Tables = append(p.Tables, s.pfPoolsTable(ctx, sys, pools), s.pfSDSTable(ctx, t, sys, "", "x.pd_id = ?", []any{pdID}))
	for _, row := range p.Tables[1].Rows {
		if row.Cells[1].Tone == "crit" {
			p.Problems = append(p.Problems, ObjLine{Tone: "crit", Text: fmt.Sprintf("SDS %s is %s", row.Cells[0].Text, row.Cells[1].Text), Href: row.Cells[0].Href, LinkText: "Open the SDS"})
		}
	}
	pfHealthProblems(ctx, s, t, sys, p, false)
	return p, nil
}

func objPflexSDS(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	sys, name := q.Get("system"), q.Get("sds")
	if sys == "" || name == "" {
		return nil, objBad("system and sds are needed")
	}
	r, _ := t.Rows(ctx, `SELECT x.source, x.sds_id, COALESCE(x.state,'') AS state, COALESCE(x.mdm_conn,'') AS mdm, COALESCE(x.fault_set,'') AS fs, COALESCE(d.name,'') AS pd
 FROM pflex_sds x LEFT JOIN pflex_pds d ON d.source = x.source AND d.pd_id = x.pd_id WHERE x.system = ? AND x.name = ? LIMIT 1`, sys, name)
	sel := "{system=" + promQ(sys) + ",sds=" + promQ(name) + "}"
	p := &ObjPage{Kind: "pflex-sds", KindLabel: "PowerFlex storage server (SDS)", Name: name, Sub: "On PowerFlex " + sys}
	rsel := sel // its rebalance traffic, read by pool (the collector labels it per pool)
	if len(r) > 0 {
		pn, _ := t.Rows(ctx, `SELECT p.name FROM pflex_sds_pools sp JOIN pflex_pools p ON p.source = sp.source AND p.pool_id = sp.pool_id WHERE sp.source = ? AND sp.sds_id = ?`,
			rowStr(r[0], "source"), rowStr(r[0], "sds_id"))
		var names []string
		for _, x := range pn {
			names = append(names, rowStr(x, "name"))
		}
		if len(names) > 0 {
			rsel = "{system=" + promQ(sys) + ",pool=~" + metricRE(names) + ",sds=" + promQ(name) + "}"
		}
	}
	p.Metrics = s.objMetrics(ctx, []metricSpec{
		{Key: "w", Label: "Disk write latency (worst pool)", Unit: "ms", Group: "latency", Q: "max(sanset_powerflex_sds_disk_write_latency_ms" + sel + ")", Warn: 5, Bad: 20},
		{Key: "r", Label: "Disk read latency (worst pool)", Unit: "ms", Group: "latency", Q: "max(sanset_powerflex_sds_disk_read_latency_ms" + sel + ")", Warn: 5, Bad: 20},
		// Data moving to or from it (all its pools): a new or returning SDS takes most of a rebalance.
		{Key: "reb", Label: "Rebalance traffic", Unit: "MB/s", Group: "mbps", Q: "sum(sanset_powerflex_sds_rebalance_bytes_per_second" + rsel + ")", Scale: 1.0 / (1 << 20),
			Note: "data PowerFlex moves to or from this SDS to even out its pools"},
	}, rng)
	if len(r) == 0 && len(p.Metrics) == 0 {
		return nil, errObjNotFound
	}
	p.Up = []ObjLink{pfSysUp(sys)}
	if len(r) > 0 {
		x := r[0]
		if pd := rowStr(x, "pd"); pd != "" {
			p.Up = append(p.Up, ObjLink{Kind: "Protection domain", Name: pd, Href: objHref("pflex-pd", "system", sys, "pd", pd)})
		}
		st := rowStr(x, "state")
		tone := ""
		if !pfStateOK(st) {
			tone = "crit"
			p.Problems = append(p.Problems, ObjLine{Tone: "crit", Text: "SDS state: " + st + ": its pools rebuild without it", Href: "/impact?" + url.Values{"kind": {"sds"}, "value": {sys + "/" + name}}.Encode(), LinkText: "What it carries"})
		}
		p.Facts = append(p.Facts, ObjFact{Label: "State", Value: orStr(st, "not reported"), Tone: tone}, ObjFact{Label: "MDM connection", Value: rowStr(x, "mdm")}, ObjFact{Label: "Fault set", Value: rowStr(x, "fs")})
		pools, _ := t.Rows(ctx, `SELECT p.name, sp.disks, sp.bytes FROM pflex_sds_pools sp JOIN pflex_pools p ON p.source = sp.source AND p.pool_id = sp.pool_id
 WHERE sp.source = ? AND sp.sds_id = ? ORDER BY p.name`, rowStr(x, "source"), rowStr(x, "sds_id"))
		lat := s.instantBy(ctx, "max by (pool) (avg_over_time(sanset_powerflex_sds_disk_write_latency_ms"+sel+"[15m]))", "pool")
		pt := ObjTable{Key: "pools", Title: "Pools it gives disks to", Open: true, Cols: []ObjCol{{Key: "pool", Label: "Pool"}, {Key: "disks", Label: "Disks", Unit: "count"},
			{Key: "bytes", Label: "Capacity", Unit: "bytes"}, {Key: "w", Label: "Disk write ms", Unit: "ms"}}}
		for _, pr := range pools {
			n := rowStr(pr, "name")
			l, ok := lat[n]
			pt.Rows = append(pt.Rows, ObjRow{Cells: []ObjCell{cLink(n, objHref("pflex-pool", "system", sys, "pool", n)), cNum(rowFloat(pr, "disks")), cNum(rowFloat(pr, "bytes")), optNum(l, ok, toneOver(l, 5, 20))}})
		}
		pt.Total = len(pt.Rows)
		p.Tables = append(p.Tables, pt)
	}
	p.Actions = []ObjLink{{Name: "Impact if down", Href: "/impact?" + url.Values{"kind": {"sds"}, "value": {sys + "/" + name}}.Encode()}}
	return p, nil
}

func objPflexSDC(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	sys, name := q.Get("system"), q.Get("sdc")
	if sys == "" || name == "" {
		return nil, objBad("system and sdc are needed")
	}
	r, _ := t.Rows(ctx, `SELECT x.sdc_id, x.name, COALESCE(x.ips,'') AS ips, COALESCE(x.state,'') AS state, COALESCE(x.version,'') AS version, COALESCE(x.os,'') AS os,
 COALESCE(x.how,'') AS how, x.volumes, COALESCE(h.name,'') AS host, COALESCE(c.name,'') AS vc, COALESCE(x.ocp_cluster,'') AS ocp, COALESCE(x.ocp_node,'') AS node
 FROM pflex_sdcs x LEFT JOIN hosts h ON h.id = x.host_id LEFT JOIN vcenters c ON c.id = h.vc_id WHERE x.system = ? AND (x.name = ? OR x.sdc_id = ?) LIMIT 1`, sys, name, name)
	if len(r) == 0 {
		return nil, errObjNotFound
	}
	x := r[0]
	p := &ObjPage{Kind: "pflex-sdc", KindLabel: "PowerFlex client (SDC)", Name: rowStr(x, "name"), Sub: "On PowerFlex " + sys, Up: []ObjLink{pfSysUp(sys)}}
	st := rowStr(x, "state")
	tone := ""
	if !pfStateOK(st) {
		tone = "crit"
		p.Problems = append(p.Problems, ObjLine{Tone: "crit", Text: "SDC state: " + st + ": its host may lose its PowerFlex volumes"})
	}
	p.Facts = append(p.Facts, ObjFact{Label: "State", Value: orStr(st, "not reported"), Tone: tone}, ObjFact{Label: "IPs", Value: rowStr(x, "ips")},
		ObjFact{Label: "SDC version", Value: rowStr(x, "version")}, ObjFact{Label: "OS", Value: rowStr(x, "os")}, ObjFact{Label: "SDC id", Value: rowStr(x, "sdc_id")})
	if h := rowStr(x, "host"); h != "" {
		p.Facts = append(p.Facts, ObjFact{Label: "ESXi host", Value: h, Href: hostHref(rowStr(x, "vc"), h), Title: "Matched by " + rowStr(x, "how")})
		p.Up = append(p.Up, ObjLink{Kind: "ESXi host", Name: h, Href: hostHref(rowStr(x, "vc"), h)})
	} else if o := rowStr(x, "ocp"); o != "" {
		p.Facts = append(p.Facts, ObjFact{Label: "OpenShift node", Value: o + " / " + rowStr(x, "node"), Href: "/ocp?" + url.Values{"cluster": {o}}.Encode()})
	}
	vt, naas := s.pfVolumesTable(ctx, t, sys, "v.id IN (SELECT m.volume FROM pflex_maps m WHERE m.sdc = ? OR m.sdc = ? OR m.sdc = 'all SDCs (map to all)')",
		[]any{rowStr(x, "name"), rowStr(x, "sdc_id")}, "Volumes mapped to it, busiest first")
	p.Metrics = s.objMetrics(ctx, []metricSpec{}, rng)
	vms, _ := vmsOnDevices(ctx, t, naas)
	vmt := s.objTopVMsOn(ctx, t, vms, naas, 0, false, "")
	vmt.Open = false
	p.Tables = append(p.Tables, vt, vmt)
	p.Tables = withOCPUsers(p.Tables, objOCPUsers(ctx, t, "p.pflex_volume IN (SELECT m.volume FROM pflex_maps m JOIN pflex_volumes v ON v.id = m.volume WHERE v.system = ? AND (m.sdc = ? OR m.sdc = ?))",
		sys, rowStr(x, "name"), rowStr(x, "sdc_id")))
	return p, nil
}

// pfIOPSText is a PowerFlex total with where it comes from.
// pfTotalSpecs are the Totals row of a set of PowerFlex volumes (a pool's, a
// protection domain's, a system's; sel picks them): read and write MB/s summed,
// read and write latency weighted by each volume's read or write IOPS.
func pfTotalSpecs(sel string) []metricSpec {
	by := func(m string) string {
		return "max by (system, pool, volume) (sanset_powerflex_volume_" + m + sel + ")"
	}
	th := lim()
	return []metricSpec{
		{Key: "t_rmbps", Label: "Read MB/s", Unit: "MB/s", Group: "mbps", Total: true, Q: "sum(" + by("read_bytes_per_second") + ")", Scale: 1.0 / 1048576},
		{Key: "t_wmbps", Label: "Write MB/s", Unit: "MB/s", Group: "mbps", Total: true, Q: "sum(" + by("write_bytes_per_second") + ")", Scale: 1.0 / 1048576},
		{Key: "t_rlat", Label: "Read latency", Unit: "ms", Group: "latency", Total: true, Warn: th.SlowMs, Bad: 4 * th.SlowMs,
			Q: wavgQ(by("read_latency_ms"), by("read_iops"))},
		{Key: "t_wlat", Label: "Write latency", Unit: "ms", Group: "latency", Total: true, Warn: th.SlowMs, Bad: 4 * th.SlowMs,
			Q: wavgQ(by("write_latency_ms"), by("write_iops"))},
	}
}

func pfIOPSText(v float64) string {
	return humanNum(v) + " (read + write, its volumes added up)"
}

// pfRawFact is a pool's raw capacity (maxCapacityInKb: both copies and the
// spare). Raw below the usable capacity cannot be (WP8 F84): it is then shown
// as not usable rather than next to a larger usable figure.
func pfRawFact(raw float64, cp *Pool) ObjFact {
	f := ObjFact{Label: "Raw capacity", Value: objBytes(raw)}
	switch {
	case raw <= 0:
		f.Value = "–"
	case cp != nil && cp.Total > 0 && raw < cp.Total:
		f.Value = objBytes(raw) + " (below the usable " + objBytes(cp.Total) + ": the gateway's raw figure is not usable)"
	}
	return f
}

// pfVolumeLoadLine: the volume's own IOPS, reads + writes as the diagnosis
// counts them, at least hogRatio times its normal and 300 IOPS over it: its
// page says its load grew and that the pool's other volumes wait behind it,
// not only its latency. Pure, for tests.
func pfVolumeLoadLine(ms []ObjMetric, pool string) (ObjLine, bool) {
	r, w := metricOf(ms, "rio"), metricOf(ms, "wio")
	var now, norm float64
	for _, m := range []*ObjMetric{r, w} {
		if m == nil || m.Now == nil || m.Normal == nil {
			return ObjLine{}, false
		}
		now, norm = now+*m.Now, norm+*m.Normal
	}
	if norm <= 0 || now/norm < hogRatio || now-norm < 300 {
		return ObjLine{}, false
	}
	return ObjLine{Tone: "warn", Text: fmt.Sprintf("Its own load grew: %s IOPS, reads + writes (%s reads, %s writes), %s its normal %s. Every volume of pool %s shares its disks and SDSs, so they wait behind it",
		humanNum(now), humanNum(*r.Now), humanNum(*w.Now), ratioText(now/norm), humanNum(norm), pool)}, true
}
