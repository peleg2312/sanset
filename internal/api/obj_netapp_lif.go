package api

// NetApp FC LIF and initiator group pages (obj_hostconn.go has the shared
// host connection helpers).
//
// Which LUNs a LIF carries follows ONTAP's Selective LUN Map: a LUN answers
// only on LIFs of its map's reporting nodes (ontap_lun_maps, one row per
// node), and only to the initiators of the map's igroup that are zoned with
// the LIF. So the LIF's LUNs are the maps whose reporting nodes hold the node
// the LIF is on now and whose igroup holds an initiator zoned with it.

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
	regObj("netapp-lif", objNetAppLIF)
	regObj("netapp-igroup", objNetAppIgroup)
}

// naLIFRow is one ontap_lifs row.
type naLIFRow struct {
	WWPN, Cluster, SVM, Name, HomeNode, HomePort, State, Node, Port string
}

func (l naLIFRow) nodeNow() string { return orStr(l.Node, l.HomeNode) }
func (l naLIFRow) portNow() string {
	if l.Node != "" {
		return l.Port
	}
	return l.HomePort
}

func naLIFs(ctx context.Context, t *topology.Snapshot, where string, args ...any) []naLIFRow {
	if !t.HasTable(ctx, "ontap_lifs") {
		return nil
	}
	rows, err := t.Rows(ctx, `SELECT wwpn, cluster, svm, name, COALESCE(home_node,'') AS home_node, COALESCE(home_port,'') AS home_port, COALESCE(state,'') AS state,
  COALESCE(node,'') AS node, COALESCE(port,'') AS port FROM ontap_lifs WHERE `+where+` ORDER BY cluster, svm, name`, args...)
	if err != nil {
		return nil
	}
	out := make([]naLIFRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, naLIFRow{rowStr(r, "wwpn"), rowStr(r, "cluster"), rowStr(r, "svm"), rowStr(r, "name"), rowStr(r, "home_node"),
			rowStr(r, "home_port"), rowStr(r, "state"), rowStr(r, "node"), rowStr(r, "port")})
	}
	return out
}

// zonedInitiators are the initiators that share a zone with a target WWPN.
func zonedInitiators(ctx context.Context, t *topology.Snapshot, wwpn string) []string {
	q := `SELECT DISTINCT m2.wwpn FROM zone_members m1 JOIN zone_members m2 ON m2.zone_id = m1.zone_id
 WHERE m1.wwpn = ? AND m2.wwpn <> m1.wwpn AND (m2.wwpn IN (SELECT wwpn FROM initiators) OR m2.wwpn IN (SELECT wwpn FROM hbas))`
	if !t.HasTable(ctx, "initiators") {
		q = `SELECT DISTINCT m2.wwpn FROM zone_members m1 JOIN zone_members m2 ON m2.zone_id = m1.zone_id
 WHERE m1.wwpn = ? AND m2.wwpn <> m1.wwpn AND m2.wwpn IN (SELECT wwpn FROM hbas)`
	}
	rows, _ := t.Rows(ctx, q, strings.ToLower(wwpn))
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, rowStr(r, "wwpn"))
	}
	return out
}

func objNetAppLIF(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	cluster, svm, name, wwpn := q.Get("cluster"), q.Get("svm"), q.Get("lif"), strings.ToLower(q.Get("wwpn"))
	var lifs []naLIFRow
	switch {
	case wwpn != "":
		lifs = s.liveLIFs(ctx, t, "wwpn = ?", wwpn)
	case cluster != "" && name != "" && svm != "":
		lifs = s.liveLIFs(ctx, t, "cluster = ? AND svm = ? AND name = ?", cluster, svm, name)
	case cluster != "" && name != "":
		lifs = s.liveLIFs(ctx, t, "cluster = ? AND name = ?", cluster, name)
	default:
		return nil, objBad("cluster and lif (or wwpn) are needed")
	}
	if len(lifs) == 0 {
		return nil, errObjNotFound
	}
	l := lifs[0]
	cluster, svm, name = l.Cluster, l.SVM, l.Name
	// Where it is now: the inventory, else the labels of its Harvest series, else home.
	sel := "{cluster=" + strconv.Quote(cluster) + ",lif=" + strconv.Quote(name) + "}"
	if l.Node == "" {
		for _, lb := range s.objLabels(ctx, `last_over_time({__name__=~"fcp_lif_total_ops|fcp_lif_read_data",cluster=`+strconv.Quote(cluster)+`,lif=`+strconv.Quote(name)+`}[1h])`) {
			if lb["node"] != "" {
				l.Node, l.Port = lb["node"], lb["port"]
				break
			}
		}
	}
	node, port := l.nodeNow(), l.portNow()
	p := &ObjPage{Kind: "netapp-lif", KindLabel: "NetApp FC LIF", Name: name,
		Sub: fmt.Sprintf("FC LIF of SVM %s on NetApp %s, now on %s port %s", svm, cluster, orStr(node, "?"), orStr(port, "?"))}
	p.Up = []ObjLink{{Kind: "NetApp", Name: cluster, Href: naArrayHref(cluster)}, {Kind: "SVM", Name: svm, Href: naSVMHref(cluster, svm)}}
	if node != "" {
		p.Up = append(p.Up, ObjLink{Kind: "Node", Name: node, Href: naNodeHref(cluster, node)})
	}
	st := ObjFact{Label: "State", Value: orStr(l.State, "not reported")}
	if l.State != "" && l.State != "up" {
		st.Tone = "crit"
		p.Problems = append(p.Problems, ObjLine{Tone: "crit", Text: fmt.Sprintf("LIF %s is %s: hosts lose every path through it", name, l.State)})
	}
	p.Facts = append(p.Facts, ObjFact{Label: "WWPN", Value: l.WWPN}, st,
		ObjFact{Label: "Home", Value: strings.TrimSpace(l.HomeNode + " " + l.HomePort), Href: naNodeHref(cluster, l.HomeNode)},
		ObjFact{Label: "Now on", Value: strings.TrimSpace(node + " " + port), Href: naNodeHref(cluster, node)})
	if l.Node != "" && l.HomeNode != "" && !strings.EqualFold(l.Node, l.HomeNode) {
		p.Facts[len(p.Facts)-1].Tone = "warn"
		p.Problems = append(p.Problems, ObjLine{Tone: "warn", Text: fmt.Sprintf("LIF %s is not home: it is on %s %s, its home is %s %s. LUNs it served from its home node now report from another node, or not at all on this LIF.",
			name, l.Node, l.Port, l.HomeNode, l.HomePort), Href: naNodeHref(cluster, l.HomeNode), LinkText: "Open its home node"})
	}

	// Numbers: its own traffic and latency (Harvest FcpLif), and the node port it is on (Harvest FCP).
	lat := func(m string) string {
		return `max({__name__=~"fcp_lif_avg_` + m + `|fcp_lif_average_` + m + `",cluster=` + strconv.Quote(cluster) + `,lif=` + strconv.Quote(name) + `}) / 1000`
	}
	specs := []metricSpec{
		{Key: "lat", Label: "Latency", Unit: "ms", Group: "latency", Q: lat("latency"), Warn: 5, Bad: 20, Note: "time ONTAP takes to answer on this LIF"},
		{Key: "rlat", Label: "Read latency", Unit: "ms", Group: "latency", Q: lat("read_latency")},
		{Key: "wlat", Label: "Write latency", Unit: "ms", Group: "latency", Q: lat("write_latency")},
		{Key: "iops", Label: "IOPS", Unit: "iops", Group: "iops", Q: "sum(fcp_lif_total_ops" + sel + ")"},
		{Key: "rmb", Label: "Read MB/s", Unit: "MB/s", Group: "Traffic", Q: "sum(fcp_lif_read_data" + sel + ")", Scale: 1.0 / (1 << 20)},
		{Key: "wmb", Label: "Write MB/s", Unit: "MB/s", Group: "Traffic", Q: "sum(fcp_lif_write_data" + sel + ")", Scale: 1.0 / (1 << 20)},
	}
	if node != "" && port != "" {
		ps := "{cluster=" + strconv.Quote(cluster) + ",node=" + strconv.Quote(node) + ",port=" + strconv.Quote(port) + "}"
		specs = append(specs,
			metricSpec{Key: "putil", Label: "Its node port busy", Unit: "%", Group: "Port", Q: "max(fcp_util_percent" + ps + ")", Warn: 70, Bad: 90, Note: "port " + port + " of " + node + ", every LIF on it"},
			metricSpec{Key: "pfull", Label: "Port queue full", Unit: "/s", Group: "Port errors", Q: "max(fcp_threshold_full" + ps + ")", Bad: 0.001, Note: "the port ran out of command slots"},
			metricSpec{Key: "perr", Label: "Port link errors", Unit: "count", Group: "Port errors", Q: `sum(increase({__name__=~"fcp_invalid_crc|fcp_link_failure|fcp_loss_of_sync|fcp_loss_of_signal",cluster=` + strconv.Quote(cluster) + `,node=` + strconv.Quote(node) + `,port=` + strconv.Quote(port) + `}[1h]))`, Bad: naFcpErrBad, Note: "CRC, link failure and loss of sync or signal in the last hour"})
	}
	p.Metrics = s.objMetrics(ctx, specs, rng)

	// Fabric: the switch port it logs in on and its zones.
	logins, _ := t.Rows(ctx, `SELECT switch, port, fabric, COALESCE(vsan,0) AS vsan FROM fabric_logins WHERE wwpn = ? ORDER BY switch, port`, l.WWPN)
	if len(logins) == 0 {
		p.Problems = append(p.Problems, ObjLine{Tone: "warn", Text: fmt.Sprintf("LIF %s is not logged in to any polled switch: no host reaches it over FC.", name)})
	}
	for _, r := range logins {
		p.Facts = append(p.Facts, ObjFact{Label: "Switch port", Value: fmt.Sprintf("%s %s (fabric %s, VSAN %d)", rowStr(r, "switch"), rowStr(r, "port"), rowStr(r, "fabric"), rowInt(r, "vsan")),
			Href: portHref(rowStr(r, "switch"), rowStr(r, "port"))})
		p.Up = append(p.Up, ObjLink{Kind: "Switch port", Name: rowStr(r, "switch") + " " + rowStr(r, "port"), Href: portHref(rowStr(r, "switch"), rowStr(r, "port"))})
	}
	zr := zonesWith(ctx, t, l.WWPN)
	zt := ObjTable{Key: "zones", Title: "Zones it is in", Total: len(zr), Cols: []ObjCol{{Key: "zone", Label: "Zone"}, {Key: "fab", Label: "Fabric"}, {Key: "vsan", Label: "VSAN", Unit: "count"}, {Key: "n", Label: "Members", Unit: "count"}}}
	for _, r := range zr {
		zt.Rows = append(zt.Rows, ObjRow{Cells: []ObjCell{cLink(rowStr(r, "name"), zoneHref(rowStr(r, "fabric"), rowInt(r, "vsan"), rowStr(r, "site"), rowStr(r, "name"))),
			cText(rowStr(r, "fabric")), cNum(rowFloat(r, "vsan")), cNum(rowFloat(r, "members"))}})
	}
	if len(zt.Rows) > 300 {
		zt.Rows = zt.Rows[:300]
	}

	// Who reaches it: initiators zoned with it, and the igroups that hold them.
	inits := zonedInitiators(ctx, t, l.WWPN)
	infos := objInitiators(ctx, t, inits)
	it, notIn := initiatorsTable("inits", "Hosts zoned to it", infos)
	it.Note = "Every initiator in a zone with this LIF. A host reaches a LUN here only when its igroup maps the LUN and this LIF's node reports it."
	if notIn > 0 {
		p.Problems = append(p.Problems, ObjLine{Tone: "info", Text: fmt.Sprintf("%d of the initiators zoned to it are not logged in.", notIn)})
	}
	igs := map[string]int{}
	if t.HasTable(ctx, "ontap_igroups") && len(inits) > 0 {
		for i := 0; i < len(inits); i += 500 {
			ph, args := sqlIn(inits[i:min(i+500, len(inits))])
			rows, _ := t.Rows(ctx, `SELECT igroup, count(DISTINCT initiator) AS n FROM ontap_igroups WHERE cluster = ? AND svm = ? AND lower(initiator) IN (`+ph+`) GROUP BY igroup`,
				append([]any{cluster, svm}, args...)...)
			for _, r := range rows {
				igs[rowStr(r, "igroup")] += int(rowInt(r, "n"))
			}
		}
	}
	// LUNs it carries: maps of those igroups reported by the node it is on.
	var lt ObjTable
	haveMaps := t.HasTable(ctx, "ontap_lun_maps")
	if haveMaps && len(igs) > 0 && node != "" {
		ph, args := sqlIn(keysOfInt(igs))
		rows, _ := t.Rows(ctx, `SELECT m.volume, m.lun, group_concat(DISTINCT m.igroup) AS igs, COALESCE(l.naa,'') AS naa,
  (SELECT group_concat(n) FROM (SELECT DISTINCT m2.node AS n FROM ontap_lun_maps m2 WHERE m2.cluster = m.cluster AND m2.svm = m.svm AND m2.volume = m.volume AND m2.lun = m.lun ORDER BY m2.node)) AS nodes
  FROM ontap_lun_maps m LEFT JOIN ontap_luns o ON o.cluster = m.cluster AND o.svm = m.svm AND o.volume = m.volume AND o.name = m.lun LEFT JOIN luns l ON l.id = o.lun_id
 WHERE m.cluster = ? AND m.svm = ? AND lower(m.node) = lower(?) AND m.igroup IN (`+ph+`) GROUP BY m.volume, m.lun ORDER BY m.volume, m.lun`,
			append([]any{cluster, svm, node}, args...)...)
		lt = ObjTable{Key: "luns", Title: "LUNs it carries", Total: len(rows), Open: true,
			Note: "LUNs mapped to an igroup of a host zoned here, and reported by " + node + " (Selective LUN Map). Other LUNs of the SVM do not answer on this LIF.",
			Cols: []ObjCol{{Key: "lun", Label: "LUN"}, {Key: "vol", Label: "Volume"}, {Key: "ig", Label: "Initiator groups"}, {Key: "nodes", Label: "Reporting nodes"}}}
		for _, r := range rows {
			lc := cText(rowStr(r, "lun"))
			if n := rowStr(r, "naa"); n != "" {
				lc.Href = lunHref(n)
			}
			lt.Rows = append(lt.Rows, ObjRow{Cells: []ObjCell{lc, cLink(rowStr(r, "volume"), naVolHref(cluster, svm, rowStr(r, "volume"))),
				cText(strings.ReplaceAll(rowStr(r, "igs"), ",", ", ")), cText(strings.ReplaceAll(rowStr(r, "nodes"), ",", ", "))}})
		}
		if len(lt.Rows) > 500 {
			lt.Rows = lt.Rows[:500]
		}
	}
	// No igroup holds its hosts (igroups not read, or a host mapped some other way): the
	// LUNs of this SVM its zoned hosts see, keeping those whose maps say another node reports them.
	// LUNs with no map read answer on every zoned LIF (as the path rows count them): those
	// its zoned hosts see are added either way.
	if len(inits) > 0 && node != "" {
		mapped := len(lt.Cols) > 0
		seen := map[string]bool{}
		for _, r := range lt.Rows {
			seen[r.Cells[1].Text+"/"+r.Cells[0].Text] = true
		}
		ph, args := sqlIn(inits)
		rows, _ := t.Rows(ctx, `SELECT DISTINCT o.volume, o.name AS lun, l.naa,
  (SELECT group_concat(n) FROM (SELECT DISTINCT m.node AS n FROM ontap_lun_maps m WHERE m.cluster = o.cluster AND m.svm = o.svm AND m.volume = o.volume AND m.lun = o.name ORDER BY m.node)) AS nodes
  FROM hbas b JOIN host_luns hl ON hl.host_id = b.host_id JOIN ontap_luns o ON o.lun_id = hl.lun_id JOIN luns l ON l.id = o.lun_id
 WHERE b.wwpn IN (`+ph+`) AND o.cluster = ? AND o.svm = ? ORDER BY o.volume, o.name`, append(args, cluster, svm)...)
		if !mapped {
			lt = ObjTable{Key: "luns", Title: "LUNs it carries", Open: true,
				Note: "No initiator group read holds the hosts zoned here, so these are the LUNs of " + svm + " those hosts see, less any whose LUN map names other reporting nodes.",
				Cols: []ObjCol{{Key: "lun", Label: "LUN"}, {Key: "vol", Label: "Volume"}, {Key: "ig", Label: "Initiator groups"}, {Key: "nodes", Label: "Reporting nodes"}}}
		}
		extra := 0
		for _, r := range rows {
			nodes := rowStr(r, "nodes")
			if seen[rowStr(r, "volume")+"/"+rowStr(r, "lun")] || (mapped && nodes != "") {
				continue
			}
			if nodes != "" && !strings.Contains(","+strings.ToLower(nodes)+",", ","+strings.ToLower(node)+",") {
				continue
			}
			extra++
			lt.Rows = append(lt.Rows, ObjRow{Cells: []ObjCell{cLink(rowStr(r, "lun"), lunHref(rowStr(r, "naa"))), cLink(rowStr(r, "volume"), naVolHref(cluster, svm, rowStr(r, "volume"))),
				cText(orStr(map[bool]string{true: "no map read"}[mapped], "not read")), cText(orStr(strings.ReplaceAll(nodes, ",", ", "), "no map read"))}})
		}
		if mapped && extra > 0 {
			if extra == 1 {
				lt.Note += " One LUN its hosts see has no LUN map read: it answers on every zoned LIF, so it is listed too."
			} else {
				lt.Note += fmt.Sprintf(" %d LUNs its hosts see have no LUN map read: they answer on every zoned LIF, so they are listed too.", extra)
			}
		}
		if mapped {
			lt.Total += extra
		} else {
			lt.Total = len(lt.Rows)
		}
		if len(lt.Rows) > 500 {
			lt.Rows = lt.Rows[:500]
		}
	}
	gt := ObjTable{Key: "igroups", Title: "Initiator groups that reach it", Total: len(igs),
		Cols: []ObjCol{{Key: "ig", Label: "Initiator group"}, {Key: "n", Label: "Its initiators zoned here", Unit: "count"}}}
	for _, g := range keysOfInt(igs) {
		gt.Rows = append(gt.Rows, ObjRow{Cells: []ObjCell{cLink(g, naIgroupHref(cluster, svm, g)), cNum(float64(igs[g]))}})
	}
	if len(lt.Cols) > 0 {
		p.Tables = append(p.Tables, lt)
		p.Facts = append(p.Facts, ObjFact{Label: "LUNs it carries", Value: strconv.Itoa(lt.Total)})
	}
	p.Tables = append(p.Tables, it, gt, zt)
	// Other LIFs of the SVM on the same node port: they share its port.
	if node != "" {
		same := ObjTable{Key: "siblings", Title: "Other LIFs of " + svm, Cols: []ObjCol{{Key: "lif", Label: "LIF"}, {Key: "state", Label: "State"}, {Key: "now", Label: "Now on"}, {Key: "wwpn", Label: "WWPN"}}}
		for _, o := range s.liveLIFs(ctx, t, "cluster = ? AND svm = ? AND name <> ?", cluster, svm, name) {
			sc := cText(o.State)
			if o.State != "" && o.State != "up" {
				sc.Tone = "crit"
			}
			same.Rows = append(same.Rows, ObjRow{Cells: []ObjCell{cLink(o.Name, naLIFHref(cluster, svm, o.Name)), sc, cLink(strings.TrimSpace(o.nodeNow()+" "+o.portNow()), naNodeHref(cluster, o.nodeNow())), cText(o.WWPN)}})
		}
		same.Total = len(same.Rows)
		if len(same.Rows) > 0 {
			p.Tables = append(p.Tables, same)
		}
	}
	if !haveMaps {
		p.Notes = append(p.Notes, "LUN maps are not read from Harvest (lun_map_labels), so which LUNs answer on this LIF is not known.")
	}
	p.Actions = []ObjLink{{Name: "Target ports page", Href: "/array-ports?array=" + url.QueryEscape(cluster)}, {Name: "Its SVM", Href: naSVMHref(cluster, svm)}}
	sort.SliceStable(p.Problems, func(i, j int) bool { return toneRank(p.Problems[i].Tone) < toneRank(p.Problems[j].Tone) })
	p.Verdict = naVerdict(p, fmt.Sprintf("%s looks normal: up, on its home port, logged in, and answering fast.", name))
	return p, nil
}

func keysOfInt(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func objNetAppIgroup(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	cluster, svm, ig := q.Get("cluster"), q.Get("svm"), q.Get("igroup")
	if cluster == "" || svm == "" || ig == "" {
		return nil, objBad("cluster, svm and igroup are needed")
	}
	if !t.HasTable(ctx, "ontap_igroups") {
		return nil, errObjNotFound
	}
	rows, err := t.Rows(ctx, `SELECT protocol, initiator FROM ontap_igroups WHERE cluster = ? AND svm = ? AND igroup = ? ORDER BY initiator`, cluster, svm, ig)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errObjNotFound
	}
	proto := rowStr(rows[0], "protocol")
	var wwpns, other []string
	for _, r := range rows {
		i := strings.ToLower(rowStr(r, "initiator"))
		if strings.Count(i, ":") == 7 {
			wwpns = append(wwpns, i)
		} else if i != "" {
			other = append(other, i)
		}
	}
	p := &ObjPage{Kind: "netapp-igroup", KindLabel: "NetApp initiator group", Name: ig, Sub: fmt.Sprintf("Initiator group of SVM %s on NetApp %s", svm, cluster)}
	p.Up = []ObjLink{{Kind: "NetApp", Name: cluster, Href: naArrayHref(cluster)}, {Kind: "SVM", Name: svm, Href: naSVMHref(cluster, svm)}}
	p.Facts = []ObjFact{{Label: "Protocol", Value: proto}, {Label: "Initiators", Value: strconv.Itoa(len(rows))}}

	infos := objInitiators(ctx, t, wwpns)
	it, notIn := initiatorsTable("inits", "Its initiators", infos)
	for _, x := range other {
		it.Rows = append(it.Rows, ObjRow{Cells: []ObjCell{cText(x), cText("iSCSI or NVMe host"), {}, {}, cText("not FC"), {}}})
		it.Total++
	}
	hosts := map[string]bool{}
	for _, x := range infos {
		if x.Host != "" {
			hosts[x.VC+"/"+x.Host] = true
		}
	}
	p.Facts = append(p.Facts, ObjFact{Label: "ESXi hosts", Value: strconv.Itoa(len(hosts))})
	if notIn > 0 {
		p.Problems = append(p.Problems, ObjLine{Tone: "warn", Text: fmt.Sprintf("%d of its %d FC initiators are not logged in to any polled switch.", notIn, len(wwpns))})
	}

	// LUNs mapped to it, with their reporting nodes.
	reporting := map[string]bool{}
	var lt ObjTable
	if t.HasTable(ctx, "ontap_lun_maps") {
		lr, _ := t.Rows(ctx, `SELECT m.volume, m.lun, (SELECT group_concat(n) FROM (SELECT DISTINCT m2.node AS n FROM ontap_lun_maps m2 WHERE m2.cluster = m.cluster AND m2.svm = m.svm
  AND m2.volume = m.volume AND m2.lun = m.lun ORDER BY m2.node)) AS nodes, COALESCE(l.naa,'') AS naa, COALESCE(l.host_count,0) AS hosts, COALESCE(l.datastore_count,0) AS ds
  FROM ontap_lun_maps m LEFT JOIN ontap_luns o ON o.cluster = m.cluster AND o.svm = m.svm AND o.volume = m.volume AND o.name = m.lun LEFT JOIN luns l ON l.id = o.lun_id
 WHERE m.cluster = ? AND m.svm = ? AND m.igroup = ? GROUP BY m.volume, m.lun ORDER BY m.volume, m.lun`, cluster, svm, ig)
		lt = ObjTable{Key: "luns", Title: "LUNs mapped to it", Total: len(lr), Open: true,
			Note: "Each LUN answers only on LIFs of its reporting nodes (Selective LUN Map).",
			Cols: []ObjCol{{Key: "lun", Label: "LUN"}, {Key: "vol", Label: "Volume"}, {Key: "nodes", Label: "Reporting nodes"}, {Key: "hosts", Label: "Hosts that see it", Unit: "count"}, {Key: "ds", Label: "Datastores", Unit: "count"}}}
		for _, r := range lr {
			lc := cText(rowStr(r, "lun"))
			if n := rowStr(r, "naa"); n != "" {
				lc.Href = lunHref(n)
			}
			for _, n := range strings.Split(rowStr(r, "nodes"), ",") {
				if n != "" {
					reporting[strings.ToLower(n)] = true
				}
			}
			lt.Rows = append(lt.Rows, ObjRow{Cells: []ObjCell{lc, cLink(rowStr(r, "volume"), naVolHref(cluster, svm, rowStr(r, "volume"))),
				cText(strings.ReplaceAll(rowStr(r, "nodes"), ",", ", ")), cNum(rowFloat(r, "hosts")), cNum(rowFloat(r, "ds"))}})
		}
		if len(lt.Rows) > 500 {
			lt.Rows = lt.Rows[:500]
		}
		p.Facts = append(p.Facts, ObjFact{Label: "LUNs mapped", Value: strconv.Itoa(len(lr))})
		vols := map[string]bool{}
		for _, r := range lr {
			vols[rowStr(r, "volume")] = true
		}
		if len(vols) > 0 && len(vols) <= 400 {
			sel := naExactSel(cluster, svm, "volume=~"+metricRE(keysOf(vols)))
			p.Metrics = s.objMetrics(ctx, []metricSpec{
				{Key: "iops", Label: "IOPS of its LUNs' volumes", Unit: "iops", Group: "iops", Q: "sum(max by (volume) (volume_total_ops" + sel + "))", Note: "whole volumes: a volume shared with other igroups counts all its load"},
				naWorstWriteSpec(s, cluster, sel, nil),
				{Key: "lat", Label: "Worst volume latency (reads and writes)", Unit: "ms", Group: "latency", Warn: 5, Bad: 20, Q: "max(volume_avg_latency" + sel + ") / 1000"},
			}, rng)
		}
		if len(lr) == 0 {
			p.Problems = append(p.Problems, ObjLine{Tone: "info", Text: "No LUN is mapped to it."})
		}
	} else {
		p.Notes = append(p.Notes, "LUN maps are not read from Harvest (lun_map_labels), so its LUNs are not known.")
	}

	// LIFs its hosts reach: LIFs of the SVM zoned with any of its initiators.
	lifT := ObjTable{Key: "lifs", Title: "LIFs its hosts reach", Open: true,
		Note: "LIFs of the SVM zoned with one of its initiators. A LIF on a node that reports none of its LUNs carries none of their I/O.",
		Cols: []ObjCol{{Key: "lif", Label: "LIF"}, {Key: "now", Label: "Now on"}, {Key: "state", Label: "State"}, {Key: "n", Label: "Its initiators zoned to it", Unit: "count"}, {Key: "rep", Label: "Carries its LUNs"}}}
	if len(wwpns) > 0 {
		ph, args := sqlIn(wwpns)
		zr, _ := t.Rows(ctx, `SELECT l.name, count(DISTINCT m1.wwpn) AS n FROM zone_members m1 JOIN zone_members m2 ON m2.zone_id = m1.zone_id JOIN ontap_lifs l ON l.wwpn = m2.wwpn
 WHERE m1.wwpn IN (`+ph+`) AND l.cluster = ? AND l.svm = ? GROUP BY l.name ORDER BY l.name`, append(args, cluster, svm)...)
		byName := map[string]naLIFRow{}
		for _, o := range s.liveLIFs(ctx, t, "cluster = ? AND svm = ?", cluster, svm) {
			byName[o.Name] = o
		}
		for _, r := range zr {
			o := byName[rowStr(r, "name")]
			sc := cText(o.State)
			if o.State != "" && o.State != "up" {
				sc.Tone = "crit"
				p.Problems = append(p.Problems, ObjLine{Tone: "crit", Text: fmt.Sprintf("LIF %s, zoned to its hosts, is %s", o.Name, o.State), Href: naLIFHref(cluster, svm, o.Name), LinkText: "Open the LIF"})
			}
			rep := cText("yes")
			if len(reporting) > 0 && !reporting[strings.ToLower(o.nodeNow())] {
				rep = ObjCell{Text: "no", Hint: o.nodeNow() + " reports none of its LUNs"}
			}
			lifT.Rows = append(lifT.Rows, ObjRow{Cells: []ObjCell{cLink(o.Name, naLIFHref(cluster, svm, o.Name)), cLink(strings.TrimSpace(o.nodeNow()+" "+o.portNow()), naNodeHref(cluster, o.nodeNow())),
				sc, cNum(rowFloat(r, "n")), rep}})
		}
		lifT.Total = len(lifT.Rows)
		if len(zr) == 0 && len(wwpns) > 0 {
			p.Problems = append(p.Problems, ObjLine{Tone: "warn", Text: "None of its initiators is zoned to a LIF of " + svm + ": its hosts have no FC path to its LUNs."})
		}
	}
	if len(lt.Cols) > 0 {
		p.Tables = append(p.Tables, lt)
	}
	p.Tables = append(p.Tables, it, lifT)
	sort.SliceStable(p.Problems, func(i, j int) bool { return toneRank(p.Problems[i].Tone) < toneRank(p.Problems[j].Tone) })
	normal := fmt.Sprintf("%s looks normal: its initiators are logged in and zoned to LIFs that report its LUNs.", ig)
	p.Verdict = naVerdict(p, normal)
	if p.Verdict.Tone == "unknown" {
		p.Verdict.Tone, p.Verdict.Title = "ok", normal
	}
	return p, nil
}

// LIF oper state, live: Harvest's fc_lif_labels carries each FC LIF's state
// every poll, while the topology has it from the last build (hourly). A LIF
// that went down shows down here within a poll. Keyed cluster/svm/lif.

// lifStateQ reads the state label of each LIF of the clusters, last 10 minutes.
func lifStateQ(clusters []string) string {
	return `max by (cluster, svm, vserver, lif, state) (last_over_time(fc_lif_labels{cluster=~` + metricRE(clusters) + `}[10m]))`
}

func lifStateKey(l map[string]string) string {
	return l["cluster"] + "/" + orStr(l["svm"], l["vserver"]) + "/" + l["lif"] + "\x00" + strings.ToLower(l["state"])
}

// pickLIFStates folds lifStateQ's answer to one state per LIF: a LIF seen
// with two states in the window (it just changed) shows the one that is not up.
func pickLIFStates(m map[string]float64) map[string]string {
	out := map[string]string{}
	for k := range m {
		lif, st, _ := strings.Cut(k, "\x00")
		if st == "" {
			continue
		}
		if old, ok := out[lif]; !ok || lifUp(old) && !lifUp(st) {
			out[lif] = st
		}
	}
	return out
}

func lifUp(st string) bool { return st == "" || st == "up" || st == "online" }

// naLIFStates is the live state of every FC LIF of the clusters; nil when
// Harvest sends none (the topology's state stands).
func (s *Server) naLIFStates(ctx context.Context, clusters ...string) map[string]string {
	if s.Metrics == nil || len(clusters) == 0 {
		return nil
	}
	m, err := s.instant(ctx, lifStateQ(uniq(clusters)), lifStateKey)
	if err != nil || len(m) == 0 {
		return nil
	}
	return pickLIFStates(m)
}

// liveLIFs is naLIFs with each LIF's state taken from Harvest when it sends one.
func (s *Server) liveLIFs(ctx context.Context, t *topology.Snapshot, where string, args ...any) []naLIFRow {
	lifs := naLIFs(ctx, t, where, args...)
	var cls []string
	for _, l := range lifs {
		cls = append(cls, l.Cluster)
	}
	st := s.naLIFStates(ctx, cls...)
	for i := range lifs {
		if v, ok := st[lifs[i].Cluster+"/"+lifs[i].SVM+"/"+lifs[i].Name]; ok {
			lifs[i].State = v
		}
	}
	return lifs
}
