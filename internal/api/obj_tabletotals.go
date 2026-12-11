package api

// Totals rows and "share vs whole" for object-page tables (WP7 of the
// 2026-12-11 UX audit). Every member table carries a totals row computed
// over ALL its rows, not only the ones sent (Rows may hold the top N), so
// an admin can check a tile against its members. A number that is not this
// object's share (a VM's whole IOPS on a storage group's table) is either
// labelled as such and left out of the total, or split per object.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// objColAgg is how the totals row folds a column: its Agg, else by unit.
// Loads and sizes add up; latency and percent show the worst row; counts
// are left out unless the table says they are disjoint (a host seen by two
// devices would count twice), and ratios never add up.
func objColAgg(c ObjCol) string {
	if c.Agg != "" {
		return c.Agg
	}
	switch c.Unit {
	case "iops", "MB/s", "bytes", "B/s", "GB", "/s":
		return "sum"
	case "ms", "us", "%":
		return "max"
	}
	return "none"
}

// objTotals sets tb.Totals over tb.Rows: call it before cutting Rows to the
// top N. A column no row has a number for stays empty; the first text
// column says what the row is. It leaves Totals nil when no column adds up.
func objTotals(tb *ObjTable) {
	if len(tb.Rows) < 2 || len(tb.Cols) == 0 { // one row is its own total
		return
	}
	out := make([]ObjCell, len(tb.Cols))
	any := false
	for i, c := range tb.Cols {
		agg := objColAgg(c)
		if agg == "none" || c.Unit == "" {
			continue
		}
		var v float64
		seen := false
		for _, r := range tb.Rows {
			if i >= len(r.Cells) || r.Cells[i].Num == nil {
				continue
			}
			x := *r.Cells[i].Num
			switch {
			case !seen:
				v = x
			case agg == "sum":
				v += x
			case x > v:
				v = x
			}
			seen = true
		}
		if !seen {
			continue
		}
		out[i] = ObjCell{Num: fp(v)}
		if agg == "max" {
			out[i].Hint = "The highest row, not a sum"
		} else {
			out[i].Hint = fmt.Sprintf("Sum of all %d rows", len(tb.Rows))
		}
		tb.Cols[i].Agg = agg // the UI marks a max as one
		any = true
	}
	if !any {
		return
	}
	for i, c := range tb.Cols {
		if c.Unit == "" && out[i].Num == nil {
			out[i].Text = "Total"
			if len(tb.Rows) > 1 {
				out[i].Text = fmt.Sprintf("Total, all %s", humanCount(len(tb.Rows)))
			}
			break
		}
	}
	tb.Totals = out
}

// humanCount is n with thousands commas.
func humanCount(n int) string {
	s := fmt.Sprint(n)
	if n < 1000 {
		return s
	}
	var b strings.Builder
	pre := len(s) % 3
	if pre > 0 {
		b.WriteString(s[:pre])
	}
	for i := pre; i < len(s); i += 3 {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

// objFinishTotals adds a totals row to every table of a page that holds all
// its rows and has none yet. A table cut to its top N sets its own Totals
// (over every row) before the cut; one that does not gets none, rather than
// a total of the shown rows only.
func objFinishTotals(p *ObjPage) {
	if p == nil {
		return
	}
	for i := range p.Tables {
		tb := &p.Tables[i]
		if tb.Totals != nil || len(tb.Rows) < 2 || len(tb.Rows) != tb.Total {
			continue
		}
		objTotals(tb)
	}
}

// objVMDevShare is, per VM (vc/name) using any of the devices, the part of
// its devices that are among them (k of n): the share of its I/O this object
// can carry when SANset has each VM's whole load only (Aria and vCenter give
// no per-disk numbers).
func objVMDevShare(ctx context.Context, t *topology.Snapshot, naas []string) map[string]float64 {
	out := map[string]float64{}
	if len(naas) == 0 || !t.HasTable(ctx, "vm_rdms") {
		return out
	}
	js, _ := json.Marshal(naas)
	rows, err := t.Rows(ctx, `WITH s(naa) AS (SELECT value FROM json_each(?1)),
 hit(vm_id) AS (SELECT vd.vm_id FROM ds_devices dd JOIN vm_datastores vd ON vd.ds_id = dd.ds_id WHERE dd.naa IN (SELECT naa FROM s)
   UNION SELECT r.vm_id FROM luns l JOIN vm_rdms r ON r.lun_id = l.id WHERE l.naa IN (SELECT naa FROM s)),
 d(vm_id, naa) AS (SELECT vd.vm_id, dd.naa FROM hit JOIN vm_datastores vd ON vd.vm_id = hit.vm_id JOIN ds_devices dd ON dd.ds_id = vd.ds_id
   UNION SELECT r.vm_id, l.naa FROM hit JOIN vm_rdms r ON r.vm_id = hit.vm_id JOIN luns l ON l.id = r.lun_id)
SELECT c.name AS vc, v.name AS vm, count(*) AS n, sum(d.naa IN (SELECT naa FROM s)) AS k
 FROM d JOIN vms v ON v.id = d.vm_id JOIN vcenters c ON c.id = v.vc_id GROUP BY d.vm_id`, string(js))
	if err != nil {
		return out
	}
	for _, r := range rows {
		if n := rowFloat(r, "n"); n > 0 {
			out[rowStr(r, "vc")+"/"+rowStr(r, "vm")] = rowFloat(r, "k") / n
		}
	}
	return out
}

// objTopVMsOn is objTopVMs for an object whose devices (naas) and IOPS now
// (objIOPS, when have) are known: it adds each VM's estimated IOPS on this
// object, ranks by it, and keeps the column within the object's own IOPS,
// so the busiest VM of a storage group never reads more than the group.
// The estimate splits a VM's whole IOPS over its devices (Aria gives no
// per-disk numbers), then scales the column down to the object's IOPS when
// the split still adds up to more.
func (s *Server) objTopVMsOn(ctx context.Context, t *topology.Snapshot, vms []objVM, naas []string, objIOPS float64, have bool, note string) ObjTable {
	tb := s.objVMTable(ctx, vms, note)
	share := objVMDevShare(ctx, t, naas)
	iops := objColIdx(tb.Cols, "iops")
	est := make([]float64, len(tb.Rows))
	ok := make([]bool, len(tb.Rows))
	var sum float64
	for i, r := range tb.Rows {
		if iops < 0 || r.Cells[iops].Num == nil {
			continue
		}
		f := share[vms[i].VC+"/"+vms[i].Name] // objVMTable keeps the order of vms
		est[i], ok[i] = *r.Cells[iops].Num*f, true
		sum += est[i]
	}
	scale := 1.0
	if have && sum > objIOPS && sum > 0 {
		scale = objIOPS / sum
	}
	col := ObjCol{Key: "share", Label: "IOPS on it (est.)", Unit: "iops", Agg: "sum",
		Title: "The VM's IOPS split over its devices by how many are on this object" + map[bool]string{true: ", scaled so the column adds up to no more than the object's own IOPS", false: ""}[have] + ". Aria gives each VM's whole load, not per disk."}
	cols := append([]ObjCol{}, tb.Cols[:3]...)
	cols = append(cols, col)
	tb.Cols = append(cols, tb.Cols[3:]...)
	for i := range tb.Rows {
		c := ObjCell{}
		if ok[i] {
			c = cNum(est[i] * scale)
		}
		cells := append([]ObjCell{}, tb.Rows[i].Cells[:3]...)
		cells = append(cells, c)
		tb.Rows[i].Cells = append(cells, tb.Rows[i].Cells[3:]...)
	}
	tb.Note = orStr(note, "IOPS on it is an estimate: each VM's whole load (Aria or vCenter, 15-minute average) split over its devices. VM IOPS and MB/s are the VM's whole load, all its disks, so they do not add up to this object's.")
	objTotals(&tb)
	tb.Rows = objTop(tb.Rows, 3, 200)
	return tb
}

// objColIdx is the index of the column with this key, or -1.
func objColIdx(cols []ObjCol, key string) int {
	for i, c := range cols {
		if c.Key == key {
			return i
		}
	}
	return -1
}

// objWholeNotShare marks columns of a table that hold each row's whole
// number where the page is about a part of it (a storage group's IOPS on a
// port's page): the label says so and the totals row leaves them out, as
// they would add up to more than the page's object carries.
func objWholeNotShare(tb *ObjTable, what string, keys ...string) {
	for _, k := range keys {
		i := objColIdx(tb.Cols, k)
		if i < 0 {
			continue
		}
		tb.Cols[i].Agg = "none"
		tb.Cols[i].Label += " (" + what + ")"
		if tb.Totals != nil && i < len(tb.Totals) {
			tb.Totals[i] = ObjCell{}
		}
	}
}

// portShareNote explains the masking view and initiator group tiles "MB/s of
// its storage groups" beside "MB/s on those ports": the ports are shared by
// other port groups, so the page's own groups are a share of the ports'
// traffic. It names how many other port groups share them and that share.
func portShareNote(ctx context.Context, t *topology.Snapshot, a string, pgs []string, ms []ObjMetric) {
	var own, ports *ObjMetric
	for i := range ms {
		switch ms[i].Key {
		case "mbs":
			own = &ms[i]
		case "pmbs":
			ports = &ms[i]
		}
	}
	if ports == nil || len(pgs) == 0 {
		return
	}
	ph, args := sqlIn(pgs)
	rows, _ := t.Rows(ctx, `SELECT count(DISTINCT p2.pg) AS n FROM pmax_pg_ports p JOIN pmax_pg_ports p2 ON p2.array = p.array AND p2.port = p.port
 WHERE p.array = ? AND p.pg IN (`+ph+`) AND p2.pg NOT IN (`+ph+`)`, append(append([]any{a}, args...), args...)...)
	others := 0
	if len(rows) > 0 {
		others = int(rowInt(rows[0], "n"))
	}
	note := "every group served on them, not only this one's"
	if others > 0 {
		note = fmt.Sprintf("the ports are shared with %d other port group%s", others, map[bool]string{true: "s", false: ""}[others != 1])
	}
	if own != nil && own.Now != nil && ports.Now != nil && *ports.Now > 0 {
		note += fmt.Sprintf("; its own storage groups are %s of their traffic", ratioPct(min(1, *own.Now / *ports.Now)))
	}
	ports.Note = note
}

// loadPortTotals is the front-end table's totals row: MB/s and IOPS of the
// ports only (a director's are its ports' sum, a NetApp FC port's are its
// LIFs'), the worst busy and peak of any row.
func loadPortTotals(pt *ObjTable, ports []*loadPort) {
	if len(ports) < 2 || len(pt.Rows) != len(ports) {
		return
	}
	var keep []ObjRow
	n := 0
	for i, lp := range ports {
		if lp.kind == "PowerMax FE port" || lp.kind == "NetApp FC port" {
			keep = append(keep, pt.Rows[i])
			n++
		}
	}
	all := pt.Rows
	pt.Rows = keep
	objTotals(pt)
	pt.Rows = all
	if pt.Totals == nil {
		return
	}
	// busy and peak: the worst of every row, directors and NetApp FC ports included.
	for _, k := range []string{"busy", "peak"} {
		if i := objColIdx(pt.Cols, k); i >= 0 {
			var m *float64
			for _, r := range all {
				if c := r.Cells[i].Num; c != nil && (m == nil || *c > *m) {
					m = fp(*c)
				}
			}
			pt.Totals[i] = ObjCell{Num: m, Hint: "The highest row, not a sum"}
		}
	}
	for i, c := range pt.Cols {
		if c.Unit == "" && pt.Totals[i].Text != "" {
			pt.Totals[i].Text = fmt.Sprintf("Total, %s ports", humanCount(n))
			pt.Totals[i].Hint = "MB/s and IOPS add the ports only: a director's are its ports' sum"
		}
	}
}
