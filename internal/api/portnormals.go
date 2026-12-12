package api

// Port traffic off its normal (docs/port-normals.md). The seasonal normals in
// anomaly.go cover storage groups, volumes and VMs; this does the same for
// ports: every MDS switch port, PowerMax front-end port and NetApp FC LIF and
// FC port, against the port's own normal for this hour of the week.
//
//   - Normal: the median of the same hour in each of the last 4 weeks, and a
//     robust spread (1.4826 x the median absolute deviation, with floors), so
//     one odd week (a holiday, last week's incident) does not move it.
//   - One range read per metric gives all 4 weeks (step one week). Across a
//     DST change the weeks are not 7 x 24 h apart on the wall clock
//     (seasonBack): then one short read per week instead.
//   - Normals are kept for the hour; the numbers now (last 15 minutes, or
//     the last hour for error counters) for a minute. Warmed.
//   - Only ports with a number now are judged: a port not read is never
//     compared as zero. A port with fewer than learn_days of weeks with data
//     is learning and judged by nothing.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/incidents"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/topology"
)

// portSeasons is how many past weeks (or days, while learn_days < 7) make a port's normal.
const portSeasons = 4

// portRatioMin: a port is off normal only at this many times its usual number (or under 1/portRatioMin for a drop).
const portRatioMin = 2.0

// portFam is one number judged per port.
type portFam struct {
	Key   string // rx, tx, util, crc, discards, txwait, rxwait, resets, fe_mbs, fe_busy, lif_rx, lif_tx, fcp_util
	Kind  string // switch | powermax | netapp
	What  string // for people: "receive traffic"
	Unit  string // B/s, MB/s, %, /h, % of time
	By    string // labels the reads group by
	hist  string // the hour's value, evaluated at the hour's end
	now   string // the value now, same unit before scale
	scale float64
	floor float64 // the least value (now, or normal for a drop) that is news
	spr   float64 // the least spread
	count bool    // an error count: usually none
	low   bool    // a drop to under 1/portRatioMin counts too (traffic)
	key   func(l map[string]string) string
}

func gaugeFam(key, kind, what, unit, by, metric string, scale, floor float64, low bool, k func(map[string]string) string) portFam {
	b := "max by (" + by + ") "
	return portFam{Key: key, Kind: kind, What: what, Unit: unit, By: by,
		hist:  b + "(avg_over_time(" + metric + "[1h]))",
		now:   b + "(avg_over_time(" + metric + "[15m]))",
		scale: scale, floor: floor, spr: floor / 4, low: low, key: k}
}

// mdsCountFam is an MDS counter per hour: the hour's plausible 15-minute
// steps (counterInc), and the last hour now (one 15-minute step is too
// short for a count of a few errors an hour).
func mdsCountFam(key, what, unit, metric string, scale, floor float64) portFam {
	b := "max by (instance, port) "
	q := b + "(" + counterInc(metric, "", "1h") + ")"
	return portFam{Key: key, Kind: "switch", What: what, Unit: unit, By: "instance, port", hist: q, now: q,
		scale: scale, floor: floor, spr: floor / 3, count: true, key: swPortKey}
}

func swPortKey(l map[string]string) string { return l["instance"] + "/" + l["port"] }
func pnFEKey(l map[string]string) string   { return l["array"] + "/" + l["id"] }
func lifKey(l map[string]string) string {
	svm := l["svm"]
	if svm == "" {
		svm = l["vserver"]
	}
	return l["cluster"] + "/" + svm + "/" + l["lif"]
}
func fcpKey(l map[string]string) string { return l["cluster"] + "/" + l["node"] + "/" + l["port"] }

// ticksPctHour turns TxWait/RxWait ticks (2.5 µs) in an hour into % of the time.
const ticksPctHour = 2.5e-6 / 3600 * 100

var portFams = []portFam{
	gaugeFam("rx", "switch", "receive traffic", "B/s", "instance, port", "sanset_mds_port_rx_bytes_per_second", 1, 20e6, true, swPortKey),
	gaugeFam("tx", "switch", "send traffic", "B/s", "instance, port", "sanset_mds_port_tx_bytes_per_second", 1, 20e6, true, swPortKey),
	gaugeFam("util", "switch", "utilization", "%", "instance, port", "sanset_mds_port_utilization_ratio", 100, 10, false, swPortKey),
	mdsCountFam("crc", "CRC errors", "/h", "sanset_mds_port_crc_errors_total", 1, 10),
	mdsCountFam("discards", "timeout discards", "/h", "sanset_mds_port_timeout_discards_total", 1, 5),
	mdsCountFam("resets", "link resets (credit loss)", "/h", "sanset_mds_port_credit_loss_total", 1, 1),
	mdsCountFam("txwait", "TxWait", "% of time", "sanset_mds_port_txwait_total", ticksPctHour, 1),
	mdsCountFam("rxwait", "RxWait", "% of time", "sanset_mds_port_rxwait_total", ticksPctHour, 1),
	gaugeFam("fe_mbs", "powermax", "traffic", "MB/s", "array, id", "sanset_powermax_fe_port_host_mbs", 1, 20, true, pnFEKey),
	gaugeFam("fe_busy", "powermax", "busy time", "%", "array, id", "sanset_powermax_fe_port_percent_busy", 1, 20, false, pnFEKey),
	gaugeFam("lif_rx", "netapp", "read traffic", "B/s", "cluster, svm, vserver, lif", "fcp_lif_read_data", 1, 20e6, true, lifKey),
	gaugeFam("lif_tx", "netapp", "write traffic", "B/s", "cluster, svm, vserver, lif", "fcp_lif_write_data", 1, 20e6, true, lifKey),
	gaugeFam("fcp_util", "netapp", "FC port use", "%", "cluster, node, port", "fcp_util_percent", 1, 20, false, fcpKey),
}

// portNormal is one port's normal for one number.
type portNormal struct {
	Median, Spread float64
	Seasons        int
}

// robustNormal is the median of the weekly values and 1.4826 x their median
// absolute deviation; when that is 0 (most weeks equal) the mean absolute
// deviation stands in (docs/outliers.md, same statistics).
func robustNormal(v []float64) (med, spread float64) {
	if len(v) == 0 {
		return 0, 0
	}
	med = median(v)
	dev := make([]float64, len(v))
	sum := 0.0
	for i, x := range v {
		dev[i] = math.Abs(x - med)
		sum += dev[i]
	}
	spread = 1.4826 * median(dev)
	if spread == 0 {
		spread = 1.2533 * sum / float64(len(v))
	}
	return med, spread
}

// portJudge is how far now is from a port's normal: the score (spreads from
// the median), the ratio (0 when the normal is 0) and whether that is off
// normal: past anomaly_z spreads, portRatioMin times the normal (or under
// 1/portRatioMin of it for a drop) and over the family's floor.
func portJudge(f portFam, now float64, n portNormal, z float64) (score, ratio float64, dir string) {
	spread := math.Max(math.Max(n.Spread, 0.1*n.Median), f.spr)
	score = (now - n.Median) / spread
	if n.Median > 0 {
		ratio = now / n.Median
	}
	switch {
	case now >= f.floor && score >= z && (n.Median == 0 || ratio >= portRatioMin):
		dir = "high"
	case f.low && n.Median >= f.floor && -score >= z && now*portRatioMin*2 <= n.Median:
		dir = "low" // under a quarter of its usual traffic
	}
	score = math.Max(-99, math.Min(score, 99))
	return math.Round(score*100) / 100, math.Round(ratio*100) / 100, dir
}

// portWeeks are the times the past seasons' hour ends at: the hour starting
// at anchor, w seasons back on the wall clock (seasonBack), oldest first.
// even: they are exactly one period apart, so one range read with that step
// gets them all.
func portWeeks(anchor time.Time, period time.Duration, n int) (ts []time.Time, even bool) {
	end := anchor.Add(time.Hour)
	for w := n; w >= 1; w-- {
		ts = append(ts, end.Add(-seasonBack(anchor, w, period)))
	}
	even = true
	for i := 1; i < len(ts); i++ {
		if ts[i].Sub(ts[i-1]) != period {
			even = false
		}
	}
	return ts, even
}

// portNormalSet is every port's normal for the hour starting at Anchor, per family key.
type portNormalSet struct {
	Anchor   time.Time
	By       map[string]map[string]portNormal // family -> port key -> normal
	Learning int
	Errors   []string
}

func (n *portNormalSet) empty() bool {
	for _, m := range n.By {
		if len(m) > 0 {
			return false
		}
	}
	return n.Learning == 0
}

// loadPortNormals reads the past seasons of every family: one range read per
// family (per week across a DST change).
func (s *Server) loadPortNormals(ctx context.Context, anchor time.Time) *portNormalSet {
	period, need := season(lim())
	weeks, even := portWeeks(anchor, period, max(portSeasons, need))
	out := &portNormalSet{Anchor: anchor, By: map[string]map[string]portNormal{}}
	vals := make([]map[string][]float64, len(portFams))
	errs := make([]error, len(portFams))
	var fns []func()
	for i, f := range portFams {
		fns = append(fns, func() {
			m := map[string][]float64{}
			add := func(ser []metrics.Series) {
				for _, x := range ser {
					k := f.key(x.Labels)
					for _, p := range x.Points {
						if !math.IsNaN(p[1]) {
							m[k] = append(m[k], p[1]*f.scale)
						}
					}
				}
			}
			if even {
				ser, err := s.Metrics.QueryRange(ctx, f.hist, weeks[0], weeks[len(weeks)-1], period)
				errs[i] = err
				add(ser)
			} else {
				for _, t := range weeks {
					ser, err := s.Metrics.QueryRange(ctx, f.hist, t, t, time.Minute)
					if err != nil {
						errs[i] = err
						break
					}
					add(ser)
				}
			}
			vals[i] = m
		})
	}
	parallel(fns...)
	for i, f := range portFams {
		if errs[i] != nil {
			out.Errors = append(out.Errors, "normal of "+f.Kind+" "+f.What+": "+errs[i].Error())
		}
		by := map[string]portNormal{}
		for k, v := range vals[i] {
			if len(v) < need {
				out.Learning++
				continue
			}
			med, spr := robustNormal(v)
			by[k] = portNormal{Median: med, Spread: spr, Seasons: len(v)}
		}
		out.By[f.Key] = by
	}
	return out
}

// PortOff is one port off its normal for this hour of the week.
type PortOff struct {
	Kind string // switch | powermax | netapp
	// The switch port: the port itself, or where the array port logs in (FLOGI/FCNS).
	Switch, Fabric, Port string `json:",omitempty"`
	// The array and its port: the PowerMax FE port, the NetApp "svm/lif" or "node/port".
	Array     string `json:",omitempty"`
	ArrayPort string `json:",omitempty"`
	Link      string `json:",omitempty"` // switch ports: host | array | fi | isl | core | other
	Attached  string // who is on the other end, for people
	Host      string `json:",omitempty"` // vc/host for a host HBA
	Hosts     int    `json:",omitempty"` // hosts behind a UCS FI uplink
	Metric    string // the worst family key
	What      string
	Unit      string
	Dir       string  // high | low
	Now       float64 // in Unit
	Normal    float64 // the median of the same hour, past weeks
	Spread    float64
	Ratio     float64  // Now / Normal (0 when the normal is 0)
	Score     float64  // spreads from the normal
	Seasons   int      // weeks with data
	Also      []string `json:",omitempty"` // other numbers off normal on the same port
	Text      string
	Element   string `json:"-"` // for incidents
}

type portOffResp struct {
	Rows       []PortOff
	Total      int    // rows that match the filters
	Off        int    // every port off normal
	Judged     int    // port numbers with a normal and a value now
	Learning   int    // port numbers with too few weeks of history
	Hour       string // "Tuesday 10:00": the hour of the week compared
	Kinds      map[string]int
	Unread     []string `json:",omitempty"` // families with no number now: not judged, never zero
	Errors     []string `json:",omitempty"`
	Anchor, At time.Time
}

// portLookup finds the switch port behind an array port and what is on a switch port.
type portLookup struct {
	ports map[string]topology.FabricPort // switch/port
	extra map[string]topology.PortExtra
	arr   map[string]topology.FabricPort // array/arrayport (PowerMax "FA-1D:4", NetApp "svm/lif")
}

func newPortLookup(ports []topology.FabricPort, extra map[string]topology.PortExtra) *portLookup {
	l := &portLookup{ports: map[string]topology.FabricPort{}, extra: extra, arr: map[string]topology.FabricPort{}}
	for _, p := range ports {
		l.ports[p.Switch+"/"+p.Port] = p
		if p.Array != "" && p.ArrayPort != "" {
			l.arr[p.Array+"/"+p.ArrayPort] = p
		}
	}
	return l
}

// hourStart is the start of now's hour on the local clock (zones with a
// 30- or 45-minute offset included).
func hourStart(now time.Time) time.Time {
	l := now.In(time.Local)
	return time.Date(l.Year(), l.Month(), l.Day(), l.Hour(), 0, 0, 0, time.Local)
}

// portHourText is the hour compared, for people: "Tuesday 10:00".
func portHourText(anchor time.Time) string {
	l := anchor.In(time.Local)
	return l.Format("Monday 15:04")
}

func fmtPortVal(v float64, unit string) string {
	switch unit {
	case "B/s":
		return rateText(v)
	case "MB/s":
		return rateText(v * 1e6)
	case "%":
		return fmt.Sprintf("%.0f%%", v)
	case "% of time":
		return fmt.Sprintf("%.1f%% of the time", v)
	case "/h":
		return fmt.Sprintf("%s an hour", formatCount(v))
	}
	return fmt.Sprintf("%.2f %s", v, unit)
}

func rateText(bps float64) string {
	switch {
	case bps >= 1e9:
		return fmt.Sprintf("%.1f GB/s", bps/1e9)
	case bps >= 1e6:
		return fmt.Sprintf("%.0f MB/s", bps/1e6)
	case bps >= 1e3:
		return fmt.Sprintf("%.0f KB/s", bps/1e3)
	}
	return fmt.Sprintf("%.0f B/s", bps)
}

func formatCount(v float64) string {
	if v < 10 {
		return fmt.Sprintf("%.1f", v)
	}
	return fmt.Sprintf("%.0f", v)
}

// portOffText: "mds-a1 fc1/4: 4.2x its usual Tuesday 10:00 receive traffic (1.3 GB/s, usually 310 MB/s)".
func portOffText(name string, f portFam, now float64, n portNormal, ratio float64, dir, hour string) string {
	switch {
	case dir == "low":
		return fmt.Sprintf("%s: %s %s, usually %s on %s", name, f.What, fmtPortVal(now, f.Unit), fmtPortVal(n.Median, f.Unit), hour)
	case n.Median == 0 || ratio == 0:
		return fmt.Sprintf("%s: %s %s, usually none on %s", name, f.What, fmtPortVal(now, f.Unit), hour)
	}
	return fmt.Sprintf("%s: %.1fx its usual %s %s (%s, usually %s)", name, ratio, hour, f.What, fmtPortVal(now, f.Unit), fmtPortVal(n.Median, f.Unit))
}

// judgePortNormals compares the numbers now with the normals. Pure, for tests:
// now is family key -> port key -> value (already scaled). One row per
// port, its worst number first; the others in Also.
func judgePortNormals(norms *portNormalSet, now map[string]map[string]float64, lk *portLookup, z float64) (rows []PortOff, judged int) {
	hour := portHourText(norms.Anchor)
	byPort := map[string]*PortOff{}
	var order []string
	// A port-channel member's traffic is its channel's: judged on the channel (errors stay per member).
	chanRead := map[string]bool{}
	for k := range now["rx"] {
		if p, ok := lk.ports[k]; ok && topology.IsPortChannel(p.Port) {
			chanRead[k] = true
		}
	}
	for _, f := range portFams {
		nm := norms.By[f.Key]
		for k, v := range now[f.Key] {
			n, ok := nm[k]
			if !ok {
				continue
			}
			if p, ok := lk.ports[k]; ok && p.Channel != "" && !f.count && chanRead[p.Switch+"/"+p.Channel] {
				continue
			}
			judged++
			score, ratio, dir := portJudge(f, v, n, z)
			if dir == "" {
				continue
			}
			id := f.Kind + "\x00" + k
			r := byPort[id]
			if r != nil && r.Score >= math.Abs(score) {
				r.Also = append(r.Also, f.What)
				continue
			}
			nr := portRow(f, k, lk)
			nr.Metric, nr.What, nr.Unit, nr.Dir = f.Key, f.What, f.Unit, dir
			nr.Now, nr.Normal, nr.Spread, nr.Ratio, nr.Score, nr.Seasons = round3(v), round3(n.Median), round3(n.Spread), ratio, math.Abs(score), n.Seasons
			nr.Text = portOffText(portName(nr), f, v, n, ratio, dir, hour)
			if r != nil {
				nr.Also = append(r.Also, r.What)
			} else {
				order = append(order, id)
			}
			byPort[id] = &nr
		}
	}
	for _, id := range order {
		r := byPort[id]
		sort.Strings(r.Also)
		rows = append(rows, *r)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Score != rows[j].Score {
			return rows[i].Score > rows[j].Score
		}
		return portName(rows[i]) < portName(rows[j])
	})
	return rows, judged
}

func portName(r PortOff) string {
	switch r.Kind {
	case "powermax":
		return arrayName(r.Array) + " " + r.ArrayPort
	case "netapp":
		return "NetApp " + r.Array + " " + r.ArrayPort
	}
	return r.Switch + " " + r.Port
}

// portRow fills where the port is and who is on it.
func portRow(f portFam, k string, lk *portLookup) PortOff {
	r := PortOff{Kind: f.Kind}
	switch f.Kind {
	case "switch":
		sw, port, _ := strings.Cut(k, "/")
		r.Switch, r.Port, r.Element = sw, port, "port:"+k
		if p, ok := lk.ports[k]; ok {
			kind := portKind(p)
			r.Fabric, r.Link, r.Attached, r.Host = p.Fabric, kind, attachedName(p, kind), p.Host
			r.Array, r.ArrayPort = arrayOf(p, kind), arrayPortOf(p, kind)
			if ex := lk.extra[k]; ex.Hosts > 1 || kind == "fi" {
				r.Hosts = ex.Hosts
			}
		}
	case "powermax":
		a, id, _ := strings.Cut(k, "/")
		r.Array, r.ArrayPort, r.Element = a, id, "director:"+a+"/"+topology.Director(id)
		r.Attached = "not logged in to a known switch port"
		if p, ok := lk.arr[k]; ok {
			r.Switch, r.Fabric, r.Port = p.Switch, p.Fabric, p.Port
			r.Attached = p.Switch + " " + p.Port
		}
	case "netapp":
		parts := strings.SplitN(k, "/", 3)
		r.Array, r.ArrayPort, r.Element = parts[0], strings.Join(parts[1:], "/"), "ontap:"+parts[0]
		r.Attached = "FC port"
		if f.Key != "fcp_util" {
			r.Attached = "not logged in to a known switch port"
			if p, ok := lk.arr[k]; ok {
				r.Switch, r.Fabric, r.Port = p.Switch, p.Fabric, p.Port
				r.Attached = p.Switch + " " + p.Port
			}
		}
	}
	return r
}

// portNowSet is every port's number now, per family.
type portNowSet struct {
	By     map[string]map[string]float64
	Unread []string
	Errors []string
}

func (s *Server) loadPortNow(ctx context.Context, at time.Time) *portNowSet {
	out := &portNowSet{By: map[string]map[string]float64{}}
	vals := make([]map[string]float64, len(portFams))
	errs := make([]error, len(portFams))
	fns := make([]func(), len(portFams))
	for i, f := range portFams {
		fns[i] = func() {
			ser, err := s.Metrics.QueryRange(ctx, f.now, at, at, time.Minute)
			errs[i] = err
			m := map[string]float64{}
			for _, x := range ser {
				if v, ok := lastPoint(x); ok {
					m[f.key(x.Labels)] = v * f.scale
				}
			}
			vals[i] = m
		}
	}
	parallel(fns...)
	for i, f := range portFams {
		if errs[i] != nil {
			out.Errors = append(out.Errors, f.Kind+" "+f.What+": "+errs[i].Error())
		}
		if len(vals[i]) == 0 {
			out.Unread = append(out.Unread, f.Kind+" "+f.What)
		}
		out.By[f.Key] = vals[i]
	}
	return out
}

// portNoNormal is the error text when the metrics store answers but holds no earlier week of this hour (a fresh
// install); the UI says "no normal yet" for it instead of "not read".
const portNoNormal = "no normal yet: no earlier week of this hour stored"

// portOffAll is the cached estate-wide answer: normals for the hour, numbers
// now for a minute.
func (s *Server) portOffAll(t *topology.Snapshot) (*portOffResp, error) {
	if s.Metrics == nil {
		return nil, errors.New("metrics store not configured")
	}
	sha, _ := s.Snaps.Info()
	now := time.Now()
	anchor := hourStart(now)
	z := lim().AnomalyZ
	return s.portOffCache.get(fmt.Sprintf("%s|%g|%g", sha, z, lim().LearnDays), func() (*portOffResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		pv, err := s.pageCache.get(t, "portnormals-ports", func() (any, error) {
			ports, err := t.FabricPorts(ctx)
			if err != nil {
				return nil, err
			}
			ex, err := t.PortExtras(ctx)
			return newPortLookup(ports, ex), err
		})
		if err != nil {
			return nil, err
		}
		lk := pv.(*portLookup)
		norms, err := s.portNormCache.getTTL(fmt.Sprintf("%d|%g", anchor.Unix(), lim().LearnDays), time.Hour, func() (*portNormalSet, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			n := s.loadPortNormals(ctx, anchor)
			if n.empty() {
				// Nothing read (VictoriaMetrics down, or no history yet): not kept for the hour.
				if len(n.Errors) == 0 {
					return nil, errors.New(portNoNormal) // young install: no earlier week of this hour yet
				}
				return nil, errors.New("no port history read: " + strings.Join(n.Errors, "; "))
			}
			return n, nil
		})
		if err != nil {
			norms = &portNormalSet{Anchor: anchor, By: map[string]map[string]portNormal{}, Errors: []string{err.Error()}}
		}
		cur := s.loadPortNow(ctx, now)
		rows, judged := judgePortNormals(norms, cur.By, lk, z)
		out := &portOffResp{Rows: rows, Off: len(rows), Judged: judged, Learning: norms.Learning, Hour: portHourText(anchor),
			Unread: cur.Unread, Errors: append(append([]string{}, norms.Errors...), cur.Errors...), Anchor: anchor.UTC(), At: now.UTC()}
		return out, nil
	})
}

func (s *Server) portAnomalies(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	if s.Metrics == nil {
		return nil, httpErr{http.StatusServiceUnavailable, errors.New("metrics store not configured")}
	}
	q := r.URL.Query()
	kind := q.Get("kind")
	if kind != "" && kind != "switch" && kind != "powermax" && kind != "netapp" {
		return nil, httpErr{http.StatusBadRequest, errors.New("kind must be switch, powermax or netapp")}
	}
	all, err := s.portOffAll(t)
	if err != nil {
		return nil, httpErr{http.StatusBadGateway, err}
	}
	site, err := siteParam(w, r, t) // sets the site header: the generic site filter then leaves the page alone
	if err != nil {
		return nil, err
	}
	if site != "" {
		names := nameSitesOf(r, t)
		c := *all
		c.Rows = slices.DeleteFunc(slices.Clone(all.Rows), func(p PortOff) bool {
			other := false
			for _, v := range []string{p.Switch, p.Array, p.Host, p.Attached} {
				switch at := siteOfName(v, names); {
				case at == site:
					return false
				case at != "":
					other = true
				}
			}
			return other
		})
		all = &c
	}
	return portOffView(all, kind, q.Get("fabric"), q.Get("switch"), strings.TrimSpace(q.Get("q")), intParam(r, "offset", 0, 1<<30), intParam(r, "limit", 50, 500)), nil
}

// portOffView filters and pages the cached answer.
func portOffView(all *portOffResp, kind, fabric, sw, text string, offset, limit int) *portOffResp {
	c := *all
	c.Rows, c.Kinds = []PortOff{}, map[string]int{}
	text = strings.ToLower(text)
	var keep []PortOff
	for _, r := range all.Rows {
		if (fabric != "" && r.Fabric != fabric) || (sw != "" && r.Switch != sw) {
			continue
		}
		if text != "" && !strings.Contains(strings.ToLower(r.Text+" "+r.Attached+" "+r.Host+" "+r.Array+" "+r.ArrayPort+" "+r.Switch+" "+r.Port), text) {
			continue
		}
		c.Kinds[r.Kind]++
		if kind != "" && r.Kind != kind {
			continue
		}
		keep = append(keep, r)
	}
	c.Total = len(keep)
	if offset < len(keep) {
		c.Rows = keep[offset:min(len(keep), offset+limit)]
	}
	return &c
}

// incPortOffMax: at most this many port signals a cycle (the worst).
const incPortOffMax = 10

// portOffSignals turns the worst ports off normal into incident signals
// ("off:" sources, settled like the other off-normal signals). A port under
// one of Home's root causes (a busy director) is that cause's doing: left out.
func portOffSignals(rows []PortOff, e *Estate, p *pathCache) []incidents.Signal {
	under := causeParents(e)
	var out []incidents.Signal
	for _, r := range rows {
		if len(out) >= incPortOffMax {
			break
		}
		if r.Element == "" || under[r.Element] || slices.ContainsFunc(p.up(r.Element), func(u string) bool { return under[u] }) {
			continue
		}
		out = append(out, incidents.Signal{Key: "portoff:" + r.Kind + ":" + portName(r) + ":" + r.Metric, Title: r.Text, // starts with the switch name: keep its case (mds-a-01, not Mds-a-01)
			Severity: "warn", Link: "/port-normals", Element: r.Element, Elements: p.path(r.Element)})
	}
	return out
}
