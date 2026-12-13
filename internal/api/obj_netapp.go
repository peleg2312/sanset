package api

// NetApp object pages (docs/objects.md): volume, aggregate, node and SVM.
// Inventory comes from the snapshot (ontap_volumes, ontap_luns, ontap_lifs,
// ontap_lun_maps, ontap_igroups); numbers from Harvest's series in
// VictoriaMetrics, read with every label and name variant the rest of the
// API already accepts (svm or vserver: naExactSel; lun_avg_ or
// lun_average_: latAlt; total_ops or read + write: naOps). Latencies are µs
// in Harvest: every query divides by 1000 itself.
//
// QoS is read at page time, nothing is stored: Harvest's qos_workload_labels
// (policy_group per volume, or per LUN when the policy sits on a LUN) and
// qos_policy_fixed_labels (max_throughput / min_throughput as text, like
// "300IOPS" or "100MB/S", or "300IOPS,100MB/S"), with the numeric
// qos_policy_fixed_max_throughput_iops / _mbps when Harvest's QosPolicyFixed
// plugin exports them. A volume_labels qos_policy_group label is read too
// (some templates add it). The throttle delay is the delay center named
// throttle in qos_detail_*_resource_latency.

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

func init() {
	regObj("netapp-volume", objNetAppVolume)
	regObj("netapp-aggr", objNetAppAggr)
	regObj("netapp-node", objNetAppNode)
	regObj("netapp-svm", objNetAppSVM)
}

func naArrayHref(cluster string) string {
	return "/arrays/" + url.PathEscape(cluster) + "?platform=ontap"
}
func naVolHref(cluster, svm, vol string) string {
	return objHref("netapp-volume", "cluster", cluster, "svm", svm, "volume", vol)
}
func naAggrHref(cluster, aggr string) string {
	return objHref("netapp-aggr", "cluster", cluster, "aggr", aggr)
}
func naNodeHref(cluster, node string) string {
	return objHref("netapp-node", "cluster", cluster, "node", node)
}
func naSVMHref(cluster, svm string) string {
	return objHref("netapp-svm", "cluster", cluster, "svm", svm)
}
func dsHref(vc, name string) string { return objHref("datastore", "vc", vc, "name", name) }

// objOne is the sum of a query's series at the page's time (0, false when none answer).
func (s *Server) objOne(ctx context.Context, q string) (float64, bool) {
	if s.Metrics == nil {
		return 0, false
	}
	now := evalAt(ctx)
	ser, err := s.Metrics.QueryRange(ctx, q, now, now, time.Minute)
	if err != nil {
		return 0, false
	}
	var sum float64
	ok := false
	for _, x := range ser {
		if n := len(x.Points); n > 0 && !math.IsNaN(x.Points[n-1][1]) {
			sum += x.Points[n-1][1]
			ok = true
		}
	}
	return sum, ok
}

// objLabels returns the label sets of a query's series at the page's time.
func (s *Server) objLabels(ctx context.Context, q string) []map[string]string {
	if s.Metrics == nil {
		return nil
	}
	now := evalAt(ctx)
	ser, err := s.Metrics.QueryRange(ctx, q, now, now, time.Minute)
	if err != nil {
		return nil
	}
	out := make([]map[string]string, 0, len(ser))
	for _, x := range ser {
		if len(x.Points) > 0 {
			out = append(out, x.Labels)
		}
	}
	return out
}

// naQoSPolicy is one fixed QoS policy group's limits (0: none).
type naQoSPolicy struct {
	Name             string
	MaxIOPS, MaxMBs  float64
	MinIOPS, MinMBs  float64
	MaxText, MinText string
}

func (p naQoSPolicy) maxText() string {
	var parts []string
	if p.MaxIOPS > 0 {
		parts = append(parts, humanNum(p.MaxIOPS)+" IOPS")
	}
	if p.MaxMBs > 0 {
		parts = append(parts, fmt.Sprintf("%.0f MB/s", p.MaxMBs))
	}
	if len(parts) == 0 {
		return "no max"
	}
	return strings.Join(parts, " and ")
}

var reThroughput = regexp.MustCompile(`(?i)([0-9.]+)\s*(iops|[kmgt]?b/s|[kmgt]?bps)`)

// parseThroughput reads ONTAP's throughput text: "300IOPS", "100MB/S", "300IOPS,100MB/S", "INF", "0".
func parseThroughput(s string) (iops, mbs float64) {
	for _, m := range reThroughput.FindAllStringSubmatch(s, -1) {
		v, _ := strconv.ParseFloat(m[1], 64)
		u := strings.ToLower(m[2])
		switch {
		case u == "iops":
			iops = v
		case strings.HasPrefix(u, "k"):
			mbs = v / 1024
		case strings.HasPrefix(u, "g"):
			mbs = v * 1024
		case strings.HasPrefix(u, "t"):
			mbs = v * 1024 * 1024
		case strings.HasPrefix(u, "m"):
			mbs = v
		default:
			mbs = v / 1024 / 1024
		}
	}
	return
}

// naQoS is the QoS of one volume: the policy on the volume, and on its LUNs.
type naQoS struct {
	Volume   string                 // policy group on the volume ("" none)
	LUN      map[string]string      // LUN name -> policy group on it
	Policies map[string]naQoSPolicy // by name
}

// readQoS reads which policy groups sit on a volume (or its LUNs) and their limits.
func (s *Server) readQoS(ctx context.Context, cluster, svm, volume string) naQoS {
	out := naQoS{LUN: map[string]string{}, Policies: map[string]naQoSPolicy{}}
	cl := "cluster=" + strconv.Quote(cluster)
	vol := "volume=" + strconv.Quote(volume)
	for _, l := range s.objLabels(ctx, "last_over_time(qos_workload_labels{"+cl+","+vol+"}[2h])") {
		if sv := orStr(l["svm"], l["vserver"]); sv != "" && sv != svm {
			continue
		}
		pg := l["policy_group"]
		if pg == "" || strings.HasPrefix(pg, "_") || false {
			continue
		}
		lun := l["lun"]
		if lun == "" && l["path"] != "" {
			lun = l["path"][strings.LastIndex(l["path"], "/")+1:]
		}
		if lun != "" {
			out.LUN[lun] = pg
		} else if l["qtree"] == "" && l["file"] == "" {
			out.Volume = pg
		}
	}
	if out.Volume == "" {
		for _, l := range s.objLabels(ctx, "last_over_time(volume_labels"+naExactSel(cluster, svm, vol)+"[2h])") {
			if pg := orStr(l["qos_policy_group"], l["qos_policy_name"]); pg != "" && pg != "none" && pg != "-" {
				out.Volume = pg
			}
		}
	}
	names := []string{}
	if out.Volume != "" {
		names = append(names, out.Volume)
	}
	for _, pg := range out.LUN {
		names = append(names, pg)
	}
	names = uniq(names)
	if len(names) == 0 {
		return out
	}
	sel := "{" + cl + ",policy_group=~" + metricRE(names) + "}"
	for _, l := range s.objLabels(ctx, "last_over_time(qos_policy_fixed_labels"+sel+"[2h])") {
		p := out.Policies[l["policy_group"]]
		p.Name = l["policy_group"]
		p.MaxText, p.MinText = l["max_throughput"], l["min_throughput"]
		p.MaxIOPS, p.MaxMBs = parseThroughput(p.MaxText)
		p.MinIOPS, p.MinMBs = parseThroughput(p.MinText)
		out.Policies[p.Name] = p
	}
	// The numeric limits, where Harvest's plugin sends them, win over the text.
	key := func(l map[string]string) string { return l["policy_group"] }
	for metric, set := range map[string]func(*naQoSPolicy, float64){
		"qos_policy_fixed_max_throughput_iops": func(p *naQoSPolicy, v float64) { p.MaxIOPS = v },
		"qos_policy_fixed_max_throughput_mbps": func(p *naQoSPolicy, v float64) { p.MaxMBs = v },
		"qos_policy_fixed_min_throughput_iops": func(p *naQoSPolicy, v float64) { p.MinIOPS = v },
		"qos_policy_fixed_min_throughput_mbps": func(p *naQoSPolicy, v float64) { p.MinMBs = v },
	} {
		vals, _ := s.instant(ctx, "max by (policy_group) (last_over_time("+metric+sel+"[2h]))", key)
		for pg, v := range vals {
			if pg == "" || v <= 0 || math.IsInf(v, 0) {
				continue
			}
			p := out.Policies[pg]
			p.Name = pg
			set(&p, v)
			out.Policies[pg] = p
		}
	}
	for _, n := range names {
		if _, ok := out.Policies[n]; !ok {
			out.Policies[n] = naQoSPolicy{Name: n}
		}
	}
	return out
}

// naLunRow is one LUN of a volume from the snapshot.
type naLunRow struct {
	Name, NAA string
	Size      int64
	DS        []string // vc/name
	RDMVMs    []string // vc/name
}

func naVolumeLUNs(ctx context.Context, t *topology.Snapshot, cluster, svm, volume string) ([]naLunRow, error) {
	rows, err := t.Rows(ctx, `SELECT o.name AS name, COALESCE(l.naa, '') AS naa, COALESCE(o.size_bytes, 0) AS size
  FROM ontap_luns o LEFT JOIN luns l ON l.id = o.lun_id
 WHERE o.cluster = ? AND o.svm = ? AND o.volume = ? ORDER BY o.name`, cluster, svm, volume)
	if err != nil {
		return nil, err
	}
	out := make([]naLunRow, 0, len(rows))
	byNAA := map[string]int{}
	var naas []any
	for _, r := range rows {
		x := naLunRow{Name: rowStr(r, "name"), NAA: rowStr(r, "naa"), Size: rowInt(r, "size")}
		if x.NAA != "" {
			byNAA[x.NAA] = len(out)
			naas = append(naas, x.NAA)
		}
		out = append(out, x)
	}
	if len(naas) == 0 {
		return out, nil
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(naas)), ",")
	ds, err := t.Rows(ctx, `SELECT dd.naa AS naa, c.name AS vc, d.name AS ds FROM ds_devices dd JOIN datastores d ON d.id = dd.ds_id
  JOIN vcenters c ON c.id = d.vc_id WHERE dd.naa IN (`+ph+`) ORDER BY d.name`, naas...)
	if err == nil {
		for _, r := range ds {
			i := byNAA[rowStr(r, "naa")]
			out[i].DS = append(out[i].DS, rowStr(r, "vc")+"/"+rowStr(r, "ds"))
		}
	}
	rdm, err := t.Rows(ctx, `SELECT l.naa AS naa, c.name AS vc, v.name AS vm FROM luns l JOIN vm_rdms r ON r.lun_id = l.id
  JOIN vms v ON v.id = r.vm_id JOIN vcenters c ON c.id = v.vc_id WHERE l.naa IN (`+ph+`) ORDER BY v.name`, naas...)
	if err == nil {
		for _, r := range rdm {
			i := byNAA[rowStr(r, "naa")]
			out[i].RDMVMs = append(out[i].RDMVMs, rowStr(r, "vc")+"/"+rowStr(r, "vm"))
		}
	}
	return out, nil
}

// splitRef splits "vc/name".
func splitRef(r string) (string, string) {
	a, b, _ := strings.Cut(r, "/")
	return a, b
}

// naVolSpecs are the numbers of one volume (sel from naExactSel).
func naVolSpecs(sel string, qos naQoS) []metricSpec {
	v := func(m string) string { return "max(" + m + sel + ")" }
	iops := metricSpec{Key: "iops", Label: "IOPS", Unit: "iops", Group: "iops",
		Q: "(" + v("volume_total_ops") + " or (" + v("volume_read_ops") + " + " + v("volume_write_ops") + "))"}
	// Bytes per second, read and write apart: a sum in the query is fine for VictoriaMetrics, but each
	// tile is one series so the page's own unit scaling (Scale) does the MB.
	mbs := metricSpec{Key: "rmbps", Label: "Read MB/s", Unit: "MB/s", Group: "mbps", Total: true, Q: v("volume_read_data"), Scale: 1.0 / 1048576}
	wmbs := metricSpec{Key: "wmbps", Label: "Write MB/s", Unit: "MB/s", Group: "mbps", Total: true, Q: v("volume_write_data"), Scale: 1.0 / 1048576}
	if pg := qos.Policies[qos.Volume]; qos.Volume != "" {
		if pg.MaxIOPS > 0 {
			iops.Limit, iops.LimitLabel = pg.MaxIOPS, "QoS max"
		}
		if pg.MaxMBs > 0 { // the max covers read and write together: shown on both
			mbs.Limit, mbs.LimitLabel = pg.MaxMBs, "QoS max (read + write)"
			wmbs.Limit, wmbs.LimitLabel = pg.MaxMBs, "QoS max (read + write)"
		}
	}
	return []metricSpec{
		{Key: "lat", Label: "Latency", Unit: "ms", Group: "latency", Q: v("volume_avg_latency") + " / 1000", Warn: 5, Bad: 20},
		{Key: "wlat", Label: "Write latency", Unit: "ms", Group: "latency", Total: true, Q: v("volume_write_latency") + " / 1000", Warn: 5, Bad: 20},
		{Key: "rlat", Label: "Read latency", Unit: "ms", Group: "latency", Total: true, Q: v("volume_read_latency") + " / 1000", Warn: 5, Bad: 20},
		iops,
		{Key: "riops", Label: "Read IOPS", Unit: "iops", Group: "iops", Total: true, Q: v("volume_read_ops")},
		{Key: "wiops", Label: "Write IOPS", Unit: "iops", Group: "iops", Total: true, Q: v("volume_write_ops")},
		mbs, wmbs,
		{Key: "throttle", Label: "Waiting in QoS (throttle)", Unit: "ms", Group: "qos", Warn: 0.5, Bad: 2,
			Q:    `max(avg_over_time({__name__=~"qos_detail_resource_latency|qos_detail_volume_resource_latency",` + strings.TrimPrefix(strings.Split(sel, " or ")[0], "{") + `,resource=~"(?i)throttle"}[5m])) / 1000`,
			Note: "time ONTAP holds each I/O back on purpose to keep it under its QoS max"},
	}
}

// naTotalSpecs are the Totals row of a set of ONTAP volumes (an aggregate's,
// a node's, a cluster's): read and write IOPS and MB/s summed, read and write
// latency weighted by each volume's read or write IOPS (a busy slow volume
// counts, an idle slow one does not). sel picks the volumes.
func naTotalSpecs(sel string) []metricSpec {
	by := func(m string) string { return "max by (svm, vserver, volume) (" + m + sel + ")" }
	sum := func(m string) string { return "sum(" + by(m) + ")" }
	return []metricSpec{
		{Key: "t_riops", Label: "Read IOPS", Unit: "iops", Group: "iops", Total: true, Q: sum("volume_read_ops")},
		{Key: "t_wiops", Label: "Write IOPS", Unit: "iops", Group: "iops", Total: true, Q: sum("volume_write_ops")},
		{Key: "t_rmbps", Label: "Read MB/s", Unit: "MB/s", Group: "mbps", Total: true, Q: sum("volume_read_data"), Scale: 1.0 / 1048576},
		{Key: "t_wmbps", Label: "Write MB/s", Unit: "MB/s", Group: "mbps", Total: true, Q: sum("volume_write_data"), Scale: 1.0 / 1048576},
		{Key: "t_rlat", Label: "Read latency", Unit: "ms", Group: "latency", Total: true, Warn: 5, Bad: 20,
			Q: "(" + wavgQ(by("volume_read_latency"), by("volume_read_ops")) + ") / 1000"},
		{Key: "t_wlat", Label: "Write latency", Unit: "ms", Group: "latency", Total: true, Warn: 5, Bad: 20,
			Q: "(" + wavgQ(by("volume_write_latency"), by("volume_write_ops")) + ") / 1000"},
	}
}

// growthText is a growth a day in words: "+1.2 TB a day (90 days)".
func growthText(perDay float64, window string) string {
	switch {
	case perDay >= 1<<30:
		return "+" + objBytes(perDay) + " a day (" + window + ")"
	case perDay <= -(1 << 30):
		return "-" + objBytes(-perDay) + " a day (" + window + ")"
	}
	return "flat (" + window + ")"
}

func metricOf(ms []ObjMetric, key string) *ObjMetric {
	for i := range ms {
		if ms[i].Key == key {
			return &ms[i]
		}
	}
	return nil
}

func objNetAppVolume(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	cluster, svm, volume := q.Get("cluster"), q.Get("svm"), q.Get("volume")
	if cluster == "" || volume == "" {
		return nil, objBad("cluster and volume are needed")
	}
	rows, err := t.Rows(ctx, `SELECT svm, name, COALESCE(aggr,'') AS aggr, COALESCE(node,'') AS node, COALESCE(type,'') AS type, COALESCE(size_bytes,0) AS size
  FROM ontap_volumes WHERE cluster = ? AND name = ? AND (? = '' OR svm = ?)`, cluster, volume, svm, svm)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errObjNotFound
	}
	r := rows[0]
	svm = rowStr(r, "svm")
	aggr, node := rowStr(r, "aggr"), rowStr(r, "node")
	p := &ObjPage{Kind: "netapp-volume", KindLabel: "NetApp volume", Name: volume,
		Sub: fmt.Sprintf("SVM %s on NetApp %s", svm, cluster)}
	p.Up = []ObjLink{{Kind: "NetApp", Name: cluster, Href: naArrayHref(cluster)}}
	if node != "" {
		p.Up = append(p.Up, ObjLink{Kind: "Node", Name: node, Href: naNodeHref(cluster, node)})
	}
	if aggr != "" {
		p.Up = append(p.Up, ObjLink{Kind: "Aggregate", Name: aggr, Href: naAggrHref(cluster, aggr)})
	}
	p.Up = append(p.Up, ObjLink{Kind: "SVM", Name: svm, Href: naSVMHref(cluster, svm)})
	luns, err := naVolumeLUNs(ctx, t, cluster, svm, volume)
	if err != nil {
		return nil, err
	}
	sel := naExactSel(cluster, svm, "volume="+strconv.Quote(volume))
	qos := s.readQoS(ctx, cluster, svm, volume)
	p.Metrics = s.objMetrics(ctx, naVolSpecs(sel, qos), rng)
	ioSize := func(bk, ok string) string { // KB per I/O now, from the tiles
		b, o := metricOf(p.Metrics, bk), metricOf(p.Metrics, ok)
		if b == nil || o == nil || b.Now == nil || o.Now == nil || *o.Now < 1 {
			return "–"
		}
		return fmt.Sprintf("%.0f KB", *b.Now*1024 / *o.Now)
	}

	// Space and properties.
	one := func(m string) (float64, bool) { return s.objOne(ctx, "max(last_over_time("+m+sel+"[2h]))") }
	size, hasSize := one("volume_size")
	if !hasSize {
		size = rowFloat(r, "size")
	}
	used, hasUsed := one("volume_size_used")
	add := func(label, value, tone, title string) {
		p.Facts = append(p.Facts, ObjFact{Label: label, Value: value, Tone: tone, Title: title})
	}
	add("Type", orStr(rowStr(r, "type"), "rw"), "", "")
	if r, w := ioSize("rmbps", "riops"), ioSize("wmbps", "wiops"); r != "–" || w != "–" {
		add("Average I/O size", "read "+r+", write "+w, "", "bytes per second divided by I/O per second, now")
	}
	if aggr != "" {
		p.Facts = append(p.Facts, ObjFact{Label: "Aggregate", Value: aggr, Href: naAggrHref(cluster, aggr)})
	}
	if node != "" {
		p.Facts = append(p.Facts, ObjFact{Label: "Node", Value: node, Href: naNodeHref(cluster, node)})
	}
	if size > 0 {
		add("Size", objBytes(size), "", "volume_size")
	}
	fullPct := 0.0
	if hasUsed && size > 0 {
		fullPct = used / size * 100
		tone := ""
		if fullPct >= 95 {
			tone = "crit"
		} else if fullPct >= 85 {
			tone = "warn"
		}
		add("Used", fmt.Sprintf("%s (%.0f%%)", objBytes(used), fullPct), tone, "volume_size_used")
	}
	if v, ok := one("volume_snapshot_reserve_percent"); ok {
		add("Snapshot reserve", fmt.Sprintf("%.0f%%", v), "", "")
	}
	snapUsed, hasSnap := one("volume_snapshots_size_used")
	if hasSnap {
		add("Snapshots use", objBytes(snapUsed), "", "")
	}
	if v, ok := one("volume_snapshot_count"); ok {
		add("Snapshots", fmt.Sprintf("%.0f", v), "", "")
	}
	if v, ok := one("volume_autosize_maximum_size"); ok && v > 0 {
		add("Autosize up to", objBytes(v), "", "")
	}
	if v, ok := one("volume_sis_total_saved_percent"); ok {
		add("Efficiency saves", fmt.Sprintf("%.0f%%", v), "", "deduplication and compression")
	}
	// QoS facts.
	switch {
	case qos.Volume != "":
		pg := qos.Policies[qos.Volume]
		add("QoS policy (on the volume)", qos.Volume, "", "")
		add("QoS max", pg.maxText(), "", orStr(pg.MaxText, "qos_policy_fixed_max_throughput_*"))
		if txt, tone, ok := qosUseText(p.Metrics, pg); ok {
			add("QoS use", txt, tone, "The volume's IOPS and MB/s now (15 minutes) against its policy's max. A shared policy's max covers every volume in it together.")
		}
		if pg.MinIOPS > 0 || pg.MinMBs > 0 {
			add("QoS min", (naQoSPolicy{MaxIOPS: pg.MinIOPS, MaxMBs: pg.MinMBs}).maxText(), "", "")
		}
	case len(qos.LUN) > 0:
		names := []string{}
		for l, pg := range qos.LUN {
			names = append(names, fmt.Sprintf("%s: %s (%s)", l, pg, qos.Policies[pg].maxText()))
		}
		sort.Strings(names)
		add("QoS policy (on its LUNs)", strings.Join(names, "; "), "", "")
	default:
		add("QoS policy", "none read", "", "No qos_workload_labels for it in Harvest: no policy, or Harvest's QoS templates are off")
	}

	// LUN numbers.
	var lunNames []string
	for _, l := range luns {
		lunNames = append(lunNames, l.Name)
	}
	lunIO, lunW, lunR := map[string]float64{}, map[string]float64{}, map[string]float64{}
	var lunNorm map[string]float64
	var lunRose map[string]time.Time
	if len(lunNames) > 0 && s.Metrics != nil {
		ls := naLUNSel([]string{cluster}, []string{volume}, lunNames)
		by := "max by (" + naLUNBy + ") "
		parallel(
			func() { lunNorm, lunRose = s.naLUNNormRose(ctx, ls, rng) }, // vs normal and "Rose at" (obj_netapp_disks.go)
			func() {
				lunIO, _ = s.instantMax(ctx, by+naOps(func(m string) string { return "avg_over_time(" + m + ls + "[15m])" }), naLUNKey)
			},
			func() {
				lunW, _ = s.instantMax(ctx, by+latAlt("lun_avg_write_latency", func(m string) string { return "avg_over_time(" + m + ls + "[15m])" })+" / 1000", naLUNKey)
			},
			func() {
				lunR, _ = s.instantMax(ctx, by+latAlt("lun_avg_read_latency", func(m string) string { return "avg_over_time(" + m + ls + "[15m])" })+" / 1000", naLUNKey)
			},
		)
	}
	lk := func(lun string) string { return naKeyStr(cluster, svm, volume, lun) }
	lt := ObjTable{Key: "luns", Title: "LUNs in this volume", Total: len(luns), Open: true,
		Note: "IOPS and latency are each LUN's own (Harvest, 15-minute average).",
		Cols: []ObjCol{{Key: "lun", Label: "LUN"}, {Key: "used", Label: "Used by"}, {Key: "size", Label: "Size", Unit: "bytes"},
			{Key: "iops", Label: "IOPS", Unit: "iops"}, {Key: "w", Label: "Write latency", Unit: "ms"}, {Key: "r", Label: "Read latency", Unit: "ms"},
			{Key: "qos", Label: "QoS"}, {Key: "x", Label: "IOPS vs normal", Unit: "x", Title: "IOPS now (15 minutes) against the LUN's median of 7 days"},
			{Key: "rose", Label: "Rose at", Title: "The first 5 minutes in the window at 1.5 times its median or more (and at least 500 IOPS over it)"}}}
	var naas []string
	for _, l := range luns {
		name := cText(l.Name)
		if l.NAA != "" {
			name = cLink(l.Name, "/luns/"+url.PathEscape(l.NAA))
			naas = append(naas, l.NAA)
		}
		var by []string
		for _, d := range l.DS {
			_, n := splitRef(d)
			by = append(by, "datastore "+n)
		}
		for _, v := range l.RDMVMs {
			_, n := splitRef(v)
			by = append(by, "RDM of "+n)
		}
		usedBy := cText(strings.Join(by, ", "))
		switch {
		case len(l.DS) == 1 && len(l.RDMVMs) == 0:
			vc, n := splitRef(l.DS[0])
			usedBy = cLink("datastore "+n, dsHref(vc, n))
		case len(l.DS) == 0 && len(l.RDMVMs) == 1:
			vc, n := splitRef(l.RDMVMs[0])
			usedBy = cLink("RDM of "+n, vmHref(vc, n))
		case len(by) == 0 && l.NAA == "":
			usedBy = ObjCell{Text: "no host sees it", Hint: "No ESXi device matches its serial"}
		case len(by) == 0:
			usedBy = cText("no VM")
		}
		row := ObjRow{Cells: []ObjCell{name, usedBy, cNum(float64(l.Size))}}
		row.Cells = append(row.Cells, cOpt(lunIO, lk(l.Name)), latCell(lunW, lk(l.Name)), latCell(lunR, lk(l.Name)))
		qc := ObjCell{}
		if pg, ok := qos.LUN[l.Name]; ok {
			pol := qos.Policies[pg]
			qc = cText(pg + " max " + pol.maxText())
			if io, ok := lunIO[lk(l.Name)]; ok && pol.MaxIOPS > 0 && io >= 0.95*pol.MaxIOPS {
				qc.Tone, row.Tone = "crit", "crit"
				qc.Text = fmt.Sprintf("%s: at its max %s", pg, pol.maxText())
				p.Problems = append(p.Problems, ObjLine{Tone: "crit",
					Text: fmt.Sprintf("LUN %s is at its QoS limit of %s (policy %s): ONTAP holds its I/O back (throttled)", l.Name, pol.maxText(), pg),
					Href: "/luns/" + url.PathEscape(l.NAA), LinkText: "Open the LUN"})
			}
		}
		row.Cells = append(row.Cells, qc, lunXCell(lunIO, lunNorm, lk(l.Name)), lunRoseCell(lunRose, lk(l.Name)))
		lt.Rows = append(lt.Rows, row)
	}
	lt.Rows = objTop(lt.Rows, 3, 0)
	if len(lunRose) == 0 { // an empty column is noise
		lt = dropObjCol(lt, "rose")
	}

	// Problems from the numbers.
	iops, thr, lat := metricOf(p.Metrics, "iops"), metricOf(p.Metrics, "throttle"), metricOf(p.Metrics, "lat")
	if qos.Volume != "" && iops != nil && iops.Now != nil && iops.Limit != nil && *iops.Now >= 0.95**iops.Limit {
		t := fmt.Sprintf("%s is at its QoS limit of %s IOPS (policy %s): ONTAP holds its I/O back on purpose (throttled)", volume, humanNum(*iops.Limit), qos.Volume)
		if thr != nil && thr.Now != nil && *thr.Now >= 0.1 {
			t += fmt.Sprintf(", %s of each I/O is spent waiting in QoS", fmtUnit(*thr.Now, "ms"))
		}
		p.Problems = append(p.Problems, ObjLine{Tone: "crit", Text: t})
	} else if rm, wm := metricOf(p.Metrics, "rmbps"), metricOf(p.Metrics, "wmbps"); qos.Volume != "" && rm != nil && wm != nil && rm.Now != nil && wm.Now != nil && rm.Limit != nil && *rm.Now+*wm.Now >= 0.95**rm.Limit {
		p.Problems = append(p.Problems, ObjLine{Tone: "crit", Text: fmt.Sprintf("%s is at its QoS limit of %.0f MB/s (policy %s): ONTAP holds its I/O back (throttled)", volume, *rm.Limit, qos.Volume)})
	} else if thr != nil && thr.Now != nil && thr.Tone != "ok" && thr.Tone != "" {
		share := ""
		if lat != nil && lat.Now != nil && *lat.Now > 0 {
			share = fmt.Sprintf(" (%.0f%% of its latency)", math.Min(100, *thr.Now / *lat.Now * 100))
		}
		why := "a QoS policy caps it"
		if qos.Volume == "" && len(qos.LUN) == 0 {
			why = "a QoS policy caps it (SANset reads no policy name: Harvest's QoS templates may be off)"
		}
		p.Problems = append(p.Problems, ObjLine{Tone: thr.Tone, Text: fmt.Sprintf("ONTAP holds %s's I/O back on purpose: %s of each I/O waits in its QoS limit (throttle)%s. %s", volume, fmtUnit(*thr.Now, "ms"), share, upperFirst(why))})
	}
	if fullPct >= 85 {
		tone := "warn"
		if fullPct >= 95 {
			tone = "crit"
		}
		p.Problems = append(p.Problems, ObjLine{Tone: tone, Text: fmt.Sprintf("%s is %.0f%% full", volume, fullPct)})
	}
	if lat != nil && lat.Now != nil && (lat.Tone == "crit" || lat.Tone == "warn") && (thr == nil || thr.Tone == "ok" || thr.Tone == "") {
		p.Problems = append(p.Problems, ObjLine{Tone: lat.Tone, Text: fmt.Sprintf("Latency is %s%s", fmtUnit(*lat.Now, "ms"), noteSuffix(*lat))})
	}
	// Far busier than its usual: it may be the noisy neighbour of its aggregate.
	busy := -1
	if iops != nil && iops.Now != nil && iops.Normal != nil && *iops.Normal > 0 && *iops.Now >= naNeighbourX**iops.Normal && *iops.Now-*iops.Normal >= naNeighbourMore &&
		(iops.Limit == nil || *iops.Now < 0.95**iops.Limit) {
		t := fmt.Sprintf("%s does %s IOPS, %.1f times its normal of %s: it loads the disks and CPU it shares with every volume on aggregate %s",
			volume, humanNum(*iops.Now), *iops.Now / *iops.Normal, humanNum(*iops.Normal), cmpOr(aggr, "its aggregate"))
		busy = len(p.Problems)
		p.Problems = append(p.Problems, ObjLine{Tone: "warn", Text: t, Href: naAggrHref(cluster, aggr), LinkText: "Open the aggregate"})
	}
	// The aggregate it sits on.
	if aggr != "" {
		if h, ok := s.naHeadUsed(ctx, "aggr", "{cluster="+strconv.Quote(cluster)+",aggr="+strconv.Quote(aggr)+"}", "aggr")[aggr]; ok && h >= 85 {
			tone := "warn"
			if h >= 100 {
				tone = "crit"
			}
			p.Problems = append(p.Problems, ObjLine{Tone: tone, Text: fmt.Sprintf("Its aggregate %s is at %.0f%% of its optimal point: every volume on it slows", aggr, h),
				Href: naAggrHref(cluster, aggr), LinkText: "Open the aggregate"})
		}
	}
	sort.SliceStable(p.Problems, func(i, j int) bool { return toneRank(p.Problems[i].Tone) < toneRank(p.Problems[j].Tone) })

	p.Tables = append(p.Tables, lt)
	// NVMe namespaces in it (Harvest namespace_labels, already exported) and
	// the OpenShift claims on it (Trident): an NVMe volume has no LUN, and
	// "LUNs: none" alone read as unused (WP8 F61).
	if len(luns) == 0 {
		nst := s.naVolumeNamespaces(ctx, cluster, svm, volume)
		users := objOCPUsers(ctx, t, "p.ontap_volume = ?", volume)
		if nst.Total > 0 || users.Total > 0 {
			lt.Note = "No LUN: its storage is NVMe namespaces (below)."
			if users.Total > 0 {
				lt.Note = fmt.Sprintf("No LUN: its storage is NVMe namespaces or a Trident LUN used by %d OpenShift claims (Used by OpenShift).", users.Total)
			}
			lt.Open = false
			p.Tables[len(p.Tables)-1] = lt
		}
		if nst.Total > 0 {
			p.Tables = append(p.Tables, nst)
		}
		if users.Total > 0 {
			p.Tables = append(p.Tables, users)
			if len(users.Rows) > 0 {
				p.Facts = append(p.Facts, ObjFact{Label: "Used by", Value: "OpenShift claim " + users.Rows[0].Cells[0].Text, Href: users.Rows[0].Cells[0].Href})
			}
		}
	}
	// Datastores on its LUNs.
	dst := ObjTable{Key: "datastores", Title: "Datastores on it", Cols: []ObjCol{{Key: "ds", Label: "Datastore"}, {Key: "vc", Label: "vCenter"}, {Key: "lun", Label: "On LUN"}}}
	for _, l := range luns {
		for _, d := range l.DS {
			vc, n := splitRef(d)
			dst.Rows = append(dst.Rows, ObjRow{Cells: []ObjCell{cLink(n, dsHref(vc, n)), cText(vc), cLink(l.Name, "/luns/"+url.PathEscape(l.NAA))}})
		}
	}
	dst.Total, dst.Open = len(dst.Rows), len(dst.Rows) > 0
	p.Tables = append(p.Tables, dst)
	if vms, err := vmsOnDevices(ctx, t, naas); err == nil {
		vio, vok := metricNow(p.Metrics, "iops")
		vt := s.objTopVMsOn(ctx, t, vms, naas, vio, vok, "")
		p.Tables = append(p.Tables, vt)
		if busy >= 0 && len(vt.Rows) > 0 && len(vt.Rows[0].Cells) > 0 { // name the VM behind the jump
			for i := range p.Problems {
				if strings.HasPrefix(p.Problems[i].Text, volume+" does ") {
					p.Problems[i].Text += fmt.Sprintf(". Busiest VM on it: %s", vt.Rows[0].Cells[0].Text)
					p.Problems[i].Href, p.Problems[i].LinkText = vt.Rows[0].Cells[0].Href, "Open "+vt.Rows[0].Cells[0].Text
				}
			}
		}
	}
	p.Actions = []ObjLink{{Name: "Its LUNs in the LUN list", Href: "/luns?array=" + url.QueryEscape(cluster) + "&q=" + url.QueryEscape(svm+"/"+volume+"/")}}
	if aggr != "" {
		p.Actions = append(p.Actions, ObjLink{Name: "Its aggregate", Href: naAggrHref(cluster, aggr)})
	}
	p.Notes = []string{
		"Volume numbers are Harvest's Volume perf object; a Harvest without it shows the LUN table only.",
		"The QoS policy is read from Harvest's qos_workload_labels and qos_policy_fixed_labels; adaptive QoS policies are not read.",
	}
	p.Verdict = naVerdict(p, fmt.Sprintf("%s looks normal: no QoS limit reached, latency near its usual, space fine.", volume))
	return p, nil
}

// latCell is a latency cell (ms) with a tone.
func latCell(m map[string]float64, k string) ObjCell {
	v, ok := m[k]
	if !ok {
		return ObjCell{}
	}
	c := cNum(v)
	switch {
	case v >= 20:
		c.Tone = "crit"
	case v >= 5:
		c.Tone = "warn"
	}
	return c
}

// naVerdict: the problems speak first; without any, the numbers' default verdict.
func naVerdict(p *ObjPage, normal string) ObjVerdict {
	var lines []ObjLine
	for _, pr := range p.Problems {
		if pr.Tone == "crit" || pr.Tone == "warn" {
			lines = append(lines, pr)
		}
	}
	if len(lines) == 0 {
		v := objVerdictFrom(p)
		if v.Tone == "ok" {
			v.Title = normal
		}
		return v
	}
	v := ObjVerdict{Tone: lines[0].Tone, Lines: lines}
	if v.Tone == "crit" {
		v.Title = "Not normal: " + strings.TrimSuffix(lines[0].Text, ".") + "."
	} else {
		v.Title = "Worth a look: " + strings.TrimSuffix(lines[0].Text, ".") + "."
	}
	if len(lines) == 1 {
		v.Lines = nil
		if lines[0].Href != "" {
			v.Lines = lines
		}
	}
	return v
}

// naVolRow is a volume of an aggregate or node from the snapshot.
type naVolRow struct{ SVM, Name, Aggr, Node string }

func objNetAppAggr(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	cluster, aggr := q.Get("cluster"), q.Get("aggr")
	if cluster == "" || aggr == "" {
		return nil, objBad("cluster and aggr are needed")
	}
	rows, err := t.Rows(ctx, `SELECT svm, name, COALESCE(node,'') AS node FROM ontap_volumes WHERE cluster = ? AND aggr = ? ORDER BY svm, name`, cluster, aggr)
	if err != nil {
		return nil, err
	}
	var vols []naVolRow
	node := q.Get("node")
	for _, r := range rows {
		vols = append(vols, naVolRow{SVM: rowStr(r, "svm"), Name: rowStr(r, "name"), Aggr: aggr, Node: rowStr(r, "node")})
		if node == "" {
			node = rowStr(r, "node")
		}
	}
	al := "{cluster=" + strconv.Quote(cluster) + ",aggr=" + strconv.Quote(aggr) + "}"
	if len(vols) == 0 {
		if _, ok := s.objOne(ctx, "max(last_over_time(aggr_space_total"+al+"[2h]))"); !ok {
			return nil, errObjNotFound
		}
	}
	p := &ObjPage{Kind: "netapp-aggr", KindLabel: "NetApp aggregate", Name: aggr, Sub: fmt.Sprintf("On NetApp %s, %d volumes", cluster, len(vols))}
	p.Up = []ObjLink{{Kind: "NetApp", Name: cluster, Href: naArrayHref(cluster)}}
	if node != "" {
		p.Up = append(p.Up, ObjLink{Kind: "Node", Name: node, Href: naNodeHref(cluster, node)})
		p.Facts = append(p.Facts, ObjFact{Label: "Node", Value: node, Href: naNodeHref(cluster, node)})
	}
	volNames := make([]string, 0, len(vols))
	for _, v := range vols {
		volNames = append(volNames, v.Name)
	}
	vsel := "{cluster=" + strconv.Quote(cluster) + ",volume=~" + metricRE(uniq(append([]string(nil), volNames...))) + "}"
	specs := []metricSpec{
		{Key: "headroom", Label: "Aggregate headroom used", Unit: "%", Group: "busy", Warn: 85, Bad: 100,
			Q: "max(headroom_aggr_current_utilization" + al + ")", Of: "max(headroom_aggr_optimal_point_utilization" + al + ")", // % of the optimal point, as the node's
			Note: "100% is the optimal point: past it latency climbs faster than throughput"},
		{Key: "disk", Label: "Disk busy (average)", Unit: "%", Group: "busy", Warn: naDiskWarn, Bad: naDiskBad, Q: "max(aggr_disk_busy" + al + ")"},
		{Key: "diskmax", Label: "Busiest disk", Unit: "%", Group: "busy", Warn: naDiskMaxWarn, Bad: naDiskMax, Q: "max(aggr_disk_max_busy" + al + ")"},
	}
	if tot, ok := s.objOne(ctx, "max(last_over_time(aggr_space_total"+al+"[2h]))"); ok && tot > 0 {
		specs = append(specs, metricSpec{Key: "used", Label: "Space used", Unit: "bytes", Group: "space", NoNormal: true,
			Q: "max(aggr_space_used" + al + ")", Limit: tot, LimitLabel: "size"})
	}
	if len(vols) > 0 {
		specs = append(specs,
			metricSpec{Key: "iops", Label: "IOPS of its volumes", Unit: "iops", Group: "iops",
				Q: "sum(max by (svm, vserver, volume) (volume_total_ops" + vsel + "))"},
			naWorstWriteSpec(s, cluster, vsel, nil),
			metricSpec{Key: "lat", Label: "Worst volume latency (reads and writes)", Unit: "ms", Group: "latency", Warn: 5, Bad: 20,
				Q: "max(volume_avg_latency" + vsel + ") / 1000"})
		specs = append(specs, naTotalSpecs(vsel)...)
	}
	if node != "" {
		nl := "{cluster=" + strconv.Quote(cluster) + ",node=" + strconv.Quote(node) + "}"
		specs = append(specs,
			metricSpec{Key: "cp", Label: "Time in consistency points (node)", Unit: "%", Group: "cp", Warn: 80, Bad: 95, Q: "max(wafl_total_cp_util" + nl + ")"},
			metricSpec{Key: "b2b", Label: "Back-to-back CPs (node, per minute)", Unit: "/min", Group: "b2b", Warn: 2, Bad: 10,
				Note: "consistency points that started before the last one was on disk: writes wait",
				Q:    `sum(wafl_cp_count{cluster=` + strconv.Quote(cluster) + `,node=` + strconv.Quote(node) + `,metric=~".*back_to_back.*"})`})
	}
	metricsWait := s.objMetricsGo(ctx, specs, rng) // read while the tables below load
	p.Capacity = objCapacityOf(s.objCapPool("ontap", cluster, aggr))
	if c := p.Capacity; c != nil && c.PerDay != nil {
		p.Facts = append(p.Facts, ObjFact{Label: "Growth", Value: growthText(*c.PerDay, c.Window)})
	}
	if c := p.Capacity; c != nil && c.DaysLeft != nil {
		p.Facts = append(p.Facts, ObjFact{Label: "Full in", Value: fmt.Sprintf("%.0f days", *c.DaysLeft), Tone: c.Tone})
	}
	if tot, ok := s.objOne(ctx, "max(last_over_time(aggr_space_total"+al+"[2h]))"); ok {
		p.Facts = append(p.Facts, ObjFact{Label: "Size", Value: objBytes(tot)})
		if u, ok := s.objOne(ctx, "max(last_over_time(aggr_space_used"+al+"[2h]))"); ok {
			p.Facts = append(p.Facts, ObjFact{Label: "Free", Value: objBytes(tot - u)})
		}
	}

	// Volumes on it, busiest first, with who rose against its normal (noisy neighbours).
	type vstat struct{ now, norm, lat float64 }
	st := map[string]*vstat{}
	rose := map[string]time.Time{}
	var wlat map[string]float64 // svm/volume: write latency of its LUNs, the array page's series
	if len(vols) > 0 && s.Metrics != nil {
		key := func(l map[string]string) string { return orStr(l["svm"], l["vserver"]) + "/" + l["volume"] }
		var now, norm, lat map[string]float64
		end := evalAt(ctx)
		parallel(
			func() {
				wlat, _ = s.instantMax(ctx, naWorstWriteQ(vsel, "15m"), key)
			},
			func() {
				now, _ = s.instantMax(ctx, "max by (svm, vserver, volume) (avg_over_time(volume_total_ops"+vsel+"[15m]))", key)
			},
			func() {
				norm, _ = s.instantMax(ctx, "max by (svm, vserver, volume) (quantile_over_time(0.5, volume_total_ops"+vsel+"[7d]))", key)
			},
			func() {
				lat, _ = s.instantMax(ctx, "max by (svm, vserver, volume) (avg_over_time(volume_avg_latency"+vsel+"[15m])) / 1000", key)
			},
			func() {
				// When each volume rose: the first sample at twice its range median.
				ser, err := s.Metrics.QueryRange(ctx, "max by (svm, vserver, volume) (volume_total_ops"+vsel+")", end.Add(-min(rng, 6*time.Hour)), end, 5*time.Minute)
				if err != nil {
					return
				}
				for _, x := range ser {
					pts := mergeSeries([]Series{x}, 1)
					m := objMedian(pts)
					if m == nil || *m <= 0 {
						continue
					}
					for _, pt := range pts {
						if pt[1] >= 2**m && pt[1]-*m >= 500 {
							rose[key(x.Labels)] = time.Unix(int64(pt[0]), 0)
							break
						}
					}
				}
			},
		)
		for k, v := range now {
			st[k] = &vstat{now: v, norm: norm[k], lat: lat[k]}
		}
	}
	vt := ObjTable{Key: "volumes", Title: "Volumes on it, slowest first", Total: len(vols), Open: true,
		Note: "IOPS now (15 minutes) against each volume's normal (median of 7 days). A volume far over its normal that rose first is the likely noisy neighbour.",
		Cols: []ObjCol{{Key: "vol", Label: "Volume"}, {Key: "svm", Label: "SVM"}, {Key: "iops", Label: "IOPS", Unit: "iops"},
			{Key: "x", Label: "vs its normal", Unit: "x"}, {Key: "rose", Label: "Rose at"}, {Key: "lat", Label: "Latency (reads and writes)", Unit: "ms"},
			{Key: "wlat", Label: "Write latency", Unit: "ms", Title: "Its LUNs' write latency, 15-minute average: the number the array page lists volumes by"}}}
	type noisy struct {
		v naVolRow
		x float64
		t time.Time
	}
	var suspects []noisy
	for _, v := range vols {
		row := ObjRow{Cells: []ObjCell{cLink(v.Name, naVolHref(cluster, v.SVM, v.Name)), cLink(v.SVM, naSVMHref(cluster, v.SVM))}}
		x := st[v.SVM+"/"+v.Name]
		wc := ObjCell{}
		if w, ok := wlat[v.SVM+"/"+v.Name]; ok {
			wc = latCell(map[string]float64{"": w}, "")
		}
		if x == nil {
			row.Cells = append(row.Cells, ObjCell{}, ObjCell{}, ObjCell{}, ObjCell{}, wc)
		} else {
			xc := ObjCell{}
			if x.norm >= 1 {
				r := x.now / x.norm
				xc = cNum(r)
				if r >= naNeighbourX && x.now-x.norm >= naNeighbourMore {
					xc.Tone, row.Tone = "crit", "crit"
					suspects = append(suspects, noisy{v, r, rose[v.SVM+"/"+v.Name]})
				} else if r >= 1.5 {
					xc.Tone = "warn"
				}
			}
			rc := ObjCell{}
			if at, ok := rose[v.SVM+"/"+v.Name]; ok {
				rc = cText(at.Local().Format("15:04"))
			}
			row.Cells = append(row.Cells, cNum(x.now), xc, rc, latCell(map[string]float64{"": x.lat}, ""), wc)
		}
		vt.Rows = append(vt.Rows, row)
	}
	// Slowest first (UX audit F60): the verdict names the worst volume latency, so that volume is row one, not
	// row 26 behind "Show all"; a noisy neighbour is still red, and the column sorts by IOPS on a click.
	vt.Rows = objTop(objTop(vt.Rows, 2, 0), 5, 0)
	// "Rose at" only when a volume rose in the window: an empty column is noise.
	if len(rose) == 0 {
		vt = dropObjCol(vt, "rose")
	}
	sort.Slice(suspects, func(i, j int) bool {
		if suspects[i].t.IsZero() != suspects[j].t.IsZero() {
			return !suspects[i].t.IsZero()
		}
		if !suspects[i].t.Equal(suspects[j].t) {
			return suspects[i].t.Before(suspects[j].t)
		}
		return suspects[i].x > suspects[j].x
	})

	// LUNs of its volumes, and the VMs on them.
	var naas []string
	if len(vols) > 0 {
		lr, err := t.Rows(ctx, `SELECT o.svm AS svm, o.volume AS volume, o.name AS name, COALESCE(l.naa,'') AS naa FROM ontap_luns o
  JOIN ontap_volumes v ON v.cluster = o.cluster AND v.svm = o.svm AND v.name = o.volume LEFT JOIN luns l ON l.id = o.lun_id
 WHERE o.cluster = ? AND v.aggr = ? ORDER BY o.volume, o.name`, cluster, aggr)
		if err == nil {
			ltb := ObjTable{Key: "luns", Title: "LUNs on it", Total: len(lr), Cols: []ObjCol{{Key: "lun", Label: "LUN"}, {Key: "vol", Label: "Volume"}}}
			for _, r := range lr {
				c := cText(rowStr(r, "name"))
				if n := rowStr(r, "naa"); n != "" {
					c = cLink(rowStr(r, "name"), "/luns/"+url.PathEscape(n))
					naas = append(naas, n)
				}
				ltb.Rows = append(ltb.Rows, ObjRow{Cells: []ObjCell{c, cLink(rowStr(r, "volume"), naVolHref(cluster, rowStr(r, "svm"), rowStr(r, "volume")))}})
			}
			if len(ltb.Rows) > 500 {
				ltb.Rows = ltb.Rows[:500]
			}
			defer func() { p.Tables = append(p.Tables, ltb) }()
		}
	}
	p.Metrics = metricsWait()
	var topVMs ObjTable
	if vms, err := vmsOnDevices(ctx, t, naas); err == nil && len(vms) > 0 {
		aio, aok := metricNow(p.Metrics, "iops")
		topVMs = s.objTopVMsOn(ctx, t, vms, naas, aio, aok, "Every VM with a disk on a LUN of this aggregate, busiest on it first: a VM far over its normal is the likely source of the load. IOPS on it is an estimate (the VM's whole load split over its devices); VM IOPS is the VM's whole load, all its disks.")
	}

	// Problems.
	hd, disk, used := metricOf(p.Metrics, "headroom"), metricOf(p.Metrics, "disk"), metricOf(p.Metrics, "used")
	if hd != nil && hd.Now != nil && (hd.Tone == "crit" || hd.Tone == "warn") {
		p.Problems = append(p.Problems, ObjLine{Tone: hd.Tone, Text: fmt.Sprintf("Aggregate headroom is %.0f%% of its optimal point now: every volume on %s waits longer", *hd.Now, aggr)})
	}
	if disk != nil && disk.Now != nil && (disk.Tone == "crit" || disk.Tone == "warn") {
		p.Problems = append(p.Problems, ObjLine{Tone: disk.Tone, Text: fmt.Sprintf("Its disks are %.0f%% busy on average", *disk.Now)})
	}
	// One disk far busier than the aggregate's average: the VM page's na-slow-disk, on the
	// aggregate's own numbers (the per-disk table below names the disk when Harvest exports it).
	diskLag := ""
	if dm := metricOf(p.Metrics, "diskmax"); dm != nil && dm.Now != nil && disk != nil && disk.Now != nil && *disk.Now > 0 &&
		*dm.Now >= naDiskMax && *dm.Now >= naDiskSkew**disk.Now {
		diskLag = fmt.Sprintf("One disk lags its peers: the busiest disk is %.0f%% busy while the aggregate averages %.0f%%; every stripe waits for it", *dm.Now, *disk.Now)
		p.Problems = append(p.Problems, ObjLine{Tone: "crit", Text: diskLag})
	}
	if used != nil && used.Now != nil && used.Limit != nil && (used.Tone == "crit" || used.Tone == "warn") {
		p.Problems = append(p.Problems, ObjLine{Tone: used.Tone, Text: fmt.Sprintf("It is %.0f%% full", *used.Now / *used.Limit * 100)})
	}
	avgLat := map[string]float64{}
	for k, x := range st {
		avgLat[k] = x.lat
	}
	p.Problems = append(p.Problems, naAggrMoreLines(p.Metrics, cluster, aggr, node, avgLat, wlat)...)
	for i, sp := range suspects {
		if i >= 3 {
			break
		}
		x := st[sp.v.SVM+"/"+sp.v.Name]
		when := ""
		if !sp.t.IsZero() {
			when = " from " + sp.t.Local().Format("15:04")
		}
		text := fmt.Sprintf("Noisy neighbour: volume %s does %s IOPS, %.1f times its normal of %s%s", sp.v.Name, humanNum(x.now), sp.x, humanNum(x.norm), when)
		if vm := topVMOf(topVMs, sp.v.Name, ctx, t, cluster, sp.v.SVM, s); vm != "" {
			text += "; busiest VM on it: " + vm
		}
		p.Problems = append(p.Problems, ObjLine{Tone: "crit", Text: text, Href: naVolHref(cluster, sp.v.SVM, sp.v.Name), LinkText: "Open the volume"})
	}
	s.naAggrExtras(ctx, t, p, cluster, aggr) // state, RAID, subscribed, thick volumes, LUN volumes filling (netapp_aggr.go)
	sort.SliceStable(p.Problems, func(i, j int) bool { return toneRank(p.Problems[i].Tone) < toneRank(p.Problems[j].Tone) })
	p.Tables = append(p.Tables, vt)
	if len(topVMs.Cols) > 0 {
		p.Tables = append(p.Tables, topVMs)
	}
	p.Actions = []ObjLink{{Name: "Noisy neighbours page", Href: "/neighbours"}}
	if node != "" {
		p.Actions = append(p.Actions, ObjLink{Name: "Its node", Href: naNodeHref(cluster, node)})
	}
	p.Notes = []string{"Headroom, disk busy and consistency points come from Harvest's Headroom, Disk and WAFL objects; a Harvest without them leaves those numbers out."}
	if dt, lag, ok := s.naAggrDisks(ctx, cluster, aggr); ok {
		p.Tables = append(p.Tables, dt)
		if lag != nil { // the disk table's own finding speaks first, as on the VM page, and names the disk
			p.Problems = slices.DeleteFunc(p.Problems, func(l ObjLine) bool { return l.Text == diskLag })
			p.Problems = append([]ObjLine{*lag}, p.Problems...)
			sort.SliceStable(p.Problems, func(i, j int) bool { return toneRank(p.Problems[i].Tone) < toneRank(p.Problems[j].Tone) })
		}
	} else {
		p.Notes = append(p.Notes, "Which disk is busy: Harvest's Disk template does not export per-disk series (export_data: false), so only the aggregate's average and busiest-disk numbers show.")
	}
	p.Verdict = naVerdict(p, fmt.Sprintf("%s looks normal: under its optimal point, disks not busy, no volume far over its normal.", aggr))
	return p, nil
}

// topVMOf names the busiest VM (as text) on one volume of an aggregate, from the aggregate's VM table when it
// can tell (the VM's LUN is in that volume), else nothing.
func topVMOf(tb ObjTable, volume string, ctx context.Context, t *topology.Snapshot, cluster, svm string, s *Server) string {
	luns, err := naVolumeLUNs(ctx, t, cluster, svm, volume)
	if err != nil {
		return ""
	}
	on := map[string]bool{}
	for _, l := range luns {
		for _, v := range l.RDMVMs {
			_, n := splitRef(v)
			on[n] = true
		}
		for _, d := range l.DS {
			_, n := splitRef(d)
			on["ds:"+n] = true
		}
	}
	for _, r := range tb.Rows { // already busiest first
		if len(r.Cells) < 2 {
			continue
		}
		name, via := r.Cells[0].Text, r.Cells[1].Text
		hit := on[name]
		for _, w := range strings.Split(via, ", ") {
			hit = hit || on["ds:"+w]
		}
		if hit {
			return name
		}
	}
	return ""
}

func objNetAppNode(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	cluster, node := q.Get("cluster"), q.Get("node")
	if cluster == "" || node == "" {
		return nil, objBad("cluster and node are needed")
	}
	aggrs, err := t.Rows(ctx, `SELECT COALESCE(aggr,'') AS aggr, count(*) AS vols FROM ontap_volumes WHERE cluster = ? AND node = ? GROUP BY aggr ORDER BY aggr`, cluster, node)
	if err != nil {
		return nil, err
	}
	nl := "{cluster=" + strconv.Quote(cluster) + ",node=" + strconv.Quote(node) + "}"
	if len(aggrs) == 0 {
		if _, ok := s.objOne(ctx, "max(last_over_time(node_labels"+nl+"[2h]))"); !ok {
			if _, ok2 := s.objOne(ctx, "max(last_over_time(node_cpu_busy"+nl+"[2h]))"); !ok2 {
				// A node known only from its FC ports (Array ports lists them) or the LIFs homed on it:
				// its page has the ports' numbers, so it is not "not found".
				lifs, _ := t.Rows(ctx, `SELECT 1 FROM ontap_lifs WHERE cluster = ? AND home_node = ? LIMIT 1`, cluster, node)
				if _, ok3 := s.objOne(ctx, "max(last_over_time(fcp_util_percent"+nl+"[2h]))"); !ok3 && len(lifs) == 0 {
					return nil, errObjNotFound
				}
			}
		}
	}
	p := &ObjPage{Kind: "netapp-node", KindLabel: "NetApp node", Name: node, Sub: "Node of NetApp " + cluster}
	p.Up = []ObjLink{{Kind: "NetApp", Name: cluster, Href: naArrayHref(cluster)}}
	// What breaks on a takeover or reboot of this node: its FC LIFs go down, its LUNs move to the HA partner.
	p.Actions = append(p.Actions, ObjLink{Name: "Maintenance impact: take over this node", Href: "/impact?kind=node&value=" + url.QueryEscape(cluster+"/"+node)})
	specs := []metricSpec{
		{Key: "cpu", Label: "CPU busy", Unit: "%", Group: "cpu", Warn: naCPUWarn, Bad: naCPUBad, Q: "max(node_cpu_busy" + nl + " or node_avg_processor_busy" + nl + ")"},
		{Key: "headroom", Label: "CPU headroom used", Unit: "%", Group: "busy", Warn: 85, Bad: 100,
			Q: "max(headroom_cpu_current_utilization" + nl + ")", Of: "max(headroom_cpu_optimal_point_utilization" + nl + ")",
			Note: "100% is the optimal point"},
		{Key: "kahuna", Label: "Kahuna domain", Unit: "%", Group: "domains", Warn: naKahunaWarn, Bad: naKahunaBad,
			Q:    `max(node_cpu_domain_busy{cluster=` + strconv.Quote(cluster) + `,node=` + strconv.Quote(node) + `,metric="kahuna"})`,
			Note: "one thread at a time: high here stalls the whole node"},
		{Key: "wafl", Label: "WAFL exempt domain", Unit: "%", Group: "domains",
			Q: `max(node_cpu_domain_busy{cluster=` + strconv.Quote(cluster) + `,node=` + strconv.Quote(node) + `,metric="wafl_exempt"})`},
		{Key: "cp", Label: "Time in consistency points", Unit: "%", Group: "cp", Warn: 80, Bad: 95, Q: "max(wafl_total_cp_util" + nl + ")"},
		{Key: "b2b", Label: "Back-to-back CPs", Unit: "count", Group: "b2b", Warn: 2, Bad: 10,
			Q: `sum(wafl_cp_count{cluster=` + strconv.Quote(cluster) + `,node=` + strconv.Quote(node) + `,metric=~".*back_to_back.*"})`},
		{Key: "fcp", Label: "Busiest FC port", Unit: "%", Group: "fcp", Warn: 70, Bad: 90, Q: "max(fcp_util_percent" + nl + ")"},
	}
	// The node's own load: every volume it serves (Harvest's volume perf carries the node).
	specs = append(specs, naTotalSpecs(nl)...)
	metricsWait := s.objMetricsGo(ctx, specs, rng) // read while the tables below load
	// The tables' numbers, read together.
	var head, disk, util, errs, full map[string]float64
	cl := "{cluster=" + strconv.Quote(cluster) + "}"
	parallel(
		func() { head = s.naHeadUsed(ctx, "aggr", cl, "aggr") },
		func() {
			disk, _ = s.instant(ctx, "max by (aggr) (avg_over_time(aggr_disk_busy"+cl+"[15m]))", func(l map[string]string) string { return l["aggr"] })
		},
		func() {
			util, _ = s.instant(ctx, "max by (port) (avg_over_time(fcp_util_percent"+nl+"[15m]))", func(l map[string]string) string { return l["port"] })
		},
		func() {
			errs, _ = s.instant(ctx, "sum by (port) (increase(fcp_invalid_crc"+nl+"[1h]) or increase(fcp_link_failure"+nl+"[1h]))", func(l map[string]string) string { return l["port"] })
		},
		func() {
			full, _ = s.instant(ctx, "max by (port) (avg_over_time(fcp_threshold_full"+nl+"[15m]))", func(l map[string]string) string { return l["port"] })
		},
	)
	for _, l := range s.objLabels(ctx, "last_over_time(node_labels"+nl+"[2h])") {
		for _, k := range []string{"ha_partner", "partner", "model", "version", "serial", "location"} {
			if v := l[k]; v != "" {
				label := map[string]string{"ha_partner": "HA partner", "partner": "HA partner", "model": "Model", "version": "ONTAP", "serial": "Serial", "location": "Location"}[k]
				f := ObjFact{Label: label, Value: v}
				if label == "HA partner" {
					f.Href = naNodeHref(cluster, v)
				}
				p.Facts = append(p.Facts, f)
			}
		}
		break
	}
	// Aggregates.
	at := ObjTable{Key: "aggrs", Title: "Aggregates on it", Total: len(aggrs), Open: true,
		Cols: []ObjCol{{Key: "aggr", Label: "Aggregate"}, {Key: "vols", Label: "Volumes", Unit: "count"}, {Key: "head", Label: "Headroom used", Unit: "%"}, {Key: "disk", Label: "Disk busy", Unit: "%"}}}
	for _, r := range aggrs {
		a := rowStr(r, "aggr")
		if a == "" {
			continue
		}
		hc := cOpt(head, a)
		if v, ok := head[a]; ok && v >= 100 {
			hc.Tone = "crit"
		} else if ok && v >= 85 {
			hc.Tone = "warn"
		}
		at.Rows = append(at.Rows, ObjRow{Cells: []ObjCell{cLink(a, naAggrHref(cluster, a)), cNum(rowFloat(r, "vols")), hc, cOpt(disk, a)}})
		if v, ok := head[a]; ok && v >= 85 {
			tone := "warn"
			if v >= 100 {
				tone = "crit"
			}
			p.Problems = append(p.Problems, ObjLine{Tone: tone, Text: fmt.Sprintf("Aggregate %s is at %.0f%% of its optimal point", a, v), Href: naAggrHref(cluster, a), LinkText: "Open it"})
		}
	}
	p.Tables = append(p.Tables, at)
	// FC LIFs whose home or current node is this one.
	if t.HasTable(ctx, "ontap_lifs") {
		lifs, err := t.Rows(ctx, `SELECT name, svm, wwpn, COALESCE(home_node,'') AS home_node, COALESCE(home_port,'') AS home_port, COALESCE(state,'') AS state,
  COALESCE(node,'') AS node, COALESCE(port,'') AS port FROM ontap_lifs WHERE cluster = ? AND (home_node = ? OR node = ?) ORDER BY name`, cluster, node, node)
		if err == nil {
			liveState := s.naLIFStates(ctx, cluster) // Harvest's state every poll over the hourly topology
			for _, r := range lifs {
				if v, ok := liveState[cluster+"/"+rowStr(r, "svm")+"/"+rowStr(r, "name")]; ok {
					r["state"] = v
				}
			}
			lt := ObjTable{Key: "lifs", Title: "FC LIFs", Total: len(lifs), Open: true,
				Cols: []ObjCol{{Key: "lif", Label: "LIF"}, {Key: "svm", Label: "SVM"}, {Key: "wwpn", Label: "WWPN"}, {Key: "state", Label: "State"}, {Key: "home", Label: "Home"}, {Key: "now", Label: "Now on"}}}
			for _, r := range lifs {
				st := cText(orStr(rowStr(r, "state"), "?"))
				if s := rowStr(r, "state"); s != "" && s != "up" {
					st.Tone = "crit"
					p.Problems = append(p.Problems, ObjLine{Tone: "crit", Text: fmt.Sprintf("FC LIF %s is %s", rowStr(r, "name"), s)})
				}
				home := rowStr(r, "home_node") + " " + rowStr(r, "home_port")
				cur := strings.TrimSpace(rowStr(r, "node") + " " + rowStr(r, "port"))
				cc := cText(cur)
				if rowStr(r, "node") != "" && rowStr(r, "node") != rowStr(r, "home_node") {
					cc.Tone = "warn"
					cc.Hint = "Not on its home node: I/O for LUNs on the home node crosses the cluster"
					p.Problems = append(p.Problems, ObjLine{Tone: "warn", Text: fmt.Sprintf("FC LIF %s is not home: on %s, home is %s", rowStr(r, "name"), cur, home)})
				}
				lt.Rows = append(lt.Rows, ObjRow{Cells: []ObjCell{cLink(rowStr(r, "name"), naLIFHref(cluster, rowStr(r, "svm"), rowStr(r, "name"))), cLink(rowStr(r, "svm"), naSVMHref(cluster, rowStr(r, "svm"))), cText(rowStr(r, "wwpn")), st, cText(home), cc}})
			}
			p.Tables = append(p.Tables, lt)
		}
	}
	// FC target ports: util and errors.
	if len(util)+len(errs) > 0 {
		ports := map[string]bool{}
		for k := range util {
			ports[k] = true
		}
		for k := range errs {
			ports[k] = true
		}
		pt := ObjTable{Key: "fcp", Title: "FC target ports", Total: len(ports), Open: true,
			Cols: []ObjCol{{Key: "port", Label: "Port"}, {Key: "util", Label: "Busy", Unit: "%"}, {Key: "err", Label: "Link errors, 1 h", Unit: "count"}, {Key: "full", Label: "Queue full /s", Unit: "count"}}}
		for _, k := range keysOf(ports) {
			uc := cOpt(util, k)
			if v := util[k]; v >= 90 {
				uc.Tone = "crit"
			} else if v >= 70 {
				uc.Tone = "warn"
			}
			ec := cOpt(errs, k)
			if v := errs[k]; v >= naFcpErrBad {
				ec.Tone = "crit"
			}
			fc := cOpt(full, k)
			if v := full[k]; v > 0 {
				fc.Tone = "crit"
				p.Problems = append(p.Problems, ObjLine{Tone: "crit", Text: fmt.Sprintf("FC port %s runs out of command slots (queue full %.0f/s)", k, v)})
			}
			pt.Rows = append(pt.Rows, ObjRow{Cells: []ObjCell{cText(k), uc, ec, fc}})
		}
		p.Tables = append(p.Tables, pt)
	}
	s.naNodeExtras(ctx, p, cluster, node) // HA partner, spares, takeover load (netapp_ha.go)
	p.Metrics = metricsWait()
	sort.SliceStable(p.Problems, func(i, j int) bool { return toneRank(p.Problems[i].Tone) < toneRank(p.Problems[j].Tone) })
	p.Verdict = naVerdict(p, fmt.Sprintf("%s looks normal: CPU, consistency points and FC ports within their usual.", node))
	return p, nil
}

func objNetAppSVM(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	cluster, svm := q.Get("cluster"), q.Get("svm")
	if cluster == "" || svm == "" {
		return nil, objBad("cluster and svm are needed")
	}
	vols, err := t.Rows(ctx, `SELECT v.name AS name, COALESCE(v.aggr,'') AS aggr, COALESCE(v.node,'') AS node, COALESCE(v.size_bytes,0) AS size,
  (SELECT count(*) FROM ontap_luns o WHERE o.cluster = v.cluster AND o.svm = v.svm AND o.volume = v.name) AS luns
  FROM ontap_volumes v WHERE v.cluster = ? AND v.svm = ? ORDER BY v.name`, cluster, svm)
	if err != nil {
		return nil, err
	}
	if len(vols) == 0 {
		return nil, errObjNotFound
	}
	p := &ObjPage{Kind: "netapp-svm", KindLabel: "NetApp SVM", Name: svm, Sub: "On NetApp " + cluster}
	p.Up = []ObjLink{{Kind: "NetApp", Name: cluster, Href: naArrayHref(cluster)}}
	sel := naExactSel(cluster, svm)
	metricsWait := s.objMetricsGo(ctx, []metricSpec{
		{Key: "iops", Label: "IOPS of its volumes", Unit: "iops", Group: "iops", Q: "sum(max by (volume) (volume_total_ops" + sel + "))"},
		naWorstWriteSpec(s, cluster, sel, nil),
		{Key: "lat", Label: "Worst volume latency (reads and writes)", Unit: "ms", Group: "latency", Warn: 5, Bad: 20, Q: "max(volume_avg_latency" + sel + ") / 1000"},
	}, rng) // read while the tables below load
	defer func() { p.Metrics = metricsWait() }()
	var nluns int64
	key := func(l map[string]string) string { return l["volume"] }
	var ops, lat map[string]float64
	parallel(
		func() {
			ops, _ = s.instantMax(ctx, "max by (volume) (avg_over_time(volume_total_ops"+sel+"[15m]))", key)
		},
		func() {
			lat, _ = s.instantMax(ctx, "max by (volume) (avg_over_time(volume_avg_latency"+sel+"[15m])) / 1000", key)
		},
	)
	vt := ObjTable{Key: "volumes", Title: "Volumes, slowest first", Total: len(vols), Open: true,
		Cols: []ObjCol{{Key: "vol", Label: "Volume"}, {Key: "aggr", Label: "Aggregate"}, {Key: "node", Label: "Node"}, {Key: "luns", Label: "LUNs", Unit: "count"}, {Key: "size", Label: "Size", Unit: "bytes"}, {Key: "iops", Label: "IOPS", Unit: "iops"},
			{Key: "lat", Label: "Latency (reads and writes)", Unit: "ms", Title: "15-minute average: the worst volume is the page's latency number"}}}
	for _, r := range vols {
		n, a, nd := rowStr(r, "name"), rowStr(r, "aggr"), rowStr(r, "node")
		nluns += rowInt(r, "luns")
		vt.Rows = append(vt.Rows, ObjRow{Cells: []ObjCell{cLink(n, naVolHref(cluster, svm, n)), cLink(a, naAggrHref(cluster, a)), cLink(nd, naNodeHref(cluster, nd)),
			cNum(rowFloat(r, "luns")), cNum(rowFloat(r, "size")), cOpt(ops, n), latCell(lat, n)}})
	}
	// Slowest first (UX audit F60), busiest first among volumes with no latency read.
	vt.Rows = objTop(objTop(vt.Rows, 5, 0), 6, 0)
	p.Facts = append(p.Facts, ObjFact{Label: "Volumes", Value: strconv.Itoa(len(vols))}, ObjFact{Label: "LUNs", Value: strconv.FormatInt(nluns, 10)})
	if t.HasTable(ctx, "ontap_igroups") {
		if r, err := t.Rows(ctx, `SELECT count(DISTINCT igroup) AS n FROM ontap_igroups WHERE cluster = ? AND svm = ?`, cluster, svm); err == nil && len(r) > 0 {
			p.Facts = append(p.Facts, ObjFact{Label: "Initiator groups", Value: rowStr(r[0], "n")})
		}
	}
	// An NVMe / Trident SVM has no LUN or igroup: say what uses it instead (WP8 F61).
	if r, err := t.Rows(ctx, `SELECT count(*) AS n FROM ocp_pvs WHERE ontap_volume IN (SELECT name FROM ontap_volumes WHERE cluster = ? AND svm = ?)`, cluster, svm); err == nil && len(r) > 0 && rowInt(r[0], "n") > 0 {
		p.Facts = append(p.Facts, ObjFact{Label: "OpenShift claims (Trident)", Value: rowStr(r[0], "n"), Title: "Its volumes are OpenShift PVs: NVMe namespaces or Trident LUNs, not ESXi LUNs"})
	}
	p.Tables = append(p.Tables, vt)
	if lifs, err := t.Rows(ctx, `SELECT name, wwpn, COALESCE(home_node,'') AS home_node, COALESCE(state,'') AS state, COALESCE(node,'') AS node FROM ontap_lifs WHERE cluster = ? AND svm = ? ORDER BY name`, cluster, svm); err == nil {
		liveState := s.naLIFStates(ctx, cluster)
		for _, r := range lifs {
			if v, ok := liveState[cluster+"/"+svm+"/"+rowStr(r, "name")]; ok {
				r["state"] = v
			}
		}
		lt := ObjTable{Key: "lifs", Title: "FC LIFs", Total: len(lifs), Cols: []ObjCol{{Key: "lif", Label: "LIF"}, {Key: "wwpn", Label: "WWPN"}, {Key: "state", Label: "State"}, {Key: "node", Label: "Node"}}}
		for _, r := range lifs {
			st := cText(rowStr(r, "state"))
			if v := rowStr(r, "state"); v != "" && v != "up" {
				st.Tone = "crit"
				p.Problems = append(p.Problems, ObjLine{Tone: "crit", Text: fmt.Sprintf("FC LIF %s is %s", rowStr(r, "name"), v)})
			}
			nd := orStr(rowStr(r, "node"), rowStr(r, "home_node"))
			lt.Rows = append(lt.Rows, ObjRow{Cells: []ObjCell{cLink(rowStr(r, "name"), naLIFHref(cluster, svm, rowStr(r, "name"))), cText(rowStr(r, "wwpn")), st, cLink(nd, naNodeHref(cluster, nd))}})
		}
		p.Tables = append(p.Tables, lt)
	}
	if t.HasTable(ctx, "ontap_igroups") {
		if igs, err := t.Rows(ctx, `SELECT g.igroup, g.protocol, count(DISTINCT g.initiator) AS n,
  (SELECT count(DISTINCT m.volume || '/' || m.lun) FROM ontap_lun_maps m WHERE m.cluster = g.cluster AND m.svm = g.svm AND m.igroup = g.igroup) AS luns
  FROM ontap_igroups g WHERE g.cluster = ? AND g.svm = ? GROUP BY g.igroup, g.protocol ORDER BY g.igroup`, cluster, svm); err == nil && len(igs) > 0 {
			gt := ObjTable{Key: "igroups", Title: "Initiator groups", Total: len(igs),
				Cols: []ObjCol{{Key: "ig", Label: "Initiator group"}, {Key: "proto", Label: "Protocol"}, {Key: "n", Label: "Initiators", Unit: "count"}, {Key: "luns", Label: "LUNs mapped", Unit: "count"}}}
			for _, r := range igs {
				gt.Rows = append(gt.Rows, ObjRow{Cells: []ObjCell{cLink(rowStr(r, "igroup"), naIgroupHref(cluster, svm, rowStr(r, "igroup"))), cText(rowStr(r, "protocol")), cNum(rowFloat(r, "n")), cNum(rowFloat(r, "luns"))}})
			}
			p.Tables = append(p.Tables, gt)
		}
	}
	// The slowest volume by name, with a link (UX audit F60).
	if s.Metrics != nil {
		vkey := func(l map[string]string) string { return orStr(l["svm"], l["vserver"]) + "/" + l["volume"] }
		var avg, wl map[string]float64
		parallel(
			func() {
				avg, _ = s.instantMax(ctx, "max by (svm, vserver, volume) (avg_over_time(volume_avg_latency"+sel+"[15m])) / 1000", vkey)
			},
			func() { wl, _ = s.instantMax(ctx, naWorstWriteQ(sel, "15m"), vkey) })
		p.Metrics = metricsWait()
		p.Problems = append(p.Problems, naAggrMoreLines(p.Metrics, cluster, "", "", avg, wl)...)
	}
	p.Verdict = naVerdict(p, svm+" looks normal: its LIFs are up and no volume is slow.")
	return p, nil
}

// naSuspectVMs links each suspect volume of a NetApp contention answer to its
// page and names the busiest VM on it (Aria or vCenter IOPS now), so the
// noisy neighbour's VM is one click from the victim.
func (s *Server) naSuspectVMs(ctx context.Context, t *topology.Snapshot, cluster string, out *contentionResp) {
	for i := range out.Suspects {
		x := &out.Suspects[i]
		if x.Kind != "na-volume" {
			continue
		}
		svm, vol, ok := strings.Cut(x.Name, "/")
		if !ok {
			continue
		}
		x.Link = naVolHref(cluster, svm, vol)
		luns, err := naVolumeLUNs(ctx, t, cluster, svm, vol)
		if err != nil {
			continue
		}
		var naas []string
		for _, l := range luns {
			if l.NAA != "" {
				naas = append(naas, l.NAA)
			}
		}
		vms, err := vmsOnDevices(ctx, t, naas)
		if err != nil || len(vms) == 0 {
			continue
		}
		st := s.objVMStats(ctx, vms)
		for _, v := range vms {
			m := st[v.VC+"/"+v.Name]
			if io := m["wiops"] + m["riops"]; io > x.TopVMIOPS {
				x.TopVM, x.TopVMLink, x.TopVMIOPS = v.Name, vmHref(v.VC, v.Name), io
			}
		}
	}
}

// naQoSContention: when no neighbour or own load explains an ONTAP LUN's rise,
// a QoS limit on its volume may: ONTAP holds the I/O back on purpose. The
// answer then names the policy and the time spent waiting in it.
func (s *Server) naQoSContention(ctx context.Context, c contReq, out *contentionResp) {
	if out.Verdict != "unclear" || c.cluster == "" || c.volume == "" {
		return
	}
	sel := naExactSel(c.cluster, c.svm, "volume="+strconv.Quote(c.volume))
	q := `max(avg_over_time({__name__=~"qos_detail_resource_latency|qos_detail_volume_resource_latency",` +
		strings.TrimPrefix(strings.Split(sel, " or ")[0], "{") + `,resource=~"(?i)throttle"}[15m])) / 1000`
	thr, ok := s.objOne(ctx, q)
	if !ok || thr < 0.5 {
		s.naLIFContention(ctx, c, out) // the owning node's FC LIFs down: not a neighbour either
		return
	}
	qos := s.readQoS(ctx, c.cluster, c.svm, c.volume)
	// Name where the policy really sits: on the LUN itself, or on its volume.
	on := "volume " + c.volume
	pg := qos.Volume
	if lp := qos.LUN[c.lun]; lp != "" {
		on, pg = "LUN "+c.lun, lp
	}
	pol := ""
	if pg != "" {
		pol = " (policy " + pg
		if p := qos.Policies[pg]; p.MaxText != "" || p.MaxIOPS > 0 {
			pol += ", max " + p.maxText()
		}
		pol += ")"
	}
	out.Title = "Not a neighbour: a QoS limit on " + on + " holds its I/O back"
	out.Detail = fmt.Sprintf("No neighbour rose with it. ONTAP delays each I/O by %s on purpose to keep %s under its QoS maximum%s. The volume page shows its IOPS against the limit.",
		fmtUnit(thr, "ms"), on, pol)
	if !strings.HasPrefix(on, "volume ") {
		return
	}
	// A volume policy is shared by every LUN of the volume: the one whose
	// IOPS rose used it up (diagnose_ontap_culprit.go ranks them the same way).
	if w := s.naVolumeRiser(ctx, c.cluster, c.svm, c.volume, c.lun); w != nil {
		out.Verdict = "contention"
		sp := ContSuspect{Name: w.lun, Kind: "na-lun", Shared: "QoS limit of volume " + c.volume, Rise: w.now / max(w.norm, 1), Before: w.norm, After: w.now, First: true}
		if !w.rose.IsZero() {
			at := w.rose
			sp.ChangedAt = &at
		}
		if w.vm != "" {
			sp.TopVM, sp.TopVMLink, sp.TopVMIOPS = w.vm, vmHref(w.vmVC, w.vm), w.vmNow
		}
		out.Suspects = append(out.Suspects, sp)
		out.Title = fmt.Sprintf("A neighbour in the same volume: %s uses up the QoS limit volume %s shares", w.who(), c.volume)
		out.Detail = fmt.Sprintf("The QoS limit on volume %s%s is shared by all its LUNs. %s, and ONTAP now delays each I/O of the volume by %s to keep it under the max, LUN %s's too. Give %s its own policy or volume.",
			c.volume, pol, upperFirst(w.text()), fmtUnit(thr, "ms"), c.lun, w.who())
	}
}

// naVolumeRiser is the LUN of a volume (not lun) whose IOPS rose most past
// twice its 4-week normal, with its busiest VM and when it rose; nil none.
func (s *Server) naVolumeRiser(ctx context.Context, cluster, svm, volume, lun string) *naCulprit {
	sel := "{cluster=" + strconv.Quote(cluster) + ",volume=" + strconv.Quote(volume) + "}"
	by := "max by (" + naLUNBy + ") "
	var now, norm map[string]float64
	parallel(
		func() {
			now, _ = s.instant(ctx, by+naOps(func(m string) string { return "avg_over_time(" + m + sel + "[15m])" }), naLUNKey)
		},
		func() {
			norm, _ = s.instant(ctx, norm28(by+naOps(func(m string) string { return "quantile_over_time(0.5, " + m + sel + "[28d])" })), naLUNKey)
		},
	)
	var ls []naLunLoad
	for k, v := range now {
		f := strings.Split(k, "/")
		if len(f) != 4 || f[1] != svm {
			continue
		}
		ls = append(ls, naLunLoad{cluster: f[0], svm: f[1], volume: f[2], lun: f[3], io: v, ioN: norm[k], hasIO: true})
	}
	sort.Slice(ls, func(i, j int) bool { return ls[i].lun < ls[j].lun })
	vk := naKeyStr(cluster, svm, volume)
	w := naTopRiser(ls, map[string]bool{naKeyStr(vk, lun): true}, map[string]bool{vk: true}, "IOPS")
	if w == nil {
		return nil
	}
	if ref, err := s.Snaps.Acquire(); err == nil {
		s.naCulVM(ctx, ref.Snap, w)
		ref.Release()
	}
	return w
}

// naWorstWriteQ is the write latency of each volume of sel, ms: its LUNs'
// (lun_avg_write_latency, the series the array page and the health score
// judge ONTAP volumes by), one series per svm/volume. win "" is the raw
// series (for a range), else its average over win.
func naWorstWriteQ(sel, win string) string {
	return "max by (cluster, svm, vserver, volume) (" + latAlt("lun_avg_write_latency", func(m string) string {
		if win == "" {
			return m + sel
		}
		return "avg_over_time(" + m + sel + "[" + win + "])"
	}) + ") / 1000"
}

// naWorstWriteSpec is the "Worst volume write latency" tile of a set of
// volumes (sel): the same series the array page lists them by (UX audit
// F59: the tile said "latency" and read the average of reads and writes,
// so it showed 6.3 ms beside volumes the array page listed at 7.8 ms
// write), judged against the normal of the volume slowest now.
func naWorstWriteSpec(s *Server, cluster, sel string, norms *latNorms) metricSpec {
	sp := metricSpec{Key: "wlat_worst", Label: "Worst volume write latency", Unit: "ms", Group: "latency", Warn: 5, Bad: 20, Max: true,
		Q: "max(" + naWorstWriteQ(sel, "") + ")"}
	if s.Metrics != nil {
		sp.NormalOf = func(ctx context.Context) (float64, string, bool) {
			n := norms
			if n == nil {
				n = s.latNormsOf(ctx)
			}
			return s.worstNormal("ontap", naWorstWriteQ(sel, "15m"), func(map[string]string) string { return cluster },
				func(l map[string]string) string { return orStr(l["svm"], l["vserver"]) + "/" + l["volume"] }, n)(ctx)
		}
	}
	return sp
}

// naAggrMoreLines are an aggregate's problem lines beyond headroom, disks
// and space (UX audit F60, F76, F104): the slowest volume by name with a
// link (write latency, and the average of reads and writes when that one
// is the toned tile), its node's consistency points with a link to the
// node, and why headroom can be past the optimal point while the disks
// are not busy. avgLat and wLat are per svm/volume, 15-minute averages.
func naAggrMoreLines(ms []ObjMetric, cluster, aggr, node string, avgLat, wLat map[string]float64) []ObjLine {
	var out []ObjLine
	worst := func(m map[string]float64) (string, float64) {
		k, v := "", -1.0
		for x, y := range m {
			if y > v || y == v && x < k {
				k, v = x, y
			}
		}
		return k, v
	}
	volLine := func(key, label string, lat map[string]float64) {
		m := metricOf(ms, key)
		if m == nil || m.Now == nil || (m.Tone != "crit" && m.Tone != "warn") {
			return
		}
		k, v := worst(lat)
		if k == "" {
			return
		}
		svm, vol, _ := strings.Cut(k, "/")
		l := ObjLine{Tone: m.Tone, Text: fmt.Sprintf("%s: %s %s", label, vol, fmtUnit(v, "ms")), Href: naVolHref(cluster, svm, vol), LinkText: "Open " + vol}
		if m.Normal != nil && *m.Normal > 0 && key == "wlat_worst" {
			l.Text += fmt.Sprintf(", %s its normal %s", ratioText(normRatio(v, *m.Normal)), msWords(*m.Normal))
		}
		out = append(out, l)
	}
	volLine("wlat_worst", "Slowest volume by write latency", wLat)
	if w := metricOf(ms, "wlat_worst"); w == nil || (w.Tone != "crit" && w.Tone != "warn") {
		volLine("lat", "Slowest volume by latency (reads and writes)", avgLat)
	}
	nodeHref, nodeLink := "", ""
	if node != "" {
		nodeHref, nodeLink = naNodeHref(cluster, node), "Open "+node
	}
	if m := metricOf(ms, "cp"); m != nil && m.Now != nil && (m.Tone == "crit" || m.Tone == "warn") {
		out = append(out, ObjLine{Tone: m.Tone, Href: nodeHref, LinkText: nodeLink,
			Text: fmt.Sprintf("Its node %s spends %.0f%% of the time in consistency points: writes to every aggregate on it wait", node, *m.Now)})
	}
	if m := metricOf(ms, "b2b"); m != nil && m.Now != nil && (m.Tone == "crit" || m.Tone == "warn") {
		out = append(out, ObjLine{Tone: m.Tone, Href: nodeHref, LinkText: nodeLink,
			Text: fmt.Sprintf("Its node %s writes back-to-back consistency points (%s a minute): a CP starts before the last is on disk, so writes wait for the disks", node, humanNum(*m.Now))})
	}
	hd, disk := metricOf(ms, "headroom"), metricOf(ms, "disk")
	if hd != nil && hd.Now != nil && (hd.Tone == "crit" || hd.Tone == "warn") && disk != nil && disk.Now != nil && disk.Tone != "crit" && disk.Tone != "warn" {
		out = append(out, ObjLine{Tone: "info",
			Text: fmt.Sprintf("Headroom is past its optimal point while the disks are only %.0f%% busy: ONTAP places the optimal point where latency starts to climb, so %s is latency-bound (its own work, consistency points or its node), not short of disk time", *disk.Now, aggr)})
	}
	return out
}

// naVolumeNamespaces lists a volume's NVMe namespaces from Harvest's
// namespace_labels (path, subsystem, state), with each one's IOPS now.
func (s *Server) naVolumeNamespaces(ctx context.Context, cluster, svm, volume string) ObjTable {
	tb := ObjTable{Key: "namespaces", Title: "NVMe namespaces in this volume", Open: true, Tab: "members",
		Cols: []ObjCol{{Key: "path", Label: "Namespace"}, {Key: "subsystem", Label: "Subsystem"}, {Key: "state", Label: "State"}, {Key: "iops", Label: "IOPS", Unit: "iops"}}}
	if s.Metrics == nil {
		return tb
	}
	sel := naExactSel(cluster, svm, "volume="+strconv.Quote(volume))
	key := func(l map[string]string) string { return l["path"] + "\x00" + l["subsystem"] + "\x00" + l["state"] }
	labels, err := s.instant(ctx, "max by (path, subsystem, state) (last_over_time(namespace_labels"+sel+"[3h]))", key)
	if err != nil || len(labels) == 0 {
		return tb
	}
	ops, _ := s.instantAdd(ctx, func(l map[string]string) string { return l["path"] },
		"max by (path) (avg_over_time(namespace_read_ops"+naExactSel(cluster, svm)+"[15m]))", "max by (path) (avg_over_time(namespace_write_ops"+naExactSel(cluster, svm)+"[15m]))")
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		f := strings.SplitN(k, "\x00", 3)
		c := ObjCell{}
		if v, ok := ops[f[0]]; ok {
			c = cNum(v)
		}
		st := cText(f[2])
		if f[2] != "" && !strings.EqualFold(f[2], "online") {
			st.Tone = "crit"
		}
		tb.Rows = append(tb.Rows, ObjRow{Cells: []ObjCell{cText(f[0]), cText(f[1]), st, c}})
	}
	tb.Total = len(tb.Rows)
	return tb
}

// dropObjCol takes a column out of a table, from its columns and every row.
func dropObjCol(tb ObjTable, key string) ObjTable {
	i := slices.IndexFunc(tb.Cols, func(c ObjCol) bool { return c.Key == key })
	if i < 0 {
		return tb
	}
	tb.Cols = slices.Delete(slices.Clone(tb.Cols), i, i+1)
	for r := range tb.Rows {
		if len(tb.Rows[r].Cells) > i {
			tb.Rows[r].Cells = slices.Delete(tb.Rows[r].Cells, i, i+1)
		}
	}
	return tb
}

// naLIFContention: a LUN whose owning node's FC LIFs are down gets its I/O
// through the partner node; no load explains that rise, the LIFs do.
func (s *Server) naLIFContention(ctx context.Context, c contReq, out *contentionResp) {
	ls := s.objLabels(ctx, "last_over_time(lun_labels"+naLUNSel([]string{c.cluster}, []string{c.volume}, []string{c.lun})+"[2h])")
	node := ""
	for _, l := range ls {
		if l["node"] != "" {
			node = l["node"]
		}
	}
	if node == "" {
		return
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return
	}
	defer ref.Release()
	var down []string
	for _, l := range s.liveLIFs(ctx, ref.Snap, "cluster = ? AND svm = ?", c.cluster, c.svm) {
		if !lifUp(l.State) && orStr(l.HomeNode, l.Node) == node {
			down = append(down, l.Name)
		}
	}
	if len(down) == 0 {
		return
	}
	out.Title = "Not a neighbour: the FC LIFs of the LUN's owning node are down"
	out.Detail = fmt.Sprintf("LIF %s on node %s, which owns LUN %s, %s down, so the hosts reach the LUN through the partner node and every I/O crosses the cluster interconnect. No load rose: bring the LIFs back up.",
		strings.Join(down, " and "), node, c.lun, map[bool]string{true: "are", false: "is"}[len(down) > 1])
}
