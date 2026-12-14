package api

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/peleg2312/sanset/internal/gameday"
	"github.com/peleg2312/sanset/internal/topology"
)

// Path rules: a simulated case moves every object on the VM's SAN path the
// way a real one would (docs/gamedays.md "End to end"). The catalogue names
// the cause's own numbers; these rules carry them along the path, so the
// host page, the FI page, the MDS switch page and the array port tables
// tell the same story as the VM page:
//
//   - a LUN's device latency (DAVG) set by the game also lifts the host's
//     total latency for that LUN (DAVG plus a little kernel time), and the
//     LUN row is added when the host's per-LUN list lacks it;
//   - a case past the host (fabric, array) lifts the host's HBA latency a
//     part of the way (an HBA's latency averages every LUN on it);
//   - extra load on an HBA (Plus kbps, after parentRules split it per WWPN)
//     is added on the MDS port it logged in on (and that port-channel's
//     members, evenly), on the FI uplinks its vHBA is pinned to, on the
//     array ports zoned with it on the loaded array (NetApp LIF data,
//     PowerMax front-end port MB/s) and on the MDS ports those array ports
//     logged in on.
//
// A series the catalogue already sets is left as the catalogue has it.
func pathRules(ctx context.Context, t *topology.Snapshot, rules []gameday.Rule, sc gameday.Scenario, inv []gameday.InvRule) []gameday.Rule {
	has := map[string]bool{}
	for _, r := range rules {
		has[ruleKey(r.Metric, r.Labels)] = true
	}
	var out []gameday.Rule
	add := func(r gameday.Rule) {
		k := ruleKey(r.Metric, r.Labels)
		if has[k] {
			return
		}
		has[k] = true
		out = append(out, r)
	}

	// (1) host numbers from the LUN's device latency
	hbaLat := map[string]gameday.Rule{} // vc/host -> the highest DAVG rule
	for i, r := range rules {
		if r.Metric != "sanset_esx_lun_device_latency_ms" || r.Plus || r.Factor != 0 || r.Labels["naa"] == "" {
			continue
		}
		rules[i].Add = true // the host's per-LUN list shows the LUN even when its source left it out
		tot := r
		tot.Metric, tot.Value, tot.Add = "sanset_esx_lun_total_latency_ms", round2(r.Value+0.3), true
		tot.Labels = cloneLabels(r.Labels)
		add(tot)
		k := r.Labels["vc"] + "/" + r.Labels["host"]
		if b, ok := hbaLat[k]; !ok || r.Value > b.Value {
			hbaLat[k] = r
		}
	}
	// how much of the HBA's I/O the case slows: a fabric or FI case every
	// LUN behind the HBA, an array-wide one most, one LUN's a little
	share := 0.0
	switch sc.Where {
	case "switch", "fi":
		share = 0.6
	case "array", "backend", "array-port":
		share = 0.25
		for _, sp := range sc.Spread {
			switch sp.Scope {
			case gameday.SpreadArray, gameday.SpreadAggr, gameday.SpreadSG, gameday.SpreadPool:
				share = 0.5
			}
		}
	}
	if share > 0 {
		for _, r := range hbaLat {
			for _, side := range []string{"read", "write"} {
				m := "sanset_esx_hba_" + side + "_latency_ms"
				if hostHasRule(rules, m, r.Labels["vc"], r.Labels["host"]) {
					continue
				}
				add(gameday.Rule{Metric: m, Labels: map[string]string{"vc": r.Labels["vc"], "host": r.Labels["host"]},
					Value: round2(math.Max(1, r.Value*share)), From: r.From, Until: r.Until, Jitter: 0.05, AtLeast: true})
			}
		}
	}

	// (1b) dead paths (inventory): the host's active path count drops by
	// the paths it lost, and an HBA whose every path died carries no I/O
	for _, x := range inv {
		a := x.Args
		var cond string
		var args []any
		switch x.Kind {
		case gameday.InvPathDead:
			switch {
			case a["wwpn"] != "":
				cond, args = "lower(e.hba_wwpn) = ?", []any{gameWWPN(a["wwpn"])}
			case a["hba"] != "":
				cond, args = "e.hba = ?", []any{a["hba"]}
			}
		case gameday.InvLIFDown:
			if a["host"] != "" {
				cond, args = "lower(e.target_wwpn) IN (SELECT lower(wwpn) FROM ontap_lifs WHERE cluster = ? AND name = ?)", []any{a["cluster"], a["lif"]}
			}
		}
		if cond == "" || a["host"] == "" || a["naa"] != "" {
			continue
		}
		hq := `SELECT COALESCE(SUM(e.active), 0) AS n FROM esx_its e JOIN hosts h ON h.id = e.host_id JOIN vcenters c ON c.id = h.vc_id WHERE h.name = ?`
		hargs := []any{a["host"]}
		if a["vc"] != "" {
			hq += ` AND c.name = ?`
			hargs = append(hargs, a["vc"])
		}
		rows, err := t.Rows(ctx, hq+` AND `+cond, append(hargs, args...)...)
		if err != nil || len(rows) == 0 {
			continue
		}
		n, _ := strconv.ParseFloat(rowStr(rows[0], "n"), 64)
		hl := map[string]string{"host": a["host"]}
		if a["vc"] != "" {
			hl["vc"] = a["vc"]
		}
		switch {
		case n > 0:
			add(gameday.Rule{Metric: "sanset_esx_paths_active", Labels: hl, Value: -n, Plus: true})
		case x.Kind == gameday.InvPathDead:
			// no per-target path list (Aria/kuparashit only): the host loses
			// that HBA's share of its paths
			hb, err := t.Rows(ctx, `SELECT COUNT(DISTINCT b.wwpn) AS n FROM hbas b JOIN hosts h ON h.id = b.host_id JOIN vcenters c ON c.id = h.vc_id WHERE h.name = ? AND (? = '' OR c.name = ?)`, a["host"], a["vc"], a["vc"])
			if err == nil && len(hb) > 0 {
				if k, _ := strconv.ParseFloat(rowStr(hb[0], "n"), 64); k > 1 {
					add(gameday.Rule{Metric: "sanset_esx_paths_active", Labels: hl, Factor: (k - 1) / k})
				}
			}
		}
		if x.Kind == gameday.InvPathDead {
			key, val := "hba", a["hba"]
			if a["wwpn"] != "" {
				key, val = "wwpn", gameWWPN(a["wwpn"])
			}
			for _, m := range []string{"read_iops", "write_iops", "read_kbps", "write_kbps"} {
				l := cloneLabels(hl)
				l[key] = val
				add(gameday.Rule{Metric: "sanset_esx_hba_" + m, Labels: l, Value: 0})
			}
		}
	}

	// (2) a port-channel's own row follows its members: counters summed,
	// TxWait and the like the worst member (the switch page, Congestion
	// and Health read the channel's own row)
	type chanAgg struct {
		r    gameday.Rule
		n    int
		vals []float64
	}
	chans := map[string]*chanAgg{}
	var chanOrder []string
	members := map[string]string{} // switch/member -> channel
	for _, r := range rules {
		sw, p := r.Labels["instance"], r.Labels["port"]
		if !strings.HasPrefix(r.Metric, "sanset_mds_port_") || r.Plus || r.Factor != 0 || sw == "" || p == "" || strings.HasPrefix(p, "port-channel") || len(r.Labels) != 2 {
			continue
		}
		ch, ok := members[sw+"/"+p]
		if !ok {
			if rows, err := t.Rows(ctx, `SELECT channel FROM port_channel_members WHERE switch = ? AND member = ? LIMIT 1`, sw, p); err == nil && len(rows) > 0 {
				ch = rowStr(rows[0], "channel")
			}
			members[sw+"/"+p] = ch
		}
		if ch == "" {
			continue
		}
		k := r.Metric + "|" + sw + "|" + ch
		a := chans[k]
		if a == nil {
			c := r
			c.Labels = map[string]string{"instance": sw, "port": ch}
			c.Jitter = 0
			a = &chanAgg{r: c}
			chans[k] = a
			chanOrder = append(chanOrder, k)
		}
		a.vals = append(a.vals, r.Value)
	}
	for _, k := range chanOrder {
		a := chans[k]
		c := a.r
		switch {
		case strings.HasSuffix(c.Metric, "_total") && !strings.Contains(c.Metric, "txwait"):
			c.Value = 0
			for _, v := range a.vals {
				c.Value += v
			}
		case c.Metric == "sanset_mds_port_utilization_ratio" || strings.HasSuffix(c.Metric, "_bytes_per_second"):
			continue // load: the channel's own number already carries its members' traffic
		default: // TxWait and other per-port times: the worst member
			c.Value = slices.Max(a.vals)
		}
		add(c)
	}

	// (3) the load along the path
	type load struct {
		rd, wr   float64 // KB/s
		from, to gameday.Rule
	}
	byWWPN := map[string]*load{}
	var order []string
	for _, r := range rules {
		if !r.Plus || r.Labels["wwpn"] == "" || (r.Metric != "sanset_esx_hba_read_kbps" && r.Metric != "sanset_esx_hba_write_kbps") {
			continue
		}
		w := strings.ToLower(r.Labels["wwpn"])
		l := byWWPN[w]
		if l == nil {
			l = &load{from: r}
			byWWPN[w] = l
			order = append(order, w)
		}
		if strings.Contains(r.Metric, "_read_") {
			l.rd += r.Value
		} else {
			l.wr += r.Value
		}
	}
	if len(order) == 0 {
		return append(out, rules...)
	}
	naCluster, pmArray := "", ""
	for _, r := range rules {
		switch {
		case r.Plus && strings.HasPrefix(r.Metric, "lun_") && naCluster == "":
			naCluster = r.Labels["cluster"]
		case r.Plus && strings.HasPrefix(r.Metric, "sanset_powermax_device_") && pmArray == "":
			pmArray = r.Labels["array"]
		}
	}
	q := func(sql string, args ...any) []map[string]any {
		rows, err := t.Rows(ctx, sql, args...)
		if err != nil {
			return nil
		}
		return rows
	}
	speed := map[string]float64{} // switch/port -> bytes/s at full speed
	capOf := func(sw, p string) float64 {
		k := sw + "/" + p
		if v, ok := speed[k]; ok {
			return v
		}
		var v float64
		if rows := q(`SELECT speed FROM switch_ports WHERE switch = ? AND port = ?`, sw, p); len(rows) > 0 {
			v = speedBytes(rowStr(rows[0], "speed"))
		}
		speed[k] = v
		return v
	}
	type portLoad struct{ tx, rx float64 } // bytes/s
	mds := map[[2]string]*portLoad{}
	var mdsOrder [][2]string
	onMDS := func(sw, p string, tx, rx float64) {
		k := [2]string{sw, p}
		if mds[k] == nil {
			mds[k] = &portLoad{}
			mdsOrder = append(mdsOrder, k)
		}
		mds[k].tx += tx
		mds[k].rx += rx
	}
	fiLoad := map[[3]string]*portLoad{}
	var fiOrder [][3]string
	lifLoad := map[[2]string]*portLoad{} // cluster, lif -> rd (array sends), wr
	var lifOrder [][2]string
	feLoad := map[[2]string]*portLoad{} // array, port
	var feOrder [][2]string
	var ref gameday.Rule
	for _, w := range order {
		l := byWWPN[w]
		ref = l.from
		rd, wr := l.rd*1024, l.wr*1024 // bytes/s
		// host side: the MDS port the HBA logged in on (to the host = reads)
		for _, lg := range q(`SELECT switch, port FROM fabric_logins WHERE lower(wwpn) = ?`, w) {
			sw, p := rowStr(lg, "switch"), rowStr(lg, "port")
			onMDS(sw, p, rd, wr)
			mem := q(`SELECT member FROM port_channel_members WHERE switch = ? AND channel = ? ORDER BY member`, sw, p)
			for _, m := range mem {
				onMDS(sw, rowStr(m, "member"), rd/float64(len(mem)), wr/float64(len(mem)))
			}
		}
		// the FI uplinks its vHBA is pinned to (from the host: writes go up)
		if pin := q(`SELECT domain, fi, pinned FROM ucs_pins WHERE lower(wwpn) = ?`, w); len(pin) > 0 {
			d, fi, pc := rowStr(pin[0], "domain"), rowStr(pin[0], "fi"), strings.TrimPrefix(rowStr(pin[0], "pinned"), "pc-")
			ups := q(`SELECT port FROM ucs_uplinks WHERE domain = ? AND fi = ? AND (pc = ? OR port = ?) ORDER BY port`, d, fi, pc, rowStr(pin[0], "pinned"))
			for _, u := range ups {
				k := [3]string{d, fi, rowStr(u, "port")}
				if fiLoad[k] == nil {
					fiLoad[k] = &portLoad{}
					fiOrder = append(fiOrder, k)
				}
				fiLoad[k].tx += wr / float64(len(ups)) // FI sends toward the MDS
				fiLoad[k].rx += rd / float64(len(ups))
			}
		}
		// array side: the target ports zoned with this HBA on the loaded array
		var tgts []map[string]any
		switch {
		case naCluster != "":
			tgts = q(`SELECT DISTINCT lower(l.wwpn) AS wwpn, l.cluster AS a, l.name AS p FROM zone_members z JOIN zone_members o ON o.zone_id = z.zone_id
 JOIN ontap_lifs l ON lower(l.wwpn) = lower(o.wwpn) WHERE lower(z.wwpn) = ? AND l.cluster = ? ORDER BY l.name`, w, naCluster)
		case pmArray != "":
			tgts = q(`SELECT DISTINCT lower(x.wwpn) AS wwpn, x.array AS a, x.port AS p FROM zone_members z JOIN zone_members o ON o.zone_id = z.zone_id
 JOIN pmax_ports x ON lower(x.wwpn) = lower(o.wwpn) WHERE lower(z.wwpn) = ? AND x.array = ? ORDER BY x.port`, w, pmArray)
		}
		for _, tg := range tgts {
			n := float64(len(tgts))
			k := [2]string{rowStr(tg, "a"), rowStr(tg, "p")}
			m := lifLoad
			ord := &lifOrder
			if pmArray != "" && naCluster == "" {
				m, ord = feLoad, &feOrder
			}
			if m[k] == nil {
				m[k] = &portLoad{}
				*ord = append(*ord, k)
			}
			m[k].tx += rd / n // the array sends the reads
			m[k].rx += wr / n
			for _, lg := range q(`SELECT switch, port FROM fabric_logins WHERE lower(wwpn) = ?`, rowStr(tg, "wwpn")) {
				// toward the array port the switch sends writes, from it receives reads
				onMDS(rowStr(lg, "switch"), rowStr(lg, "port"), wr/n, rd/n)
			}
		}
	}
	plus := func(metric string, labels map[string]string, v float64) {
		if v <= 0 {
			return
		}
		add(gameday.Rule{Metric: metric, Labels: labels, Value: v, Plus: true, From: ref.From, Until: ref.Until, Daily: ref.Daily})
	}
	for _, k := range mdsOrder {
		pl := mds[k]
		lb := map[string]string{"instance": k[0], "port": k[1]}
		plus("sanset_mds_port_tx_bytes_per_second", lb, pl.tx)
		plus("sanset_mds_port_rx_bytes_per_second", cloneLabels(lb), pl.rx)
		if c := capOf(k[0], k[1]); c > 0 {
			plus("sanset_mds_port_utilization_ratio", cloneLabels(lb), round4(math.Max(pl.tx, pl.rx)/c))
		}
	}
	for _, k := range fiOrder {
		pl := fiLoad[k]
		lb := map[string]string{"instance": k[0], "fi": k[1], "port": k[2]}
		plus("sanset_ucs_fc_port_tx_bytes_total", lb, pl.tx*900) // a counter rule is its 15-minute increase
		plus("sanset_ucs_fc_port_rx_bytes_total", cloneLabels(lb), pl.rx*900)
	}
	for _, k := range lifOrder {
		pl := lifLoad[k]
		lb := map[string]string{"cluster": k[0], "lif": k[1]}
		plus("fcp_lif_read_data", lb, pl.tx)
		plus("fcp_lif_write_data", cloneLabels(lb), pl.rx)
	}
	for _, k := range feOrder {
		pl := feLoad[k]
		lb := map[string]string{"array": k[0], "id": k[1]}
		plus("sanset_powermax_fe_port_mb_read", lb, pl.tx/1048576)
		plus("sanset_powermax_fe_port_mb_written", cloneLabels(lb), pl.rx/1048576)
		plus("sanset_powermax_fe_port_host_mbs", cloneLabels(lb), (pl.tx+pl.rx)/1048576)
	}
	return append(out, rules...)
}

// ruleKey names the series a rule sets: metric plus its labels in order.
func ruleKey(metric string, labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	b.WriteString(metric)
	for _, k := range keys {
		fmt.Fprintf(&b, ",%s=%s", k, labels[k])
	}
	return b.String()
}

func hostHasRule(rules []gameday.Rule, metric, vc, host string) bool {
	for _, r := range rules {
		if r.Metric == metric && r.Labels["vc"] == vc && r.Labels["host"] == host {
			return true
		}
	}
	return false
}

func cloneLabels(m map[string]string) map[string]string {
	o := make(map[string]string, len(m))
	for k, v := range m {
		o[k] = v
	}
	return o
}

// speedBytes: an MDS port speed ("32G", "256G", "16000") as bytes/s at full
// rate, the way the switch's utilisation reads it (32G is about 3.2 GB/s).
func speedBytes(s string) float64 {
	s = strings.TrimSpace(strings.ToUpper(s))
	switch {
	case strings.HasSuffix(s, "G"):
		g, err := strconv.ParseFloat(strings.TrimSuffix(s, "G"), 64)
		if err == nil {
			return g * 1e8
		}
	case s != "":
		mb, err := strconv.ParseFloat(strings.TrimSuffix(s, "M"), 64) // Mb/s
		if err == nil && mb > 0 {
			return mb * 1e5
		}
	}
	return 0
}
