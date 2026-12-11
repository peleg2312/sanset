package api

// PowerMax initiator group (pmax-ig) and masking view (pmax-mview) pages:
// which hosts reach which storage groups over which front-end ports. A host
// reaches a device only over the ports of its masking view's port group that
// it is also zoned to; the "zoned to" column says how many that is per HBA.

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

func init() {
	regObj("pmax-ig", dellObj(objPmaxIG))
	regObj("pmax-mview", dellObj(objPmaxMView))
}

// pgWWPNs are the WWPNs of the ports of port groups pgs on array a.
func pgWWPNs(ctx context.Context, t *topology.Snapshot, a string, pgs []string) []string {
	if len(pgs) == 0 {
		return nil
	}
	ph, args := sqlIn(pgs)
	rows, _ := t.Rows(ctx, `SELECT DISTINCT COALESCE(p.wwpn, pp.wwpn) AS wwpn FROM pmax_pg_ports p LEFT JOIN pmax_ports pp ON pp.array = p.array AND pp.port = p.port
 WHERE p.array = ? AND p.pg IN (`+ph+`) AND COALESCE(p.wwpn, pp.wwpn) IS NOT NULL`, append([]any{a}, args...)...)
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, strings.ToLower(rowStr(r, "wwpn")))
	}
	return out
}

// zonedCount is, per initiator, how many of the targets it shares a zone with.
func zonedCount(ctx context.Context, t *topology.Snapshot, inits, targets []string) map[string]int {
	out := map[string]int{}
	if len(inits) == 0 || len(targets) == 0 {
		return out
	}
	ph1, a1 := sqlIn(inits)
	ph2, a2 := sqlIn(targets)
	rows, _ := t.Rows(ctx, `SELECT m1.wwpn AS i, count(DISTINCT m2.wwpn) AS n FROM zone_members m1 JOIN zone_members m2 ON m2.zone_id = m1.zone_id
 WHERE m1.wwpn IN (`+ph1+`) AND m2.wwpn IN (`+ph2+`) GROUP BY m1.wwpn`, append(a1, a2...)...)
	for _, r := range rows {
		out[rowStr(r, "i")] = int(rowInt(r, "n"))
	}
	return out
}

// addZonedCol appends a "zoned to its ports" column to an initiators table and
// returns how many initiators have no or one path.
func addZonedCol(tb *ObjTable, z map[string]int, nports int) (none, one int) {
	tb.Cols = append(tb.Cols, ObjCol{Key: "zoned", Label: "Port group ports zoned to it", Unit: "count", Title: fmt.Sprintf("Of the %d ports of the port group", nports)})
	for i := range tb.Rows {
		w := tb.Rows[i].Cells[0].Text
		n := z[w]
		c := cNum(float64(n))
		switch {
		case n == 0:
			c.Tone, c.Hint = "crit", "No path: zoned to none of the port group's ports"
			tb.Rows[i].Tone = "crit"
			none++
		case n == 1:
			c.Tone, c.Hint = "warn", "One path only"
			one++
		}
		tb.Rows[i].Cells = append(tb.Rows[i].Cells, c)
	}
	return
}

func igWWPNs(ctx context.Context, t *topology.Snapshot, a, ig string) []string {
	rows, _ := t.Rows(ctx, `SELECT wwpn FROM pmax_ig_wwpns WHERE array = ? AND ig = ? ORDER BY wwpn`, a, ig)
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, strings.ToLower(rowStr(r, "wwpn")))
	}
	return out
}

func mviewsTable(a string, views []map[string]any) ObjTable {
	mt := ObjTable{Key: "masking", Title: "Masking views", Total: len(views), Open: true,
		Cols: []ObjCol{{Key: "mv", Label: "Masking view"}, {Key: "sg", Label: "Storage group"}, {Key: "pg", Label: "Port group"}, {Key: "ig", Label: "Initiator group"}}}
	for _, v := range views {
		mt.Rows = append(mt.Rows, ObjRow{Cells: []ObjCell{cLink(rowStr(v, "name"), pmaxMViewHref(a, rowStr(v, "name"))),
			cLink(rowStr(v, "sg"), objHref("pmax-sg", "array", a, "sg", rowStr(v, "sg"))), cText(rowStr(v, "pg")), cLink(rowStr(v, "ig"), pmaxIGHref(a, rowStr(v, "ig")))}})
	}
	return mt
}

// pathProblems words the zoning check of a masking view or initiator group.
func pathProblems(p *ObjPage, none, one, total int) {
	if none > 0 {
		p.Problems = append(p.Problems, ObjLine{Tone: "crit", Text: fmt.Sprintf("%d of %d initiators are zoned to none of the port group's ports: those HBAs have no path to its devices.", none, total)})
	}
	if one > 0 {
		p.Problems = append(p.Problems, ObjLine{Tone: "warn", Text: fmt.Sprintf("%d of %d initiators reach one port group port only: one failure away from losing that path.", one, total)})
	}
}

func objPmaxIG(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	a, ig := q.Get("array"), q.Get("ig")
	if a == "" || ig == "" {
		return nil, objBad("array and ig are needed")
	}
	if !t.HasTable(ctx, "pmax_ig_wwpns") {
		return nil, errObjNotFound
	}
	wwpns := igWWPNs(ctx, t, a, ig)
	views, _ := t.Rows(ctx, `SELECT name, sg, pg, ig FROM pmax_mviews WHERE array = ? AND ig = ? ORDER BY name`, a, ig)
	if len(wwpns) == 0 && len(views) == 0 {
		return nil, errObjNotFound
	}
	p := &ObjPage{Kind: "pmax-ig", KindLabel: "PowerMax initiator group", Name: ig, Sub: "Host or host group on " + arrayName(a)}
	p.Up = s.pmaxUp(ctx, a)
	sgs, pgs := map[string]bool{}, map[string]bool{}
	for _, v := range views {
		sgs[rowStr(v, "sg")], pgs[rowStr(v, "pg")] = true, true
	}
	infos := objInitiators(ctx, t, wwpns)
	hosts := map[string]bool{}
	for _, x := range infos {
		if x.Host != "" {
			hosts[x.VC+"/"+x.Host] = true
		}
	}
	p.Facts = []ObjFact{{Label: "Initiators", Value: strconv.Itoa(len(wwpns))}, {Label: "ESXi hosts", Value: strconv.Itoa(len(hosts))},
		{Label: "Masking views", Value: strconv.Itoa(len(views))}, {Label: "Storage groups", Value: strconv.Itoa(len(sgs))}}
	it, notIn := initiatorsTable("inits", "Its initiators", infos)
	targets := pgWWPNs(ctx, t, a, keysOf(pgs))
	none, one := addZonedCol(&it, zonedCount(ctx, t, wwpns, targets), len(targets))
	it.Note = "Zoned to: how many front-end ports of its masking views' port groups each HBA shares a zone with (its paths)."
	if notIn > 0 {
		p.Problems = append(p.Problems, ObjLine{Tone: "warn", Text: fmt.Sprintf("%d of its %d initiators are not logged in to any polled switch.", notIn, len(wwpns))})
	}
	if len(views) > 0 {
		pathProblems(p, none, one, len(wwpns))
	} else {
		p.Problems = append(p.Problems, ObjLine{Tone: "info", Text: "No masking view uses it: its hosts see no device through it."})
	}
	p.Metrics = s.objMetrics(ctx, append(igSpecs(a, keysOf(sgs)), portSpecs(a, pgPortIDs(ctx, t, a, keysOf(pgs)), "Busiest port it is served on")...), rng)
	portShareNote(ctx, t, a, keysOf(pgs), p.Metrics)
	p.Tables = append(p.Tables, mviewsTable(a, views))
	if len(sgs) > 0 {
		gt := s.pmaxGroupsTable(ctx, t, a, sgs, "Storage groups its hosts see, busiest first")
		p.Tables = append(p.Tables, gt)
	}
	p.Tables = append(p.Tables, it)
	if len(pgs) > 0 {
		p.Tables = append(p.Tables, s.pmaxPortsTable(ctx, t, a, keysOf(pgs), "Front-end ports it is served on"))
	}
	p.Actions = []ObjLink{{Name: "Array front end", Href: arrayTabHref(a, "frontend")}}
	sort.SliceStable(p.Problems, func(i, j int) bool { return toneRank(p.Problems[i].Tone) < toneRank(p.Problems[j].Tone) })
	p.Verdict = pmaxConnVerdict(p, fmt.Sprintf("%s looks normal: every initiator is logged in and has at least two paths.", ig))
	return p, nil
}

// igSpecs are the summed numbers of storage groups (IOPS, MB/s, worst write response).
func igSpecs(a string, sgs []string) []metricSpec {
	if len(sgs) == 0 {
		return nil
	}
	sel := "{array=" + promQ(a) + ",id=~" + metricRE(sgs) + "}"
	th := lim()
	return []metricSpec{
		{Key: "io", Label: "IOPS of its storage groups", Unit: "iops", Group: "iops", Q: "sum(sanset_powermax_storage_group_host_ios" + sel + ")"},
		{Key: "mbs", Label: "MB/s of its storage groups", Unit: "MB/s", Group: "Traffic", Q: "sum(sanset_powermax_storage_group_host_mbs" + sel + ")"},
		{Key: "wrt", Label: "Worst write response", Unit: "ms", Group: "latency", Q: "max(sanset_powermax_storage_group_write_response_time" + sel + ")", Warn: th.SlowMs, Bad: 4 * th.SlowMs},
	}
}

// pgPortIDs are the port ids ("FA-1D:4") of port groups pgs on array a.
func pgPortIDs(ctx context.Context, t *topology.Snapshot, a string, pgs []string) []string {
	if len(pgs) == 0 {
		return nil
	}
	ph, args := sqlIn(pgs)
	rows, _ := t.Rows(ctx, `SELECT DISTINCT port FROM pmax_pg_ports WHERE array = ? AND pg IN (`+ph+`) ORDER BY port`, append([]any{a}, args...)...)
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, rowStr(r, "port"))
	}
	return out
}

// portSpecs are the busiest port of a set and their MB/s.
func portSpecs(a string, ports []string, label string) []metricSpec {
	if len(ports) == 0 {
		return nil
	}
	sel := "{array=" + promQ(a) + ",id=~" + metricRE(ports) + "}"
	th := lim()
	return []metricSpec{
		{Key: "pbusy", Label: label, Unit: "%", Group: "Ports", Q: "max(sanset_powermax_fe_port_percent_busy" + sel + ")", Max: true, Warn: th.FEBusyWarn, Bad: th.FEBusyBad},
		{Key: "pmbs", Label: "MB/s on those ports", Unit: "MB/s", Group: "Port traffic", Q: "sum(sanset_powermax_fe_port_host_mbs" + sel + ")", Note: "every group served on them, not only this one"},
	}
}

// pmaxConnVerdict is the problems in words, or normal.
func pmaxConnVerdict(p *ObjPage, normal string) ObjVerdict {
	v := naVerdict(p, normal)
	if v.Tone == "unknown" {
		v.Tone, v.Title = "ok", normal
	}
	return v
}

func objPmaxMView(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	a, name := q.Get("array"), q.Get("name")
	if a == "" || name == "" {
		return nil, objBad("array and name are needed")
	}
	if !t.HasTable(ctx, "pmax_mviews") {
		return nil, errObjNotFound
	}
	vr, err := t.Rows(ctx, `SELECT name, sg, pg, ig FROM pmax_mviews WHERE array = ? AND name = ?`, a, name)
	if err != nil {
		return nil, err
	}
	if len(vr) == 0 {
		return nil, errObjNotFound
	}
	sg, pg, ig := rowStr(vr[0], "sg"), rowStr(vr[0], "pg"), rowStr(vr[0], "ig")
	p := &ObjPage{Kind: "pmax-mview", KindLabel: "PowerMax masking view", Name: name,
		Sub: fmt.Sprintf("Storage group %s to initiator group %s over port group %s, on %s", sg, orStr(ig, "?"), pg, arrayName(a))}
	p.Up = append(s.pmaxUp(ctx, a), ObjLink{Kind: "Storage group", Name: sg, Href: objHref("pmax-sg", "array", a, "sg", sg)})
	p.Facts = []ObjFact{{Label: "Storage group", Value: sg, Href: objHref("pmax-sg", "array", a, "sg", sg)}, {Label: "Port group", Value: pg}}
	if ig != "" {
		p.Facts = append(p.Facts, ObjFact{Label: "Initiator group", Value: ig, Href: pmaxIGHref(a, ig)})
	}
	// Devices: those of the group, and of its children when it is a parent.
	dr, _ := t.Rows(ctx, `SELECT count(DISTINCT v.id) AS n, COALESCE(sum(v.size_bytes),0) AS size FROM pmax_vol_sgs g JOIN pmax_volumes v ON v.id = g.volume WHERE v.array = ? AND g.sg = ?`, a, sg)
	if len(dr) > 0 {
		p.Facts = append(p.Facts, ObjFact{Label: "Devices", Value: rowStr(dr[0], "n")}, ObjFact{Label: "Size", Value: objBytes(rowFloat(dr[0], "size"))})
	}
	p.Metrics = s.objMetrics(ctx, append(igSpecs(a, []string{sg}), portSpecs(a, pgPortIDs(ctx, t, a, []string{pg}), "Busiest port of "+pg)...), rng)
	portShareNote(ctx, t, a, []string{pg}, p.Metrics)
	pt := s.pmaxPortsTable(ctx, t, a, []string{pg}, "Port group "+pg)
	pt.Open = true
	targets := pgWWPNs(ctx, t, a, []string{pg})
	p.Facts = append(p.Facts, ObjFact{Label: "Ports", Value: strconv.Itoa(len(pt.Rows))})
	var it ObjTable
	if ig != "" {
		wwpns := igWWPNs(ctx, t, a, ig)
		infos := objInitiators(ctx, t, wwpns)
		var notIn int
		it, notIn = initiatorsTable("inits", "Initiator group "+ig, infos)
		none, one := addZonedCol(&it, zonedCount(ctx, t, wwpns, targets), len(targets))
		it.Note = "Zoned to: how many of the port group's ports each HBA shares a zone with. Those are its paths to the group's devices."
		if notIn > 0 {
			p.Problems = append(p.Problems, ObjLine{Tone: "warn", Text: fmt.Sprintf("%d of its %d initiators are not logged in to any polled switch.", notIn, len(wwpns))})
		}
		pathProblems(p, none, one, len(wwpns))
	}
	// Ports of the group not logged in.
	for _, r := range pt.Rows {
		if len(r.Cells) > 4 && r.Cells[4].Text == "" {
			p.Problems = append(p.Problems, ObjLine{Tone: "warn", Text: fmt.Sprintf("Port %s of port group %s is not logged in to any polled switch.", r.Cells[0].Text, pg), Href: r.Cells[0].Href, LinkText: "Open the port"})
		}
	}
	gt := s.pmaxGroupsTable(ctx, t, a, map[string]bool{sg: true}, "Storage group")
	p.Tables = append(p.Tables, pt)
	if len(it.Cols) > 0 {
		p.Tables = append(p.Tables, it)
	}
	p.Tables = append(p.Tables, gt)
	// Other views of the same group (other hosts that see it).
	others, _ := t.Rows(ctx, `SELECT name, sg, pg, ig FROM pmax_mviews WHERE array = ? AND sg = ? AND name <> ? ORDER BY name`, a, sg, name)
	if len(others) > 0 {
		ot := mviewsTable(a, others)
		ot.Key, ot.Title, ot.Open = "others", "Other masking views of "+sg, false
		p.Tables = append(p.Tables, ot)
	}
	p.Actions = []ObjLink{{Name: "Its storage group", Href: objHref("pmax-sg", "array", a, "sg", sg)}, {Name: "Array front end", Href: arrayTabHref(a, "frontend")}}
	sort.SliceStable(p.Problems, func(i, j int) bool { return toneRank(p.Problems[i].Tone) < toneRank(p.Problems[j].Tone) })
	p.Verdict = pmaxConnVerdict(p, fmt.Sprintf("%s looks normal: its ports are logged in and every initiator has at least two paths.", name))
	return p, nil
}
