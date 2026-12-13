package api

import (
	"context"
	"net/url"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// "vs normal" cells and change-first ordering for object tables (PowerMax
// devices, storage groups): a device whose MB/s jumped shows on top even
// when its IOPS are ordinary.

const (
	devRiseIOPS = 200.0 // a change counts from this many IOPS over the normal
	devRiseMBs  = 20.0  // or this many MB/s
)

// devXCell is now / normal for key k, toned from 2x (and minAbs over the
// normal); empty when either is missing.
func devXCell(now, norm map[string]float64, k string, minAbs float64) ObjCell {
	n, ok1 := now[k]
	d, ok2 := norm[k]
	if !ok1 || !ok2 || d <= 0 {
		return ObjCell{}
	}
	c := cNum(n / d)
	if n-d >= minAbs {
		switch {
		case n/d >= 4:
			c.Tone = "crit"
		case n/d >= 2:
			c.Tone = "warn"
		}
	}
	return c
}

// byChange moves the rows with a toned change cell (in any of cols) to the
// top, largest change first; the rest keep their order.
func byChange(rows []ObjRow, cols ...int) []ObjRow {
	rank := func(r ObjRow) float64 {
		best := 0.0
		for _, i := range cols {
			if i < len(r.Cells) && r.Cells[i].Tone != "" && r.Cells[i].Num != nil && *r.Cells[i].Num > best {
				best = *r.Cells[i].Num
			}
		}
		return best
	}
	sort.SliceStable(rows, func(i, j int) bool { return rank(rows[i]) > rank(rows[j]) })
	return rows
}

func hasKey(m map[string]float64, k string) bool {
	_, ok := m[k]
	return ok
}

// pmaxDirShare adds "IOPS on this director (est.)" to a director page's
// groups table and sorts by it: each group's IOPS times the share of its
// port groups' ports that sit on this director (ESXi Round Robin spreads a
// device's I/O evenly over its paths). Unisphere has no per-group,
// per-director number; this names who fills the director.
func pmaxDirShare(ctx context.Context, t *topology.Snapshot, a, dir string, tb *ObjTable) {
	io := objColIdx(tb.Cols, "io")
	if io < 0 || len(tb.Rows) == 0 {
		return
	}
	rows, err := t.Rows(ctx, `SELECT DISTINCT v.sg AS sg, p.port AS port FROM pmax_mviews v JOIN pmax_pg_ports p ON p.array = v.array AND p.pg = v.pg WHERE v.array = ?`, a)
	if err != nil {
		return
	}
	all, on := map[string]int{}, map[string]int{}
	for _, r := range rows {
		sg, port := rowStr(r, "sg"), rowStr(r, "port")
		all[sg]++
		if pmaxDir(port) == dir {
			on[sg]++
		}
	}
	dirShareRows(tb, io, all, on)
}

// dirShareRows does the column and the sort. Pure, for tests.
func dirShareRows(tb *ObjTable, io int, all, on map[string]int) {
	tb.Cols = append(tb.Cols, ObjCol{Key: "ondir", Label: "IOPS on this director (est.)", Unit: "iops", Agg: "sum",
		Title: "The group's IOPS times the share of its ports on this director: Round Robin spreads I/O evenly over the paths"})
	for i := range tb.Rows {
		r := &tb.Rows[i]
		c := ObjCell{}
		sg := r.Cells[0].Text
		if n := all[sg]; n > 0 && io < len(r.Cells) && r.Cells[io].Num != nil {
			c = cNum(*r.Cells[io].Num * float64(on[sg]) / float64(n))
		}
		r.Cells = append(r.Cells, c)
	}
	k := len(tb.Cols) - 1
	tb.Rows = objTop(tb.Rows, k, 0)
	if tb.Totals != nil {
		var sum float64
		for _, r := range tb.Rows {
			if r.Cells[k].Num != nil {
				sum += *r.Cells[k].Num
			}
		}
		tb.Totals = append(tb.Totals, ObjCell{Num: fp(sum)})
	}
}

// portTopTalkers is the array port page's "Who drives the load": the VMs on
// the devices of the groups masked through the port, on every host, ranked
// by their highest IOPS of the last hour (Aria's worst 20 s where it sends
// peaks, else the highest 5-minute average), with the 15-minute average next
// to it. Bursts that fill the port's queue show by their peak, not their mean.
func (s *Server) portTopTalkers(ctx context.Context, t *topology.Snapshot, a string, groups map[string]bool) (ObjTable, bool) {
	if s.Metrics == nil || len(groups) == 0 {
		return ObjTable{}, false
	}
	ph, args := sqlIn(keysOf(groups))
	rows, err := t.Rows(ctx, `SELECT DISTINCT lower(v.naa) AS naa FROM pmax_vol_sgs g JOIN pmax_volumes v ON v.id = g.volume
 WHERE v.array = ? AND g.sg IN (`+ph+`) AND v.naa IS NOT NULL AND v.naa != ''`, append([]any{a}, args...)...)
	if err != nil || len(rows) == 0 {
		return ObjTable{}, false
	}
	naas := make([]string, 0, len(rows))
	for _, r := range rows {
		naas = append(naas, rowStr(r, "naa"))
	}
	if len(naas) > 3000 {
		naas = naas[:3000]
	}
	vms, err := vmsOnDevices(ctx, t, naas)
	if err != nil || len(vms) == 0 {
		return ObjTable{}, false
	}
	var vcs, names []string
	host := map[string]string{}
	for _, v := range vms {
		vcs, names = append(vcs, v.VC), append(names, v.Name)
		host[v.VC+"/"+v.Name] = v.Host
	}
	if len(names) > 2000 { // the regex stays bounded; a port this shared is read for its first 2,000 VMs
		vcs, names = vcs[:2000], names[:2000]
	}
	sel := "{vc=~" + metricRE(uniq(vcs)) + ",vm=~" + metricRE(uniq(names)) + "}"
	key := func(l map[string]string) string { return l["vc"] + "/" + l["vm"] }
	// Read plus write, each side once per VM (max over its series: two Aria
	// sources may report the same vCenter), added here.
	rw := func(fn, rm, wm, win string) map[string]float64 {
		var r, w map[string]float64
		parallel(
			func() { r, _ = s.instant(ctx, "max by (vc, vm) ("+fn+"("+rm+sel+"["+win+"]))", key) },
			func() { w, _ = s.instant(ctx, "max by (vc, vm) ("+fn+"("+wm+sel+"["+win+"]))", key) },
		)
		if len(r)+len(w) == 0 {
			return nil
		}
		out := map[string]float64{}
		for k, v := range r {
			out[k] += v
		}
		for k, v := range w {
			out[k] += v
		}
		return out
	}
	var avg, pk, pk5 map[string]float64
	parallel(
		func() { avg = rw("avg_over_time", "sanset_vm_read_iops", "sanset_vm_write_iops", "15m") },
		func() { pk = rw("max_over_time", "sanset_vm_read_iops_peak", "sanset_vm_write_iops_peak", "1h") },
		func() { pk5 = rw("max_over_time", "sanset_vm_read_iops", "sanset_vm_write_iops", "1h") },
	)
	return topTalkersTable(avg, pk, pk5, host), true
}

// topTalkersTable ranks VMs by peak IOPS (pk, else pk5), the first 15. Pure, for tests.
func topTalkersTable(avg, pk, pk5 map[string]float64, host map[string]string) ObjTable {
	type row struct {
		vm         string
		peak, mean float64
		kind       string
	}
	var rs []row
	for k, v := range pk5 {
		r := row{vm: k, peak: v, mean: avg[k], kind: "highest 5-minute average"}
		if p, ok := pk[k]; ok && p >= v {
			r.peak, r.kind = p, "worst 20 s (Aria)"
		}
		rs = append(rs, r)
	}
	sort.Slice(rs, func(i, j int) bool {
		if rs[i].peak != rs[j].peak {
			return rs[i].peak > rs[j].peak
		}
		return rs[i].vm < rs[j].vm
	})
	tb := ObjTable{Key: "talkers", Title: "Who drives the load through it, by peak", Open: true, Total: len(rs),
		Note: "VMs on the devices masked through this port, on every host, ranked by their highest IOPS of the last hour. A burst fills the port's queue (QUEUE FULL) even when the average looks calm.",
		Cols: []ObjCol{{Key: "vm", Label: "VM"}, {Key: "host", Label: "Host"}, {Key: "peak", Label: "IOPS peak, 1 h", Unit: "iops"}, {Key: "avg", Label: "IOPS, 15 min", Unit: "iops"},
			{Key: "x", Label: "Peak / average", Unit: "x", Agg: "max"}, {Key: "kind", Label: "Peak is"}}}
	for i, r := range rs {
		if i >= 15 {
			break
		}
		vc, vm, _ := strings.Cut(r.vm, "/")
		h := host[r.vm]
		x := ObjCell{}
		if r.mean > 0 {
			x = cNum(r.peak / r.mean)
			if r.peak/r.mean >= 5 && r.peak >= 1000 {
				x.Tone = "warn"
			}
		}
		hc := cText(h)
		if h != "" {
			hc = cLink(h, "/hosts/"+url.PathEscape(vc)+"/"+url.PathEscape(h))
		}
		tb.Rows = append(tb.Rows, ObjRow{Cells: []ObjCell{cLink(vm, vmHref(vc, vm)), hc, cNum(r.peak), cNum(r.mean), x, cText(r.kind)}})
	}
	return tb
}

// dirShareCap keeps "IOPS on this director (est.)" within the director's
// own IOPS (dirIO, its t_ios now): Round Robin's even split is a guess, and
// a director can never carry more than it reports, so when the estimates
// add up to more they are scaled down to it (a group's whole IOPS stays in
// its own column). Pure, for tests.
func dirShareCap(tb *ObjTable, dirIO float64) {
	k := objColIdx(tb.Cols, "ondir")
	if k < 0 || dirIO <= 0 {
		return
	}
	var sum float64
	for _, r := range tb.Rows {
		if k < len(r.Cells) && r.Cells[k].Num != nil {
			sum += *r.Cells[k].Num
		}
	}
	if sum <= dirIO {
		return
	}
	f := dirIO / sum
	for i := range tb.Rows {
		if c := &tb.Rows[i].Cells[k]; c.Num != nil {
			*c = cNum(*c.Num * f)
		}
	}
	if tb.Totals != nil && k < len(tb.Totals) {
		tb.Totals[k] = ObjCell{Num: fp(dirIO)}
	}
	tb.Cols[k].Title += ", scaled down so the column adds up to no more than the director's own IOPS"
}
