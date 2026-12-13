package api

// Port traffic history and top ports (NDFC SAN "Performance"): read from
// the MDS counters already in VictoriaMetrics, no new switch commands
// (docs/fabric-pages.md).
//   - /api/fabric/port-history: one port's rx/tx, utilization, TxWait and
//     CRC errors over 24h, 7d or 30d, at most ~300 points per line.
//   - /api/fabric/top: the busiest or most troubled ports of the estate.
//     One query per metric for every port at once (never one per port),
//     cached per window; kind, fabric, site and sort are applied per request.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// portHistRanges are the ranges the port chart offers.
var portHistRanges = map[string]time.Duration{"1h": time.Hour, "3h": 3 * time.Hour, "6h": 6 * time.Hour, "12h": 12 * time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour}

// portHistPoints is the most points one line of the chart gets.
const portHistPoints = 300

// portHistStep is the step for rng: a whole number of 5-minute polls, at
// most portHistPoints points (24h: 5m, 7d: 35m, 30d: 2h25m).
// portHistEnd is the last point of a port's history: at rounded up to the
// step. Truncating it dropped up to a whole step (30 minutes on 7 days), so
// a port busy since then showed nothing of it.
func portHistEnd(at time.Time, step time.Duration) time.Time {
	if e := at.Truncate(step); e.Before(at) {
		return e.Add(step)
	}
	return at
}

func portHistStep(rng time.Duration) time.Duration {
	const poll = 5 * time.Minute
	n := (rng/portHistPoints + poll - 1) / poll
	return max(n, 1) * poll
}

// PortHistory is one port's traffic over a range.
type PortHistory struct {
	Switch, Port, Fabric, Speed, Range string
	Start, End                         int64 // unix seconds
	Step                               int   // seconds
	// [unix seconds, value] per line: Rx and Tx in bytes/s (average of the
	// step), Util in % of line rate, TxWait in % of the step, CRC errors
	// counted in the step.
	Rx, Tx, Util, TxWait, CRC [][2]float64
	// Discards (timeout discards), LinkResets (resets + link failures) and
	// FEC (corrected blocks) counted in the step; DIRL the lowest rate (% of
	// line rate) DIRL let the port run at in the step. Left out when the
	// switch never counted any (DIRL: never limited the port).
	Discards, LinkResets, FEC, DIRL [][2]float64 `json:",omitempty"`
	Errors                          []string     `json:",omitempty"`
}

func (s *Server) portHistory(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	q := r.URL.Query()
	sw, port, rngName := q.Get("switch"), q.Get("port"), q.Get("range")
	if rngName == "" {
		rngName = "24h"
	}
	rng, ok := portHistRanges[rngName]
	if sw == "" || port == "" {
		return nil, httpErr{http.StatusBadRequest, errors.New("switch and port are required")}
	}
	if !ok {
		return nil, httpErr{http.StatusBadRequest, errors.New("range must be 24h, 7d or 30d")}
	}
	if s.Metrics == nil {
		return nil, httpErr{http.StatusServiceUnavailable, errors.New("metrics store not configured")}
	}
	fabric, speed, err := t.SwitchPortInfo(r.Context(), sw, port)
	switch {
	case errors.Is(err, topology.ErrNoSwitch), errors.Is(err, topology.ErrNoPort):
		return nil, httpErr{http.StatusNotFound, fmt.Errorf("%s %s: %w", sw, port, err)}
	case err != nil:
		return nil, err
	}
	sha, _ := s.Snaps.Info()
	// The window ends at the time asked for (a game day's replay time, else
	// now), rounded up to the step: the last minutes, where a busy port's
	// load shows, are in it. The request's values (that time) are kept.
	end := portHistEnd(evalAt(r.Context()), portHistStep(rng))
	v, err := s.portHistCache.get(sha+"|"+sw+"|"+port+"|"+rngName+"|"+strconv.FormatInt(end.Unix(), 10), func() (*PortHistory, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
		defer cancel()
		h, err := s.loadPortHistory(ctx, sw, port, rng, end)
		if err == nil {
			s.portLinkLines(ctx, h, rng, end)
		}
		return h, err
	})
	if err != nil {
		return nil, httpErr{http.StatusBadGateway, err}
	}
	out := *v
	out.Fabric, out.Speed, out.Range = fabric, speed, rngName
	return &out, nil
}

// loadPortHistory runs five range queries (one per line) for one port.
func (s *Server) loadPortHistory(ctx context.Context, sw, port string, rng time.Duration, end time.Time) (*PortHistory, error) {
	step := portHistStep(rng)
	start := end.Add(-rng)
	sel := fmt.Sprintf(`{instance=%s,port=%s}`, strconv.Quote(sw), strconv.Quote(port))
	win := fmt.Sprintf("[%ds]", int(step.Seconds()))
	// An increase over the step, left out where implausible (a counter
	// reset or a series' first sample), as counterStep does for 15 minutes.
	inc := func(m string) string {
		return fmt.Sprintf("max by (instance, port) (increase(%s%s%s) <= %g)", m, sel, win, counterPerSec[m]*2*step.Seconds())
	}
	// "by (instance, port)" keeps the port's labels on the answer, and busy is
	// read as a ratio and made a percent here: a game day's simulated numbers
	// (gameday.Overlay) are matched by label and given in the metric's unit.
	qs := []string{
		"max by (instance, port) (avg_over_time(sanset_mds_port_rx_bytes_per_second" + sel + win + "))",
		"max by (instance, port) (avg_over_time(sanset_mds_port_tx_bytes_per_second" + sel + win + "))",
		"max by (instance, port) (avg_over_time(sanset_mds_port_utilization_ratio" + sel + win + "))",
		inc("sanset_mds_port_txwait_total"),
		inc("sanset_mds_port_crc_errors_total"),
	}
	names := []string{"rx", "tx", "utilization", "TxWait", "CRC errors"}
	res := make([][][2]float64, len(qs))
	errs := make([]error, len(qs))
	fns := make([]func(), len(qs))
	for i, q := range qs {
		fns[i] = func() {
			ser, err := s.Metrics.QueryRange(ctx, q, start, end, step)
			if err != nil {
				errs[i] = err
				return
			}
			res[i] = [][2]float64{}
			if len(ser) > 0 {
				res[i] = ser[0].Points
			}
		}
	}
	parallel(fns...)
	out := &PortHistory{Switch: sw, Port: port, Start: start.Unix(), End: end.Unix(), Step: int(step.Seconds()),
		Rx: res[0], Tx: res[1], Util: res[2], TxWait: res[3], CRC: res[4]}
	failed := 0
	for i, err := range errs {
		if err != nil {
			failed++
			out.Errors = append(out.Errors, names[i]+": "+err.Error())
		}
	}
	if failed == len(qs) {
		return nil, errs[0]
	}
	// TxWait ticks (2.5 µs) in the step as % of the step.
	tw := make([][2]float64, 0, len(out.TxWait))
	for _, p := range out.TxWait {
		tw = append(tw, [2]float64{p[0], round2(min(p[1]*2.5e-6/step.Seconds()*100, 100))})
	}
	out.TxWait = tw
	util := make([][2]float64, len(out.Util)) // a copy: the answer's points may be shared
	for i, p := range out.Util {
		util[i] = [2]float64{p[0], round2(p[1] * 100)}
	}
	out.Util = util
	for _, l := range []*[][2]float64{&out.Rx, &out.Tx, &out.Util, &out.CRC} {
		if *l == nil {
			*l = [][2]float64{}
		}
	}
	return out, nil
}

// TopPort is one port in the top ports list.
type TopPort struct {
	Switch, Fabric, Port, Speed  string
	Kind                         string // host | storage | isl | other
	Link                         string // what the congestion page calls it: host | array | isl | fi | other
	Attached                     string // ESXi host, "PowerMax 0001... FA-1D:4", "UCS FI dom/A", "ISL", or a WWPN
	Host                         string // vc/host of the first ESXi HBA, for its link
	Hosts                        int    // ESXi hosts logged in on the port (more than one behind a UCS FI)
	FI                           string // "domain/A" when a UCS FI logs in on it
	WWPN                         string
	Array, ArrayPort             string  `json:",omitempty"`
	RxAvg, RxPeak, TxAvg, TxPeak float64 // bytes/s in the window (peak: the highest 5-minute sample)
	Util, UtilPeak               float64 // 0-1, average and peak; 0 when the speed is unknown
	TxWaitPct                    float64 // % of the window the port waited for credits
	CRC                          float64 // CRC errors in the window
	// Member: the port-channel this port is a member of ("" when none). A
	// member has no login of its own: what it connects to is its channel's
	// (Link, Kind, FI, Hosts copied from it; UX audit F132).
	Member string `json:",omitempty"`
}

type topSet struct {
	Ports  []TopPort
	Errors []string
	TxWait bool // some switch reports TxWait
	At     time.Time
}

// TopPortsResp is the answer of /api/fabric/top.
type TopPortsResp struct {
	Ports                    []TopPort
	Total                    int            // ports that match and have something to show for the metric
	Kinds                    map[string]int // per kind, with the other filters (for the chips)
	By, Kind, Window, Fabric string
	UtilWarn, UtilBad        float64 // 0-1
	TxWait                   bool
	// PortsRead: ports with any traffic number in the window (all kinds, fabrics, sites). 0 means
	// nothing was read from the switches yet: "not read", not "no busy port".
	PortsRead int
	// SwitchPorts is the fabric pages' one port universe (UX audit F136): the
	// physical ports of the polled switches (port-channels left out), as on
	// /fabric, the switch page and Switch inventory, with the site and fabric
	// filters. Channels: rows of Total that are port-channels, not ports.
	SwitchPorts, Channels int
	Errors                []string
	At                    time.Time
}

var topWindows = map[string]time.Duration{"1h": time.Hour, "24h": 24 * time.Hour}

func (s *Server) topPorts(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	q := r.URL.Query()
	by, kind, win := orDefault(q.Get("by"), "load"), orDefault(q.Get("kind"), "all"), orDefault(q.Get("window"), "24h")
	if by != "load" && by != "errors" && by != "txwait" {
		return nil, httpErr{http.StatusBadRequest, errors.New("by must be load, errors or txwait")}
	}
	if kind != "all" && kind != "host" && kind != "storage" && kind != "isl" {
		return nil, httpErr{http.StatusBadRequest, errors.New("kind must be all, host, storage or isl")}
	}
	if _, ok := topWindows[win]; !ok {
		return nil, httpErr{http.StatusBadRequest, errors.New("window must be 1h or 24h")}
	}
	if s.Metrics == nil {
		return nil, httpErr{http.StatusServiceUnavailable, errors.New("metrics store not configured")}
	}
	site, err := siteParam(w, r, t)
	if err != nil {
		return nil, err
	}
	sha, _ := s.Snaps.Info()
	set, err := s.topCache.get(sha+"|"+win, func() (*topSet, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.loadTopPorts(ctx, t, win)
	})
	if err != nil {
		return nil, httpErr{http.StatusBadGateway, err}
	}
	var swSite map[string]string
	if site != "" {
		swSite = t.SiteMap(r.Context(), topology.SiteSwitch)
	}
	return topView(set, by, kind, win, q.Get("fabric"), strings.TrimSpace(q.Get("q")), site, swSite, intParam(r, "limit", 50, 500)), nil
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

// loadTopPorts reads every port's numbers over win: eight queries, each
// over every port at once.
func (s *Server) loadTopPorts(ctx context.Context, t *topology.Snapshot, win string) (*topSet, error) {
	type portsInfo struct {
		ports []topology.FabricPort
		extra map[string]topology.PortExtra
	}
	pv, err := s.pageCache.get(t, "topports-ports", func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		ports, err := t.FabricPorts(ctx)
		if err != nil {
			return nil, err
		}
		ex, err := t.PortExtras(ctx)
		return portsInfo{ports, ex}, err
	})
	if err != nil {
		return nil, err
	}
	pi := pv.(portsInfo)
	key := func(l map[string]string) string { return l["instance"] + "/" + l["port"] }
	by := "max by (instance, port) "
	ov := func(fn, m string) string { return by + "(" + fn + "(" + m + "[" + win + "]))" }
	qs := []string{
		ov("avg_over_time", "sanset_mds_port_rx_bytes_per_second"),
		ov("max_over_time", "sanset_mds_port_rx_bytes_per_second"),
		ov("avg_over_time", "sanset_mds_port_tx_bytes_per_second"),
		ov("max_over_time", "sanset_mds_port_tx_bytes_per_second"),
		ov("avg_over_time", "sanset_mds_port_utilization_ratio"),
		ov("max_over_time", "sanset_mds_port_utilization_ratio"),
		by + "(" + counterInc("sanset_mds_port_txwait_total", "", win) + ")",
		by + "(" + counterInc("sanset_mds_port_crc_errors_total", "", win) + ")",
	}
	names := []string{"rx", "rx peak", "tx", "tx peak", "utilization", "utilization peak", "TxWait", "CRC errors"}
	vals := make([]map[string]float64, len(qs))
	errs := make([]error, len(qs))
	fns := make([]func(), len(qs))
	for i, q := range qs {
		fns[i] = func() { vals[i], errs[i] = s.instant(ctx, q, key) }
	}
	parallel(fns...)
	out := &topSet{At: time.Now().UTC(), TxWait: len(vals[6]) > 0}
	failed := 0
	for i, err := range errs {
		if err != nil {
			failed++
			out.Errors = append(out.Errors, names[i]+": "+err.Error())
		}
	}
	if failed == len(qs) {
		return nil, errs[0]
	}
	out.Ports = topRows(pi.ports, pi.extra, vals, topWindows[win])
	if pcs, err := t.PortChannels(ctx); err == nil {
		topMembers(out.Ports, pcs.MemberOf)
	}
	return out, nil
}

// topMembers marks each port-channel member with its channel and gives it
// what the channel connects to (an FI, an ISL), so a busy FI uplink member
// does not read "nothing logged in". Pure, for tests.
func topMembers(ports []TopPort, memberOf map[string]string) {
	at := make(map[string]int, len(ports))
	for i, p := range ports {
		at[p.Switch+"/"+p.Port] = i
	}
	for i := range ports {
		p := &ports[i]
		pc := memberOf[p.Switch+"/"+p.Port]
		if pc == "" {
			continue
		}
		p.Member = pc
		if j, ok := at[p.Switch+"/"+pc]; ok && p.Host == "" && p.Array == "" {
			c := ports[j]
			p.Link, p.Kind, p.FI, p.Hosts = c.Link, c.Kind, c.FI, c.Hosts
			if p.Attached == "" || strings.HasPrefix(p.Attached, "UCS FI ") {
				p.Attached = c.Attached
			}
		}
	}
}

// topKind maps the congestion page's port kind onto the top ports chips:
// a UCS FI uplink carries host HBAs, so it counts as a host port.
func topKind(link string, ex topology.PortExtra) string {
	switch {
	case link == "isl" || link == "core": // an NPV MDS's uplink is a link to another switch
		return "isl"
	case link == "array":
		return "storage"
	case link == "host" || link == "fi" || ex.Hosts > 0:
		return "host"
	}
	return "other"
}

// topRows joins the ports with their numbers. Pure, for tests. vals are
// rx avg, rx peak, tx avg, tx peak, util avg, util peak, TxWait ticks, CRC.
func topRows(ports []topology.FabricPort, extra map[string]topology.PortExtra, vals []map[string]float64, win time.Duration) []TopPort {
	out := make([]TopPort, 0, len(ports))
	for _, p := range ports {
		k := p.Switch + "/" + p.Port
		ex := extra[k]
		link := portKind(p)
		if link == "other" && ex.FI != "" {
			link = "fi"
		}
		tp := TopPort{Switch: p.Switch, Fabric: p.Fabric, Port: p.Port, Speed: ex.Speed, Link: link, Kind: topKind(link, ex),
			Host: p.Host, Hosts: ex.Hosts, FI: ex.FI, WWPN: p.WWPN, Array: p.Array, ArrayPort: p.ArrayPort,
			RxAvg: vals[0][k], RxPeak: vals[1][k], TxAvg: vals[2][k], TxPeak: vals[3][k],
			Util: round4(vals[4][k]), UtilPeak: round4(vals[5][k]),
			TxWaitPct: round2(min(vals[6][k]*2.5e-6/win.Seconds()*100, 100)), CRC: vals[7][k]}
		tp.Attached = attachedName(p, link)
		if link == "fi" && ex.FI != "" {
			tp.Attached = "UCS FI " + ex.FI
		}
		if p.LastSeen {
			tp.Attached += " (last seen)"
		}
		out = append(out, tp)
	}
	return out
}

func round4(v float64) float64 { return math.Round(v*1e4) / 1e4 }

// topScore is what a row is ranked by; 0 leaves it out.
func topScore(p TopPort, by string) float64 {
	switch by {
	case "errors":
		return p.CRC
	case "txwait":
		return p.TxWaitPct
	}
	// A switch release that sends utilization but no byte rates still ranks by how busy its ports are.
	if v := max(p.RxAvg, p.TxAvg); v > 0 {
		return v
	}
	return p.Util
}

// topView filters, counts, ranks and cuts the cached set. Pure, for tests.
// load ranks by utilization (fair across 8G and 64G links), then by bytes.
func topView(set *topSet, by, kind, win, fabric, q, site string, swSite map[string]string, limit int) *TopPortsResp {
	out := &TopPortsResp{Ports: []TopPort{}, Kinds: map[string]int{"all": 0, "host": 0, "storage": 0, "isl": 0},
		By: by, Kind: kind, Window: win, Fabric: fabric, UtilWarn: lim().PortWarn / 100, UtilBad: lim().PortBad / 100,
		TxWait: set.TxWait, Errors: set.Errors, At: set.At}
	for _, p := range set.Ports {
		if p.RxAvg > 0 || p.TxAvg > 0 || p.Util > 0 || p.CRC > 0 || p.TxWaitPct > 0 {
			out.PortsRead++
		}
	}
	ql := strings.ToLower(q)
	var rows []TopPort
	for _, p := range set.Ports {
		if site != "" && swSite[p.Switch] != site || fabric != "" && p.Fabric != fabric {
			continue
		}
		if !isPortChannel(p.Port) {
			out.SwitchPorts++
		}
		if topScore(p, by) <= 0 {
			continue
		}
		if ql != "" && !strings.Contains(strings.ToLower(p.Switch+" "+p.Port+" "+p.Attached+" "+p.Host+" "+p.WWPN+" "+p.FI), ql) {
			continue
		}
		out.Kinds["all"]++
		if _, ok := out.Kinds[p.Kind]; ok {
			out.Kinds[p.Kind]++
		}
		if kind == "all" || p.Kind == kind {
			rows = append(rows, p)
			if isPortChannel(p.Port) {
				out.Channels++
			}
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if by == "load" && a.Util != b.Util {
			return a.Util > b.Util
		}
		if sa, sb := topScore(a, by), topScore(b, by); sa != sb {
			return sa > sb
		}
		if a.Switch != b.Switch {
			return a.Switch < b.Switch
		}
		return a.Port < b.Port
	})
	out.Total = len(rows)
	if len(rows) > limit {
		rows = rows[:limit]
	}
	out.Ports = append(out.Ports, rows...)
	return out
}

// isPortChannel: a logical port-channel interface, not a physical port.
func isPortChannel(port string) bool { return strings.HasPrefix(strings.ToLower(port), "port-channel") }

// everCounted: a line that ever counted something, else nil (left out).
func everCounted(pts [][2]float64) [][2]float64 {
	for _, p := range pts {
		if p[1] != 0 {
			return pts
		}
	}
	return nil
}

// dirlLimited: the DIRL line when DIRL held the port under 100 % at some point.
func dirlLimited(pts [][2]float64) [][2]float64 {
	for _, p := range pts {
		if p[1] < 100 {
			return pts
		}
	}
	return nil
}

// portLinkLines adds the link counters to a port's history for its chart:
// timeout discards, link resets, FEC corrected blocks and DIRL. Optional
// lines (most ports never count them); "what changed" reads them on its own
// (vmrises_link.go), so loadPortHistory stays five queries.
func (s *Server) portLinkLines(ctx context.Context, h *PortHistory, rng time.Duration, end time.Time) {
	step := portHistStep(rng)
	start := end.Add(-rng)
	sel := fmt.Sprintf(`{instance=%s,port=%s}`, strconv.Quote(h.Switch), strconv.Quote(h.Port))
	win := fmt.Sprintf("[%ds]", int(step.Seconds()))
	inc := func(m string) string {
		return fmt.Sprintf("max by (instance, port) (increase(%s%s%s) <= %g)", m, sel, win, counterPerSec[m]*2*step.Seconds())
	}
	qs := []string{inc("sanset_mds_port_timeout_discards_total"), inc("sanset_mds_port_link_resets_total"), inc("sanset_mds_port_fec_corrected_total"),
		"min by (instance, port) (min_over_time(sanset_mds_port_dirl_rate_percent" + sel + win + "))"}
	res := make([][][2]float64, len(qs))
	fns := make([]func(), len(qs))
	for i, q := range qs {
		fns[i] = func() {
			if ser, err := s.Metrics.QueryRange(ctx, q, start, end, step); err == nil && len(ser) > 0 {
				res[i] = ser[0].Points
			}
		}
	}
	parallel(fns...)
	h.Discards, h.LinkResets, h.FEC, h.DIRL = everCounted(res[0]), everCounted(res[1]), everCounted(res[2]), dirlLimited(res[3])
}
