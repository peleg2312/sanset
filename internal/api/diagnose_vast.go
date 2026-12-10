package api

import "fmt"

// VAST Data in "why is it slow": the block volume (NVMe/TCP) and its whole
// cluster. Every VAST volume is spread over every DBox and served by every
// CNode, so the useful split is "only this volume" against "the cluster".
// Codes: vast-nodes-down, vast-cluster, vast-volume (docs/diagnosis.md).

func (p *platformData) vastHops(out *Diagnosis) []DiagHop {
	var vols, cls []DiagItem
	seen := map[string]bool{}
	for _, r := range p.vs {
		id := r.source + "/" + r.volume
		now, norm := ptr(p.vsW, id), ptr(p.vsWNorm, id)
		lat := Check{Label: "Write latency", Unit: "ms", Now: now, Peak: ptr(p.vsWPk, id), Normal: norm, State: storageLatCheck(now, norm)}
		if lat.State == "bad" || lat.State == "warn" {
			lat.Note = normNote(now, norm)
		}
		rn := ptr(p.vsRNorm, id)
		rd := Check{Label: "Read latency", Unit: "ms", Now: ptr(p.vsR, id), Normal: rn, State: storageLatCheck(ptr(p.vsR, id), rn)}
		sub := "VAST " + r.cluster
		if r.view != "" {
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
	out.NotCollected = append(out.NotCollected,
		"VAST NVMe/TCP network between this host and the CNodes (VIP pools, drops, MTU): VMS does not report it per host. When the volume is slow and the cluster is fine, look there.")
	return []DiagHop{{Key: "vast-volume", Layer: "VAST volume", Items: vols}, {Key: "vast-cluster", Layer: "VAST cluster", Items: cls}}
}

// vastVerdict names the VAST cause when a VAST volume is slow; true when set.
func vastVerdict(find func(k, label string, states ...string) (*DiagItem, *Check),
	set func(key, code, title, detail string, next ...string), carries func(*Check) bool) bool {
	it, c := find("vast-volume", "Write latency", "bad", "warn")
	if it == nil {
		return false
	}
	if cl, d := find("vast-cluster", "Nodes down", "bad"); cl != nil {
		set("vast-cluster", "vast-nodes-down", fmt.Sprintf("VAST cluster %s has nodes down", cl.Name),
			fmt.Sprintf("Nodes not active: %s (CNodes or DNodes), so the others serve all the I/O. Volume %s answers in %s%s.", num(d.Now), it.Name, msText(c.Now), againstNorm(c.Normal)),
			"In VMS, open Infrastructure and see which CNode or DNode is down and why.",
			"Until it is back, move heavy jobs off this cluster.")
		return true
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
	why := "The cluster as a whole answers normally, so the time is spent on this volume alone or between the host and the CNodes."
	if r := findCheck(it, "IOPS"); r != nil && r.State == "warn" {
		why = fmt.Sprintf("The volume's IOPS is %s while the cluster is fine: it may be held by a QoS policy on its view, or simply busier.", r.Note)
	}
	set("vast-volume", "vast-volume", fmt.Sprintf("VAST volume %s is slow, but its cluster is fine", it.Name),
		fmt.Sprintf("The volume answers in %s%s. %s", msText(c.Now), againstNorm(c.Normal), why),
		"In VMS, check the QoS policy of the volume's view and its limits.",
		"Check the NVMe/TCP network between this ESXi host and the cluster's VIP pool: drops, errors, MTU.")
	return true
}
