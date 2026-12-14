package api

import (
	"context"
	"fmt"
	mdssrc "github.com/peleg2312/sanset/internal/sources/mds"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// Fabric interconnects (docs/ucs.md): the FI page and the FI step of each
// SAN path. UCS gives the FI's ports, port-channels, pinning and faults;
// port counters only where the source keeps them (UCS Manager, not UCS
// Central 2.0+). The FI uplink is one cable into an MDS port, so its load,
// errors and slow drain are read at the MDS end too.

// fiErrInc is the increase over the last hour of the UCS error counters
// (CRC, discards, link failures), summed by "by". match is the inside of
// a label selector. Like counterInc, a 15-minute step past what a port
// can count (a reset, a first sample) is left out.
func fiErrInc(match, by string) string {
	return fmt.Sprintf(`sum by (%s) (sum_over_time((increase({__name__=~"sanset_ucs_fc_port_(crc_errors|rx_discards|tx_discards|link_failures)_total",%s}[15m]) <= 7.2e9)[1h:15m]))`, by, match)
}

// FIPortNumbers are the live numbers of one FI uplink or port-channel.
type FIPortNumbers struct {
	// UCS side (fcStats, fcErrStats), nil when the source has no counters.
	RxBps, TxBps *float64 // bytes per second, 15-minute average
	Util         *float64 // 0..1: the busier direction against the port speed
	Errors       *float64 // CRC, discards and link failures in the last hour
	// MDS side: the port the uplink lands on.
	MDSUtil   *float64 // 0..1, 15-minute average
	MDSCRC    *float64 // CRC errors in the last hour
	MDSTxWait *float64 // % of the last 15 minutes the MDS waited for credits from the FI (slow drain on the FI side)
	MDSCredit *float64 // credit-loss recoveries in the last 24 hours
}

// FIFault is one open UCS fault on an FI port.
type FIFault struct{ Port, Code, Severity, Descr string }

// FIDetailPage is GET /api/fabric/fi/{domain}/{side}.
type FIDetailPage struct {
	*topology.FIPage
	Numbers map[string]FIPortNumbers // by uplink port ("1/25") and port-channel ("pc-10")
	Faults  []FIFault
	// StatsAvailable: the UCS source reported port counters. False on UCS
	// Central 2.0 and later: load and errors are then the MDS side only.
	StatsAvailable bool
	// ServerPorts: the FI's server ports, each the cable to one IOM fabric
	// port of a chassis (fi_server.go); ServerStats: their counters are
	// known (UCS Manager), else states only.
	ServerPorts []FIServerPort `json:",omitempty"`
	ServerStats bool           `json:",omitempty"`
	Notes       []string
	// Load: oversubscription and "one uplink down" per uplink (fi_load.go).
	Load *FIUplinkLoad `json:",omitempty"`
}

func (s *Server) fiRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/fabric/fi/{domain}/{side}", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		p, err := t.FIDetail(r.Context(), r.PathValue("domain"), r.PathValue("side"))
		if topology.IsUnknown(err) {
			return nil, httpErr{http.StatusNotFound, err}
		}
		if err != nil {
			return nil, err
		}
		out := &FIDetailPage{FIPage: p, Numbers: map[string]FIPortNumbers{}, Faults: []FIFault{}}
		if s.Metrics == nil {
			out.Notes = append(out.Notes, "No metrics store: states only.")
			out.Load = s.fiLoad(r.Context(), p)
			return out, nil
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		s.fiNumbers(ctx, out)
		out.Load = s.fiLoad(ctx, p)
		return out, nil
	}))
	s.fiLoadRoutes(mux)
}

// fiNumbers fills the live numbers of an FI page: UCS counters, MDS side
// of each uplink, open faults.
func (s *Server) fiNumbers(ctx context.Context, out *FIDetailPage) {
	p := out.FIPage
	sel := fmt.Sprintf(`{instance=%q,fi=%q}`, p.Domain, p.Side)
	key := func(l map[string]string) string { return l["port"] }
	var mu sync.Mutex
	errs := map[string]bool{}
	try := func(q string, k func(map[string]string) string) map[string]float64 {
		v, err := s.instant(ctx, q, k)
		if err != nil {
			mu.Lock()
			errs[err.Error()] = true
			mu.Unlock()
		}
		return v
	}
	var rx, tx, ers, avail map[string]float64
	var faults []FIFault
	var mdsUtil, mdsCRC, mdsTW, mdsCL map[string]float64
	mds := map[[2]string]bool{}
	for _, u := range p.Uplinks {
		if u.Switch != "" {
			mds[[2]string{u.Switch, u.SwitchPort}] = true
		}
	}
	for _, pc := range p.PortChannels {
		if pc.Switch != "" {
			mds[[2]string{pc.Switch, pc.SwitchPort}] = true
			for _, m := range pc.MDSMembers {
				mds[[2]string{pc.Switch, m}] = true
			}
		}
	}
	loads := []func(){
		func() {
			avail = try("max(last_over_time(sanset_ucs_stats_available[1h]))", func(map[string]string) string { return "" })
		},
		func() { rx = try("max by (port) (rate(sanset_ucs_fc_port_rx_bytes_total"+sel+"[15m]))", key) },
		func() { tx = try("max by (port) (rate(sanset_ucs_fc_port_tx_bytes_total"+sel+"[15m]))", key) },
		func() { ers = try(fiErrInc(fmt.Sprintf(`instance=%q,fi=%q`, p.Domain, p.Side), "port"), key) },
		func() {
			v, err := s.Metrics.QueryRange(ctx, "last_over_time(sanset_ucs_fault"+sel+"[15m])", time.Now(), time.Now(), time.Minute)
			if err != nil {
				mu.Lock()
				errs[err.Error()] = true
				mu.Unlock()
				return
			}
			for _, x := range v {
				faults = append(faults, FIFault{Port: x.Labels["port"], Code: x.Labels["code"], Severity: x.Labels["severity"], Descr: x.Labels["descr"]})
			}
		},
	}
	loads = append(loads, func() {
		sp, st := serverPorts(try, []string{p.Domain}, p.Side)
		out.ServerPorts, out.ServerStats = sp[p.Domain+"/"+p.Side], st
	})
	if len(mds) > 0 {
		var sws, pts []string
		for k := range mds {
			sws, pts = append(sws, k[0]), append(pts, k[1])
		}
		msel := fmt.Sprintf("{instance=~%s,port=~%s}", metricRE(uniq(sws)), metricRE(uniq(pts)))
		pk := func(l map[string]string) string { return l["instance"] + "/" + l["port"] }
		loads = append(loads,
			func() {
				mdsUtil = try("max by (instance, port) (avg_over_time(sanset_mds_port_utilization_ratio"+msel+"[15m]))", pk)
			},
			func() {
				mdsCRC = try("max by (instance, port) ("+counterInc("sanset_mds_port_crc_errors_total", msel, "1h")+")", pk)
			},
			func() {
				mdsTW = try("max by (instance, port) ("+counterInc("sanset_mds_port_txwait_total", msel, "15m")+")", pk)
			},
			func() {
				mdsCL = try("max by (instance, port) ("+counterInc("sanset_mds_port_credit_loss_total", msel, "24h")+")", pk)
			})
	}
	parallel(loads...)
	for k, v := range mdsTW {
		mdsTW[k] = min(v*txwaitTick/900*100, 100)
	}
	out.StatsAvailable = avail[""] == 1 || len(rx) > 0
	speed := map[string]int{}
	for _, u := range p.Uplinks {
		speed[u.Port] = u.Speed
	}
	for _, pc := range p.PortChannels {
		speed["pc-"+pc.ID] = pc.Speed
	}
	num := func(port, sw, swPort string) FIPortNumbers {
		n := FIPortNumbers{RxBps: ptr(rx, port), TxBps: ptr(tx, port), Errors: ptr(ers, port)}
		if n.RxBps != nil && n.TxBps != nil && speed[port] > 0 {
			u := lineShare(max(*n.RxBps, *n.TxBps), float64(speed[port]))
			n.Util = &u
		}
		if sw != "" {
			id := sw + "/" + swPort
			n.MDSUtil, n.MDSCRC, n.MDSTxWait, n.MDSCredit = ptr(mdsUtil, id), ptr(mdsCRC, id), ptr(mdsTW, id), ptr(mdsCL, id)
		}
		return n
	}
	for _, u := range p.Uplinks {
		out.Numbers[u.Port] = num(u.Port, u.Switch, u.SwitchPort)
	}
	for _, pc := range p.PortChannels {
		n := num("pc-"+pc.ID, pc.Switch, pc.SwitchPort)
		// The MDS side of a port-channel from its members' MDS ports when the
		// channel itself has no numbers: load averaged by speed, CRC and
		// credit loss summed, TxWait the worst member.
		if n.MDSUtil == nil && n.MDSCRC == nil && n.MDSTxWait == nil {
			var util, w float64
			var crc, cl, tw *float64
			add := func(dst **float64, v *float64, worst bool) {
				if v == nil {
					return
				}
				if *dst == nil {
					x := *v
					*dst = &x
				} else if worst {
					**dst = max(**dst, *v)
				} else {
					**dst += *v
				}
			}
			for _, u := range p.Uplinks {
				if u.PortChannel != pc.ID || u.Switch == "" {
					continue
				}
				m := out.Numbers[u.Port]
				if m.MDSUtil != nil {
					sp := float64(max(u.Speed, 1))
					util += *m.MDSUtil * sp
					w += sp
				}
				add(&crc, m.MDSCRC, false)
				add(&cl, m.MDSCredit, false)
				add(&tw, m.MDSTxWait, true)
			}
			if w > 0 {
				x := util / w
				n.MDSUtil = &x
			}
			n.MDSCRC, n.MDSCredit, n.MDSTxWait = crc, cl, tw
		}
		// An MDS port-channel's own row may carry load but no TxWait or credit
		// counters (per member): fill those from its MDS members (site: UCS
		// FIs on F port-channels read "slow drain not measured").
		if pc.Switch != "" && len(pc.MDSMembers) > 0 {
			var crc, cl, tw *float64
			for _, m := range pc.MDSMembers {
				id := pc.Switch + "/" + m
				for _, x := range []struct {
					dst   **float64
					v     *float64
					worst bool
				}{{&crc, ptr(mdsCRC, id), false}, {&cl, ptr(mdsCL, id), false}, {&tw, ptr(mdsTW, id), true}} {
					if x.v == nil {
						continue
					}
					if *x.dst == nil {
						v := *x.v
						*x.dst = &v
					} else if x.worst {
						**x.dst = max(**x.dst, *x.v)
					} else {
						**x.dst += *x.v
					}
				}
			}
			// the channel's own row may read lower than its members (a
			// switch that sums only some counters per channel): the worse wins
			more := func(own, mem *float64) *float64 {
				if own == nil || mem != nil && *mem > *own {
					return mem
				}
				return own
			}
			n.MDSCRC, n.MDSCredit, n.MDSTxWait = more(n.MDSCRC, crc), more(n.MDSCredit, cl), more(n.MDSTxWait, tw)
		}
		out.Numbers["pc-"+pc.ID] = n
	}
	// An uplink that lands on the MDS port-channel itself (its member is
	// not known: F port-channels) shows the channel's MDS numbers once, on
	// the channel's row, not the same line again on every uplink.
	for _, u := range p.Uplinks {
		if u.Switch == "" || !strings.HasPrefix(strings.ToLower(u.SwitchPort), "port-channel") {
			continue
		}
		n := out.Numbers[u.Port]
		n.MDSUtil, n.MDSCRC, n.MDSTxWait, n.MDSCredit = nil, nil, nil, nil
		out.Numbers[u.Port] = n
	}
	sort.Slice(faults, func(i, j int) bool { return faults[i].Port+faults[i].Code < faults[j].Port+faults[j].Code })
	out.Faults = append(out.Faults, faults...)
	if !out.StatsAvailable {
		out.Notes = append(out.Notes, "UCS Central gives no port counters; showing the MDS port each uplink lands on (load, CRC, slow drain, credit loss).")
	}
	if !p.PinningKnown {
		out.Notes = append(out.Notes, "UCS does not report this FI's pinning. A vHBA's uplink is the one that logged in on the same MDS port.")
	}
	for e := range errs {
		out.Notes = append(out.Notes, "metrics: "+e)
	}
}

// FIHealth is the FI step of a VM's or host's SAN path.
type FIHealth struct {
	Domain, Side string
	PortChannel  string   `json:",omitempty"`
	Uplinks      []string // the uplinks this path's vHBAs leave through
	Down         []string // of those, not up in UCS
	Faults       []FIFault
	Util         *float64 // busiest of those uplinks, 0..1, 15 minutes (UCS counters)
	Errors       *float64 // CRC, discards, link failures in the last hour (UCS counters)
	// The MDS end of those uplinks (fiMDSEnd, VM and host paths only): the
	// busiest landing port 0..1 (15 min) and CRC errors there in the last hour.
	MDSUtil   *float64 `json:",omitempty"`
	MDSErrors *float64 `json:",omitempty"`

	// MDSDown: MDS ends of those uplinks that the switch reports down
	// (sanset_mds_port_up, every 5 minutes), "mds-a-02 fc1/28 down since
	// 20:33": seen before UCS Central's hourly inventory says so (fi_pcdown.go).
	MDSDown []string `json:",omitempty"`
	mdsEnds []string
}

// fiHealth reads the FI step of paths: states from the snapshot, faults and
// UCS counters from the metrics store. try runs one instant query.
func (s *Server) fiHealth(ctx context.Context, paths []topology.PathRow, try func(string, func(map[string]string) string) map[string]float64) []FIHealth {
	type key struct{ dom, side string }
	by := map[key]*FIHealth{}
	var order []key
	for _, p := range paths {
		if p.UCSDomain == "" {
			continue
		}
		k := key{p.UCSDomain, p.FISide}
		h := by[k]
		if h == nil {
			h = &FIHealth{Domain: k.dom, Side: k.side, Faults: []FIFault{}}
			by[k] = h
			order = append(order, k)
		}
		if p.FIPortChannel != "" {
			h.PortChannel = p.FIPortChannel
		}
		h.Uplinks = uniq(append(h.Uplinks, p.FIUplinks...))
		h.Down = uniq(append(h.Down, p.FIUplinksDown...))
		h.mdsEnds = uniq(append(h.mdsEnds, p.FIUplinkMDS...))
	}
	if len(order) == 0 || s.Metrics == nil {
		return fiList(by, order)
	}
	var doms []string
	for _, k := range order {
		doms = append(doms, k.dom)
	}
	sel := fmt.Sprintf("{instance=~%s}", metricRE(uniq(doms)))
	pk := func(l map[string]string) string { return l["instance"] + "/" + l["fi"] + "/" + l["port"] }
	var rx, tx, ers, speed map[string]float64
	var fs [][4]string
	parallel(
		func() {
			rx = try("max by (instance, fi, port) (rate(sanset_ucs_fc_port_rx_bytes_total"+sel+"[15m]))", pk)
		},
		func() {
			tx = try("max by (instance, fi, port) (rate(sanset_ucs_fc_port_tx_bytes_total"+sel+"[15m]))", pk)
		},
		func() { ers = try(fiErrInc("instance=~"+metricRE(uniq(doms)), "instance, fi, port"), pk) },
		func() {
			speed = try("max by (instance, fi, port) (last_over_time(sanset_ucs_fc_uplink_speed_gbps"+sel+"[1h]))", pk)
		},
		func() {
			try("max by (instance, fi, port, code, severity, descr) (last_over_time(sanset_ucs_fault"+sel+"[15m]))", func(l map[string]string) string {
				fs = append(fs, [4]string{l["instance"] + "/" + l["fi"], l["port"], l["code"] + "\x1f" + l["severity"], l["descr"]})
				return l["instance"] + l["fi"] + l["port"] + l["code"]
			})
		},
	)
	hs := make([]*FIHealth, 0, len(order))
	for _, k := range order {
		hs = append(hs, by[k])
	}
	s.fiMDSDown(ctx, hs) // members down on the MDS side, with since (fi_pcdown.go)
	for _, k := range order {
		h := by[k]
		ports := map[string]bool{}
		for _, u := range h.Uplinks {
			ports[u] = true
		}
		if h.PortChannel != "" {
			ports["pc-"+h.PortChannel] = true
		}
		for p := range ports {
			id := k.dom + "/" + k.side + "/" + p
			if r, ok := rx[id]; ok && speed[id] > 0 {
				u := lineShare(max(r, tx[id]), speed[id])
				if h.Util == nil || u > *h.Util {
					h.Util = &u
				}
			}
			if e, ok := ers[id]; ok {
				if h.Errors == nil {
					h.Errors = new(float64)
				}
				*h.Errors += e
			}
		}
		for _, f := range fs {
			if f[0] != k.dom+"/"+k.side || !(ports[f[1]] || len(ports) == 0) {
				continue
			}
			code, sev, _ := strings.Cut(f[2], "\x1f")
			h.Faults = append(h.Faults, FIFault{Port: f[1], Code: code, Severity: sev, Descr: f[3]})
		}
	}
	return fiList(by, order)
}

func fiList[K comparable](by map[K]*FIHealth, order []K) []FIHealth {
	out := make([]FIHealth, 0, len(order))
	for _, k := range order {
		out = append(out, *by[k])
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Domain+out[i].Side < out[j].Domain+out[j].Side })
	return out
}

// lineShare is bytes/s as a share of an FC link's line rate, at most 1: a
// rate read over a short window, or frame overhead, can pass the nominal
// rate, and a full link is 100% busy, never "117% busy".
func lineShare(bps, speedGbps float64) float64 {
	lr := mdssrc.FCLineRateBytes(speedGbps)
	if lr <= 0 {
		return 0
	}
	return min(max(bps/lr, 0), 1)
}
