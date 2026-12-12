package api

// VAST object pages: cluster, view, block volume (docs/objects.md, docs/vast.md).

import (
	"context"
	"fmt"
	"net/url"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

func init() {
	regObj("vast-cluster", dellObj(objVastCluster))
	regObj("vast-view", dellObj(objVastView))
	regObj("vast-volume", dellObj(objVastVolume))
}

func vastPerfSpecs(obj, sel string) []metricSpec {
	th := lim()
	m := "sanset_vast_" + obj + "_"
	return []metricSpec{
		{Key: "w", Label: "Write latency", Unit: "ms", Group: "latency", Q: "max(" + m + "write_latency_ms" + sel + ")", Warn: th.SlowMs, Bad: 4 * th.SlowMs},
		{Key: "r", Label: "Read latency", Unit: "ms", Group: "latency", Q: "max(" + m + "read_latency_ms" + sel + ")", Warn: th.SlowMs, Bad: 4 * th.SlowMs},
		{Key: "wio", Label: "Write IOPS", Unit: "iops", Group: "iops", Q: "sum(" + m + "write_iops" + sel + ")"},
		{Key: "rio", Label: "Read IOPS", Unit: "iops", Group: "iops", Q: "sum(" + m + "read_iops" + sel + ")"},
		{Key: "wmb", Label: "Write MB/s", Unit: "MB/s", Group: "mbps", Q: "sum(" + m + "write_bytes_per_second" + sel + ")", Scale: 1.0 / 1048576},
		{Key: "rmb", Label: "Read MB/s", Unit: "MB/s", Group: "mbps", Q: "sum(" + m + "read_bytes_per_second" + sel + ")", Scale: 1.0 / 1048576},
	}
}

func vastUp(cluster string) ObjLink {
	return ObjLink{Kind: "VAST", Name: cluster, Href: objHref("vast-cluster", "cluster", cluster)}
}

func objVastCluster(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	c := q.Get("cluster")
	if c == "" {
		return nil, objBad("cluster is needed")
	}
	if !t.HasTable(ctx, "vast_clusters") {
		return nil, errObjNotFound
	}
	r, _ := t.Rows(ctx, `SELECT * FROM vast_clusters WHERE name = ? LIMIT 1`, c)
	if len(r) == 0 {
		return nil, errObjNotFound
	}
	x := r[0]
	sel := "{cluster=" + promQ(c) + "}"
	p := &ObjPage{Kind: "vast-cluster", KindLabel: "VAST cluster", Name: c, Up: []ObjLink{{Kind: "Arrays", Name: "VAST " + c, Href: arrHref("vast", c)}}}
	p.Metrics = s.objMetrics(ctx, vastPerfSpecs("cluster", sel), rng)
	pb, pu := rowFloat(x, "physical_bytes"), rowFloat(x, "physical_used_bytes")
	if pb > 0 {
		tone := toneOver(pu/pb, 0.8, 0.9)
		p.Facts = append(p.Facts, ObjFact{Label: "Physical used", Value: fmt.Sprintf("%s of %s (%s)", objBytes(pu), objBytes(pb), ratioPct(pu/pb)), Tone: tone})
		if tone != "" {
			p.Problems = append(p.Problems, ObjLine{Tone: tone, Text: fmt.Sprintf("%s of the physical space used", ratioPct(pu/pb))})
		}
	}
	if lb := rowFloat(x, "logical_bytes"); lb > 0 {
		p.Facts = append(p.Facts, ObjFact{Label: "Logical used", Value: fmt.Sprintf("%s of %s", objBytes(rowFloat(x, "logical_used_bytes")), objBytes(lb))})
	}
	// The Capacity panel: the cluster's physical space is its one pool (Capacity page).
	p.Capacity = objCapacityOf(s.objCapPool("vast", c, ""))
	if d := rowFloat(x, "drr"); d > 0 {
		p.Facts = append(p.Facts, ObjFact{Label: "Data reduction", Value: fmt.Sprintf("%.1f:1", d)})
	}
	p.Facts = append(p.Facts, ObjFact{Label: "Version", Value: rowStr(x, "version")}, ObjFact{Label: "State", Value: rowStr(x, "state")},
		ObjFact{Label: "Nodes", Value: fmt.Sprintf("%d CNodes, %d DNodes", rowInt(x, "cnodes"), rowInt(x, "dnodes"))})
	if n := rowInt(x, "nodes_down"); n > 0 {
		p.Problems = append(p.Problems, ObjLine{Tone: "crit", Text: fmt.Sprintf("%d nodes down", n)})
	}
	nodes, _ := t.Rows(ctx, `SELECT kind, name, COALESCE(ip,'') AS ip, COALESCE(state,'') AS state, COALESCE(box,'') AS box, up FROM vast_nodes WHERE cluster = ? ORDER BY up, kind, name`, c)
	nt := ObjTable{Key: "nodes", Title: "Nodes", Cols: []ObjCol{{Key: "n", Label: "Node"}, {Key: "k", Label: "Kind"}, {Key: "ip", Label: "IP"}, {Key: "st", Label: "State"}, {Key: "box", Label: "Box"}}}
	for _, n := range nodes {
		st := cText(rowStr(n, "state"))
		if rowInt(n, "up") == 0 {
			st.Tone = "crit"
		}
		nt.Rows = append(nt.Rows, ObjRow{Cells: []ObjCell{cText(rowStr(n, "name")), cText(rowStr(n, "kind")), cText(rowStr(n, "ip")), st, cText(rowStr(n, "box"))}})
	}
	nt.Total = len(nt.Rows)
	vt, naas := s.vastVolumesTable(ctx, t, c, "1=1", nil)
	vt.Open = true
	views := s.vastViewsTable(ctx, t, c)
	vms, _ := vmsOnDevices(ctx, t, naas)
	vmt := s.objTopVMs(ctx, vms, "")
	vmt.Open = false
	p.Tables = append(p.Tables, vt, views, vmt, nt)
	return p, nil
}

func (s *Server) vastVolumesTable(ctx context.Context, t *topology.Snapshot, c, where string, args []any) (ObjTable, []string) {
	tb := ObjTable{Key: "volumes", Title: "Block volumes, busiest first", Cols: []ObjCol{{Key: "v", Label: "Volume"}, {Key: "view", Label: "View"},
		{Key: "io", Label: "IOPS", Unit: "iops"}, {Key: "w", Label: "Write ms", Unit: "ms"}, {Key: "size", Label: "Size", Unit: "bytes"}, {Key: "hosts", Label: "Hosts", Unit: "count"}, {Key: "lun", Label: "As seen by ESXi"}}}
	if !t.HasTable(ctx, "vast_volumes") {
		return tb, nil
	}
	rows, err := t.Rows(ctx, `SELECT v.name, COALESCE(v.view,'') AS view, v.size_bytes, v.host_count, COALESCE(l.naa,'') AS naa FROM vast_volumes v LEFT JOIN luns l ON l.id = v.lun_id
 WHERE v.cluster = ? AND `+where+` ORDER BY v.name`, append([]any{c}, args...)...)
	if err != nil {
		return tb, nil
	}
	sel := "{cluster=" + promQ(c) + "}"
	io := s.instantBy(ctx, "sum by (volume) (avg_over_time(sanset_vast_volume_read_iops"+sel+"[15m]) or avg_over_time(sanset_vast_volume_write_iops"+sel+"[15m]))", "volume")
	w := s.instantBy(ctx, "max by (volume) (avg_over_time(sanset_vast_volume_write_latency_ms"+sel+"[15m]))", "volume")
	th := lim()
	var naas []string
	for _, r := range rows {
		n := rowStr(r, "name")
		lun := ObjCell{}
		if naa := rowStr(r, "naa"); naa != "" {
			lun = cLink(naa, lunHref(naa))
			naas = append(naas, naa)
		}
		iv, iok := io[n]
		wv, wok := w[n]
		view := cText(rowStr(r, "view"))
		if view.Text != "" {
			view.Href = objHref("vast-view", "cluster", c, "view", view.Text)
		}
		tb.Rows = append(tb.Rows, ObjRow{Cells: []ObjCell{cLink(n, objHref("vast-volume", "cluster", c, "volume", n)), view, optNum(iv, iok, ""),
			optNum(wv, wok, toneOver(wv, th.SlowMs, 4*th.SlowMs)), cNum(rowFloat(r, "size_bytes")), cNum(rowFloat(r, "host_count")), lun}})
	}
	tb.Rows = objTop(tb.Rows, 2, 0)
	tb.Total = len(tb.Rows)
	return tb, naas
}

func (s *Server) vastViewsTable(ctx context.Context, t *topology.Snapshot, c string) ObjTable {
	tb := ObjTable{Key: "views", Title: "Views", Cols: []ObjCol{{Key: "p", Label: "View"}, {Key: "pr", Label: "Protocols"}, {Key: "t", Label: "Tenant"},
		{Key: "u", Label: "Used", Unit: "bytes"}, {Key: "q", Label: "Quota", Unit: "bytes"}, {Key: "io", Label: "IOPS", Unit: "iops"}}}
	rows, _ := t.Rows(ctx, `SELECT path, COALESCE(protocols,'') AS pr, COALESCE(tenant,'') AS tenant, COALESCE(quota_used_bytes, used_bytes) AS used, COALESCE(quota_hard_bytes,0) AS hard
 FROM vast_views WHERE cluster = ? ORDER BY used DESC`, c)
	sel := "{cluster=" + promQ(c) + "}"
	io := s.instantBy(ctx, "sum by (view) (avg_over_time(sanset_vast_view_read_iops"+sel+"[15m]) or avg_over_time(sanset_vast_view_write_iops"+sel+"[15m]))", "view")
	for _, r := range rows {
		pth := rowStr(r, "path")
		hard := ObjCell{}
		if h := rowFloat(r, "hard"); h > 0 {
			hard = cNum(h)
			if rowFloat(r, "used")/h >= 0.9 {
				hard.Tone = "crit"
			}
		}
		iv, iok := io[pth]
		tb.Rows = append(tb.Rows, ObjRow{Cells: []ObjCell{cLink(pth, objHref("vast-view", "cluster", c, "view", pth)), cText(rowStr(r, "pr")), cText(rowStr(r, "tenant")), cNum(rowFloat(r, "used")), hard, optNum(iv, iok, "")}})
	}
	tb.Total = len(tb.Rows)
	return tb
}

func objVastView(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	c, v := q.Get("cluster"), q.Get("view")
	if c == "" || v == "" {
		return nil, objBad("cluster and view are needed")
	}
	if !t.HasTable(ctx, "vast_views") {
		return nil, errObjNotFound
	}
	r, _ := t.Rows(ctx, `SELECT COALESCE(view_id,'') AS id, COALESCE(name,'') AS name, COALESCE(tenant,'') AS tenant, COALESCE(protocols,'') AS pr, used_bytes, quota_hard_bytes, quota_used_bytes
 FROM vast_views WHERE cluster = ? AND (path = ? OR name = ?) LIMIT 1`, c, v, v)
	sel := "{cluster=" + promQ(c) + ",view=" + promQ(v) + "}"
	p := &ObjPage{Kind: "vast-view", KindLabel: "VAST view", Name: v, Sub: "On VAST " + c, Up: []ObjLink{vastUp(c)}}
	p.Metrics = s.objMetrics(ctx, vastPerfSpecs("view", sel), rng)
	if len(r) == 0 && len(p.Metrics) == 0 {
		return nil, errObjNotFound
	}
	if len(r) > 0 {
		x := r[0]
		p.Facts = append(p.Facts, ObjFact{Label: "Protocols", Value: rowStr(x, "pr")}, ObjFact{Label: "Tenant", Value: rowStr(x, "tenant")}, ObjFact{Label: "Used", Value: objBytes(rowFloat(x, "used_bytes"))})
		if h := rowFloat(x, "quota_hard_bytes"); h > 0 {
			u := rowFloat(x, "quota_used_bytes")
			tone := toneOver(u/h, 0.8, 0.9)
			p.Facts = append(p.Facts, ObjFact{Label: "Quota", Value: fmt.Sprintf("%s of %s (%s)", objBytes(u), objBytes(h), ratioPct(u/h)), Tone: tone})
			if tone != "" {
				p.Problems = append(p.Problems, ObjLine{Tone: tone, Text: fmt.Sprintf("Quota %s full: writes stop at the hard limit", ratioPct(u/h))})
			}
		}
	}
	vt, naas := s.vastVolumesTable(ctx, t, c, "v.view = ?", []any{v})
	vt.Open = true
	vms, _ := vmsOnDevices(ctx, t, naas)
	p.Tables = append(p.Tables, vt, s.objTopVMs(ctx, vms, ""))
	if t.HasTable(ctx, "ocp_vast") {
		claims, _ := t.Rows(ctx, `SELECT p.cluster, COALESCE(p.claim, p.name) AS claim FROM ocp_vast o JOIN ocp_pvs p ON p.id = o.pv WHERE o.cluster = ? AND (o.view_path = ? OR o.root = ?) ORDER BY 1, 2`, c, v, v)
		if len(claims) > 0 {
			ct := ObjTable{Key: "claims", Title: "OpenShift claims on it", Cols: []ObjCol{{Key: "c", Label: "Cluster"}, {Key: "pvc", Label: "Claim"}}}
			for _, cl := range claims {
				ct.Rows = append(ct.Rows, ObjRow{Cells: []ObjCell{cText(rowStr(cl, "cluster")), cLink(rowStr(cl, "claim"), "/ocp?"+url.Values{"cluster": {rowStr(cl, "cluster")}, "q": {rowStr(cl, "claim")}}.Encode())}})
			}
			ct.Total = len(ct.Rows)
			p.Tables = append(p.Tables, ct)
		}
	}
	return p, nil
}

func objVastVolume(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	c, v := q.Get("cluster"), q.Get("volume")
	if c == "" || v == "" {
		return nil, objBad("cluster and volume are needed")
	}
	if !t.HasTable(ctx, "vast_volumes") {
		return nil, errObjNotFound
	}
	r, _ := t.Rows(ctx, `SELECT x.id, x.vol_id, COALESCE(x.view,'') AS view, COALESCE(x.tenant,'') AS tenant, x.size_bytes, x.used_bytes, COALESCE(x.state,'') AS state,
 COALESCE(x.nguid,'') AS nguid, COALESCE(l.naa,'') AS naa FROM vast_volumes x LEFT JOIN luns l ON l.id = x.lun_id WHERE x.cluster = ? AND x.name = ? LIMIT 1`, c, v)
	sel := "{cluster=" + promQ(c) + ",volume=" + promQ(v) + "}"
	p := &ObjPage{Kind: "vast-volume", KindLabel: "VAST block volume", Name: v, Sub: "On VAST " + c, Up: []ObjLink{vastUp(c)}}
	p.Metrics = s.objMetrics(ctx, vastPerfSpecs("volume", sel), rng)
	if len(r) == 0 && len(p.Metrics) == 0 {
		return nil, errObjNotFound
	}
	if len(r) > 0 {
		x := r[0]
		if vw := rowStr(x, "view"); vw != "" {
			p.Up = append(p.Up, ObjLink{Kind: "View", Name: vw, Href: objHref("vast-view", "cluster", c, "view", vw)})
		}
		p.Facts = append(p.Facts, ObjFact{Label: "Size", Value: objBytes(rowFloat(x, "size_bytes"))}, ObjFact{Label: "Used", Value: objBytes(rowFloat(x, "used_bytes"))},
			ObjFact{Label: "State", Value: rowStr(x, "state")}, ObjFact{Label: "Tenant", Value: rowStr(x, "tenant")}, ObjFact{Label: "NGUID", Value: rowStr(x, "nguid")})
		var naas []string
		if naa := rowStr(x, "naa"); naa != "" {
			naas = []string{naa}
			p.Facts = append(p.Facts, ObjFact{Label: "ESXi device", Value: naa, Href: lunHref(naa)})
			p.Actions = append(p.Actions, ObjLink{Name: "LUN page", Href: lunHref(naa)})
		}
		hosts, _ := t.Rows(ctx, `SELECT m.host, COALESCE(h.name,'') AS name, COALESCE(h.nqn,'') AS nqn, COALESCE(e.name,'') AS esx, COALESCE(c.name,'') AS vc FROM vast_maps m
 LEFT JOIN vast_hosts h ON h.cluster = ? AND h.name = m.host LEFT JOIN hosts e ON e.id = h.host_id LEFT JOIN vcenters c ON c.id = e.vc_id WHERE m.volume = ? ORDER BY 2`, c, rowInt(x, "id"))
		ht := ObjTable{Key: "hosts", Title: "Mapped to", Cols: []ObjCol{{Key: "h", Label: "VAST host"}, {Key: "nqn", Label: "NQN"}, {Key: "esx", Label: "ESXi host"}}}
		for _, h := range hosts {
			e := ObjCell{}
			if n := rowStr(h, "esx"); n != "" {
				e = cLink(n, hostHref(rowStr(h, "vc"), n))
			}
			ht.Rows = append(ht.Rows, ObjRow{Cells: []ObjCell{cText(orStr(rowStr(h, "name"), rowStr(h, "host"))), cText(rowStr(h, "nqn")), e}})
		}
		ht.Total = len(ht.Rows)
		vms, _ := vmsOnDevices(ctx, t, naas)
		p.Tables = append(p.Tables, s.objTopVMs(ctx, vms, ""), ht)
		if ds := objDatastores(ctx, t, naas); len(ds.Rows) > 0 {
			p.Tables = append(p.Tables, ds)
		}
	}
	return p, nil
}
