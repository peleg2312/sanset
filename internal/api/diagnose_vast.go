package api

import (
	"fmt"
	"strings"
)

// VAST Data in "why is it slow": the block volume (NVMe/TCP) and its whole
// cluster. Every VAST volume is spread over every DBox and served by every
// CNode, so the useful split is "only this volume" against "the cluster".
// Codes: vast-nodes-down, vast-cluster, vast-volume (docs/diagnosis.md).

func (p *platformData) vastHops(out *Diagnosis) []DiagHop {
	for _, f := range p.vsMerge {
		f()
	}
	p.vsMerge = nil
	var vols, cls []DiagItem
	seen := map[string]bool{}
	layer, file := "VAST volume", false
	for _, r := range p.vs {
		id := r.key()
		now, norm := ptr(p.vsW, id), ptr(p.vsWNorm, id)
		lat := Check{Label: "Write latency", Unit: "ms", Now: now, Peak: ptr(p.vsWPk, id), Normal: norm, State: storageLatCheck(now, norm)}
		if lat.State == "bad" || lat.State == "warn" {
			lat.Note = normNote(now, norm)
		}
		rn := ptr(p.vsRNorm, id)
		rd := Check{Label: "Read latency", Unit: "ms", Now: ptr(p.vsR, id), Normal: rn, State: storageLatCheck(ptr(p.vsR, id), rn)}
		sub := "VAST " + r.cluster
		if r.file {
			sub, layer, file = "VAST view on "+r.cluster, "VAST view", true
		} else if r.view != "" {
			sub += ", view " + r.view
		}
		vols = append(vols, DiagItem{Name: r.volume, Sub: sub, Checks: []Check{lat, rd, iopsCheck(ptr(p.vsIO, id), ptr(p.vsIONorm, id))}})
		if seen[r.source] {
			continue
		}
		seen[r.source] = true
		cn, cnorm := ptr(p.vsCW, r.source), ptr(p.vsCWNorm, r.source)
		cl := Check{Label: "Write latency", Unit: "ms", Now: cn, Normal: cnorm, State: storageLatCheck(cn, cnorm)}
		if cl.State == "bad" || cl.State == "warn" {
			cl.Note = normNote(cn, cnorm)
		}
		down := Check{Label: "Nodes down", State: "nodata"}
		if v, ok := p.vsDown[r.source]; ok {
			down.Now, down.State = &v, "ok"
			if v > 0 {
				down.State, down.Note = "bad", "CNodes or DNodes are not active: the others carry their load"
			}
		}
		cls = append(cls, DiagItem{Name: r.cluster, Sub: "VAST cluster", Checks: []Check{cl, iopsCheck(ptr(p.vsCIO, r.source), ptr(p.vsCIONorm, r.source)), down}})
	}
	net := "VAST NVMe/TCP network between this host and the CNodes (VIP pools, drops, MTU): VMS does not report it per host. When the volume is slow and the cluster is fine, look there."
	if file {
		net = "NFS network between the nodes and the VAST VIP pool (drops, MTU, nconnect): VMS does not report it per client. When the view is slow and the cluster is fine, look there."
	}
	out.NotCollected = append(out.NotCollected, net)
	return []DiagHop{{Key: "vast-volume", Layer: layer, Items: vols}, {Key: "vast-cluster", Layer: "VAST cluster", Items: cls}}
}

// vastVerdict names the VAST cause when a VAST volume is slow; true when set.
func vastVerdict(find func(k, label string, states ...string) (*DiagItem, *Check),
	set func(key, code, title, detail string, next ...string), carries func(*Check) bool) bool {
	it, c := find("vast-volume", "Write latency", "bad", "warn")
	if it == nil {
		return false
	}
	noun := "volume"
	if strings.HasPrefix(it.Sub, "VAST view") {
		noun = "view"
	}
	// Nodes down explain a slow volume when the cluster as a whole is slower
	// too (or its latency is not known): the rest carry the load. With the
	// cluster at its normal, one node down is said, not blamed.
	downNote := ""
	if cl, d := find("vast-cluster", "Nodes down", "bad"); cl != nil {
		if _, ok := find("vast-cluster", "Write latency", "ok"); ok == nil {
			set("vast-cluster", "vast-nodes-down", fmt.Sprintf("VAST cluster %s has nodes down", cl.Name),
				fmt.Sprintf("Nodes not active: %s (CNodes or DNodes), so the others serve all the I/O. The %s %s answers in %s%s.", num(d.Now), noun, it.Name, msText(c.Now), againstNorm(c.Normal)),
				"In VMS, open Infrastructure and see which CNode or DNode is down and why.",
				"Until it is back, move heavy jobs off this cluster.")
			return true
		}
		downNote = fmt.Sprintf(" The cluster has %s node(s) down, but answers at its normal speed, so that is not what slows this one.", num(d.Now))
	}
	if !carries(c) {
		return false
	}
	if cl, cc := find("vast-cluster", "Write latency", "bad", "warn"); cl != nil {
		extra := ""
		if _, io := find("vast-cluster", "IOPS", "warn", "bad"); io != nil {
			extra = fmt.Sprintf(" The cluster's IOPS is %s.", io.Note)
		}
		set("vast-cluster", "vast-cluster", fmt.Sprintf("The whole VAST cluster %s is slow", cl.Name),
			fmt.Sprintf("Every volume on the cluster answers slower: the cluster writes in %s%s and volume %s in %s.%s", msText(cc.Now), againstNorm(cc.Normal), it.Name, msText(c.Now), extra),
			"In VMS, look at the top views and volumes by IOPS and bandwidth (Analytics, Top actors).",
			"Check CNode CPU and the DBox SSD and SCM load in VMS.")
		return true
	}
	why := "The cluster as a whole answers normally, so the time is spent on this one alone or between the host and the CNodes."
	if r := findCheck(it, "IOPS"); r != nil && r.State == "warn" {
		why = fmt.Sprintf("Its IOPS is %s while the cluster is fine: it may be held by a QoS policy on its view, or simply busier.", r.Note)
	}
	set("vast-volume", "vast-volume", fmt.Sprintf("VAST %s %s is slow, but its cluster is fine", noun, it.Name),
		fmt.Sprintf("The %s answers in %s%s. %s%s", noun, msText(c.Now), againstNorm(c.Normal), why, downNote),
		"In VMS, check the QoS policy of the volume's view and its limits.",
		"Check the NVMe/TCP network between this ESXi host and the cluster's VIP pool: drops, errors, MTU.")
	return true
}

// vastQueries queues the numbers of the VAST volumes and views in p.vs, their
// clusters and their nodes.
func vastQueries(q *queries, p *platformData) {
	var srcs, vols, views []string
	for _, r := range p.vs {
		srcs = append(srcs, r.source)
		if r.file {
			views = append(views, r.volume)
		} else {
			vols = append(vols, r.volume)
		}
	}
	for _, f := range []struct {
		obj, kind string
		names     []string
	}{{"volume", "v", vols}, {"view", "p", views}} {
		if len(f.names) == 0 {
			continue
		}
		sel := fmt.Sprintf("{instance=~%s,%s=~%s}", metricRE(uniq(srcs)), f.obj, metricRE(uniq(f.names)))
		k := func(l map[string]string) string { return l["instance"] + "|" + f.kind + "|" + l[f.obj] }
		by, m := "max by (instance, "+f.obj+") ", "sanset_vast_"+f.obj+"_"
		q.run(by+"(avg_over_time("+m+"write_latency_ms"+sel+"[15m]))", k, p.into(&p.vsW, f.kind))
		q.run(norm28(by+"(quantile_over_time(0.5, "+m+"write_latency_ms"+sel+"[28d]))"), k, p.into(&p.vsWNorm, f.kind))
		q.run(by+"(max_over_time("+m+"write_latency_ms"+sel+"[24h]))", k, p.into(&p.vsWPk, f.kind))
		q.run(by+"(avg_over_time("+m+"read_latency_ms"+sel+"[15m]))", k, p.into(&p.vsR, f.kind))
		q.run(norm28(by+"(quantile_over_time(0.5, "+m+"read_latency_ms"+sel+"[28d]))"), k, p.into(&p.vsRNorm, f.kind))
		io := "{__name__=~\"" + m + "(read|write)_iops\"," + strings.Trim(sel, "{}") + "}"
		q.run("sum by (instance, "+f.obj+") (avg_over_time("+io+"[15m]))", k, p.into(&p.vsIO, f.kind))
		q.run(norm28("sum by (instance, "+f.obj+") (quantile_over_time(0.5, "+io+"[28d]))"), k, p.into(&p.vsIONorm, f.kind))
	}
	csel := fmt.Sprintf("{instance=~%s}", metricRE(uniq(srcs)))
	ck := func(l map[string]string) string { return l["instance"] }
	cby := "max by (instance) "
	q.run(cby+"(avg_over_time(sanset_vast_cluster_write_latency_ms"+csel+"[15m]))", ck, &p.vsCW)
	q.run(norm28(cby+"(quantile_over_time(0.5, sanset_vast_cluster_write_latency_ms"+csel+"[28d]))"), ck, &p.vsCWNorm)
	ioC := "{__name__=~\"sanset_vast_cluster_(read|write)_iops\",instance=~" + metricRE(uniq(srcs)) + "}"
	q.run("sum by (instance) (avg_over_time("+ioC+"[15m]))", ck, &p.vsCIO)
	q.run(norm28("sum by (instance) (quantile_over_time(0.5, "+ioC+"[28d]))"), ck, &p.vsCIONorm)
	q.run("sum by (instance) (1 - last_over_time(sanset_vast_node_up"+csel+"[15m]))", ck, &p.vsDown)
}

// into: the volume and view queries of one family share one map. q.run
// replaces the map it is given, so a view query writes into a map of its own,
// merged in by vastHops once every query is done.
func (p *platformData) into(dst *map[string]float64, kind string) *map[string]float64 {
	if kind == "v" {
		return dst
	}
	m := new(map[string]float64)
	p.vsMerge = append(p.vsMerge, func() {
		if *dst == nil {
			*dst = map[string]float64{}
		}
		for k, v := range *m {
			(*dst)[k] = v
		}
	})
	return m
}
