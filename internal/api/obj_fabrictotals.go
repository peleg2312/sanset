package api

// Totals of the fabric's aggregate objects (UX audit F131): an MDS switch,
// a UCS fabric interconnect and a fabric (A or B, of one site or all), as
// the same ObjPage answer the array and host pages draw with ObjTotals
// (web/src/pages/ObjectPage.tsx). Rx and Tx are the sum of the physical
// ports (a port-channel's own counters are its members' sum and would count
// them twice), busy is the busier direction over the line rate of the ports
// that are up, and the busiest port and its TxWait say whether one link is
// the hot spot. Read from the metrics store only, one range query per line.

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

func init() {
	regObj("mds-switch", objSwitchTotals)
	regObj("fi", objFITotals)
	regObj("fabric", objFabricTotals)
}

// physPorts leaves out the logical port-channels (their counters are the
// sum of their members'): by name, and by the collector's port_kind label.
const physPorts = `port!~"(san-)?port-channel.*",port_kind!="portchannel"`

// fabPort is one switch port from the topology.
type fabPort struct{ Switch, Port, State, Speed string }

// fabCapMBps is the line rate of the physical ports that are up, MB/s.
func fabCapMBps(ps []fabPort) (float64, int) {
	var c float64
	n := 0
	for _, p := range ps {
		if topology.IsPortChannel(p.Port) || portDownState(p.State) {
			continue
		}
		if v := portSpeedMBps(p.Speed); v > 0 {
			c += v
			n++
		}
	}
	return c, n
}

// fabTotalSpecs are the lines of one aggregate over the ports in sel.
func fabTotalSpecs(sel string) []metricSpec {
	th := lim()
	return []metricSpec{
		{Key: "t_rx", Label: "Rx MB/s", Unit: "MB/s", Group: "mbps", Total: true, Q: "sum(sanset_mds_port_rx_bytes_per_second" + sel + ")", Scale: 1e-6,
			LimitLabel: "line rate of its links"},
		{Key: "t_tx", Label: "Tx MB/s", Unit: "MB/s", Group: "mbps", Total: true, Q: "sum(sanset_mds_port_tx_bytes_per_second" + sel + ")", Scale: 1e-6,
			LimitLabel: "line rate of its links"},
		{Key: "t_peak", Label: "Busiest port", Unit: "%", Group: "busy", Total: true, Max: true, Warn: th.PortWarn, Bad: th.PortBad,
			Q: "max(sanset_mds_port_utilization_ratio" + sel + ")", Scale: 100, Note: "the one port nearest its line rate"},
		{Key: "t_txwait", Label: "TxWait, worst port", Unit: "%", Group: "TxWait", Total: true, Max: true, Warn: th.TxWaitWarn, Bad: th.TxWaitBad,
			Q: "max(increase(sanset_mds_port_txwait_total" + sel + "[5m]))", Scale: 2.5e-6 * 100 / 300,
			Note: "share of time a port had frames to send and no credits (slow drain)"},
		{Key: "t_crc", Label: "CRC errors an hour", Unit: "count", Group: "errors", Total: true, NoNormal: true,
			Q: "sum(increase(sanset_mds_port_crc_errors_total" + sel + "[1h]))"},
	}
}

// fabFinish reads the specs and adds the aggregate's busy %: the busier of
// Rx and Tx over the line rate of its ports that are up (capMBps), with the
// same normal and usual range. limit: that line rate is also drawn on Rx and
// Tx (an FI's uplinks; a switch's or fabric's sum of every port would flatten
// the lines to the floor of the chart).
func (s *Server) fabFinish(ctx context.Context, p *ObjPage, sel string, capMBps float64, limit bool, rng time.Duration) {
	ms := s.objMetrics(ctx, fabTotalSpecs(sel), rng)
	var rx, tx *ObjMetric
	for i := range ms {
		switch ms[i].Key {
		case "t_rx":
			rx = &ms[i]
		case "t_tx":
			tx = &ms[i]
		}
		if limit && capMBps > 0 && (ms[i].Key == "t_rx" || ms[i].Key == "t_tx") {
			ms[i].Limit = fp(capMBps)
		}
	}
	if b := busyOf(rx, tx, capMBps); b != nil {
		th := lim()
		b.Tone, b.Note = metricTone(*b, metricSpec{Warn: th.PortWarn, Bad: th.PortBad, Note: b.Note})
		ms = append(ms, *b)
	}
	p.Metrics = ms
}

// busyOf is max(Rx, Tx) as a percent of capMBps, point by point.
func busyOf(rx, tx *ObjMetric, capMBps float64) *ObjMetric {
	if rx == nil || tx == nil || capMBps <= 0 {
		return nil
	}
	pct := func(v float64) float64 { return v / capMBps * 100 }
	by := map[float64]float64{}
	for _, l := range [][][2]float64{rx.Points, tx.Points} {
		for _, pt := range l {
			by[pt[0]] = max(by[pt[0]], pt[1])
		}
	}
	m := ObjMetric{Key: "t_busy", Label: "Busy, all ports", Unit: "%", Group: "busy", Total: true, Limit: fp(100), LimitLabel: "line rate",
		Note: fmt.Sprintf("the busier direction against %s of line rate (its ports that are up)", fmtMBps(capMBps))}
	ts := make([]float64, 0, len(by))
	for t := range by {
		ts = append(ts, t)
	}
	sort.Float64s(ts)
	var sum float64
	for _, t := range ts {
		v := pct(by[t])
		m.Points = append(m.Points, [2]float64{t, v})
		sum += v
		if m.Peak == nil || v > *m.Peak {
			m.Peak, m.PeakAt = fp(v), int64(t)
		}
	}
	if len(m.Points) == 0 {
		return nil
	}
	m.Now, m.Avg = fp(m.Points[len(m.Points)-1][1]), fp(sum/float64(len(m.Points)))
	both := func(a, b *float64) *float64 {
		if a == nil || b == nil {
			return nil
		}
		return fp(pct(max(*a, *b)))
	}
	m.Normal, m.NormalLo, m.NormalHi = both(rx.Normal, tx.Normal), both(rx.NormalLo, tx.NormalLo), both(rx.NormalHi, tx.NormalHi)
	return &m
}

func fmtMBps(v float64) string {
	if v >= 1000 {
		return fmt.Sprintf("%.0f GB/s", v/1000)
	}
	return fmt.Sprintf("%.0f MB/s", v)
}

// portsSel is a selector for these ports of one switch.
func portsSel(sw string, ports []string) string {
	q := make([]string, len(ports))
	for i, p := range ports {
		q[i] = regexp.QuoteMeta(p)
	}
	return "{instance=" + promQ(sw) + ",port=~" + promQ(strings.Join(q, "|")) + "}"
}

// fabPorts reads the switch ports of these switches.
func fabPorts(ctx context.Context, t *topology.Snapshot, switches []string) ([]fabPort, error) {
	if len(switches) == 0 {
		return nil, nil
	}
	args := make([]any, len(switches))
	for i, s := range switches {
		args[i] = s
	}
	rows, err := t.Rows(ctx, `SELECT switch, port, COALESCE(state,'') AS state, COALESCE(speed,'') AS speed FROM switch_ports WHERE switch IN (?`+strings.Repeat(",?", len(switches)-1)+`)`, args...)
	if err != nil {
		return nil, err
	}
	out := make([]fabPort, 0, len(rows))
	for _, r := range rows {
		out = append(out, fabPort{rowStr(r, "switch"), rowStr(r, "port"), rowStr(r, "state"), rowStr(r, "speed")})
	}
	return out, nil
}

// objSwitchTotals answers /api/obj/mds-switch?name=...: the switch's ports together.
func objSwitchTotals(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	name := q.Get("name")
	all, err := t.Switches(ctx)
	if err != nil {
		return nil, err
	}
	var sw *topology.Switch
	for i := range all {
		if all[i].Name == name {
			sw = &all[i]
		}
	}
	if sw == nil {
		return nil, errObjNotFound
	}
	ps, err := fabPorts(ctx, t, []string{name})
	if err != nil {
		return nil, err
	}
	capMBps, n := fabCapMBps(ps)
	p := &ObjPage{Kind: "mds-switch", KindLabel: "MDS switch", Name: name,
		Sub: fmt.Sprintf("Its %d physical ports that are up together (port-channels counted once, through their members)", n),
		Up:  []ObjLink{{Kind: "Fabric", Name: "Fabric " + sw.Fabric, Href: "/fabric"}}}
	s.fabFinish(ctx, p, "{instance="+promQ(name)+","+physPorts+"}", capMBps, false, rng)
	return p, nil
}

// objFabricTotals answers /api/obj/fabric?fabric=A[&fsite=...]: every switch
// of the fabric (of one site when fsite is set) together.
func objFabricTotals(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	fab, site := q.Get("fabric"), q.Get("fsite")
	if fab == "" {
		return nil, objBad("fabric is needed")
	}
	all, err := t.Switches(ctx)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, sw := range all {
		if (sw.Fabric == fab || strings.HasSuffix(sw.Fabric, "/"+fab)) && (site == "" || sw.Site == site) {
			names = append(names, sw.Name)
		}
	}
	if len(names) == 0 {
		return nil, errObjNotFound
	}
	ps, err := fabPorts(ctx, t, names)
	if err != nil {
		return nil, err
	}
	capMBps, n := fabCapMBps(ps)
	label := "Fabric " + fab
	if site != "" {
		label += " (" + site + ")"
	}
	p := &ObjPage{Kind: "fabric", KindLabel: "Fabric", Name: label,
		Sub: fmt.Sprintf("%d switches, %d physical ports up, together", len(names), n)}
	q2 := make([]string, len(names))
	for i, n := range names {
		q2[i] = regexp.QuoteMeta(n)
	}
	s.fabFinish(ctx, p, "{instance=~"+promQ(strings.Join(q2, "|"))+","+physPorts+"}", capMBps, false, rng)
	return p, nil
}

// objFITotals answers /api/obj/fi?domain=...&side=A: the FI's uplinks
// together, read at their MDS end (UCS Central 2.0 gives no port counters):
// the member ports of the MDS port-channels it lands on, and any uplink
// logged in on a port of its own.
func objFITotals(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	dom, side := q.Get("domain"), q.Get("side")
	if dom == "" || side == "" {
		return nil, objBad("domain and side are needed")
	}
	fi, err := t.FIDetail(ctx, dom, side)
	if topology.IsUnknown(err) {
		return nil, errObjNotFound
	}
	if err != nil {
		return nil, err
	}
	bySw := fiMDSPorts(fi)
	p := &ObjPage{Kind: "fi", KindLabel: "UCS fabric interconnect", Name: dom + " FI-" + side,
		Up: []ObjLink{{Kind: "Fabric", Name: "FI " + dom + "/" + side, Href: "/fabric/fi/" + url.PathEscape(dom) + "/" + url.PathEscape(side)}}}
	if len(bySw) == 0 {
		p.Notes = append(p.Notes, "No uplink of this FI is seen logged in on an MDS port yet.")
		return p, nil
	}
	sws := make([]string, 0, len(bySw))
	for sw := range bySw {
		sws = append(sws, sw)
	}
	sort.Strings(sws)
	// One switch (the usual case): one selector. Its uplinks on more
	// switches: the first one's, and a note (no cross-switch sum in one query).
	sw := sws[0]
	ps, err := fabPorts(ctx, t, []string{sw})
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, x := range bySw[sw] {
		want[x] = true
	}
	var mine []fabPort
	for _, x := range ps {
		if want[x.Port] {
			mine = append(mine, x)
		}
	}
	capMBps, n := fabCapMBps(mine)
	p.Sub = fmt.Sprintf("Its %d uplinks that are up together, read at their MDS end (%s)", n, sw)
	if len(sws) > 1 {
		p.Notes = append(p.Notes, fmt.Sprintf("Its uplinks land on %d switches; the totals are those on %s.", len(sws), sw))
	}
	s.fabFinish(ctx, p, portsSel(sw, bySw[sw]), capMBps, true, rng)
	return p, nil
}

// fiMDSPorts is the physical MDS ports an FI's uplinks land on, by switch:
// each port-channel's MDS members, and uplinks logged in on a physical port.
func fiMDSPorts(fi *topology.FIPage) map[string][]string {
	out := map[string][]string{}
	seen := map[string]bool{}
	add := func(sw, port string) {
		if sw == "" || port == "" || topology.IsPortChannel(port) || seen[sw+"/"+port] {
			return
		}
		seen[sw+"/"+port] = true
		out[sw] = append(out[sw], port)
	}
	for _, pc := range fi.PortChannels {
		for _, m := range pc.MDSMembers {
			add(pc.Switch, m)
		}
	}
	for _, u := range fi.Uplinks {
		add(u.Switch, u.SwitchPort)
	}
	for sw := range out {
		sort.Strings(out[sw])
	}
	return out
}
