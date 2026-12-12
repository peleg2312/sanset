package api

// The blade side of a UCS path (docs/ucs.md, "Server ports, IOMs and VIC"):
// VIC adapter -> IOM host (backplane) port -> IOM fabric port -> FI server
// port -> FI. The MDS never sees it: frames this segment loses are counted
// only by UCS. The UCS collector exports the states hourly
// (sanset_ucs_server_port_up, sanset_ucs_iom_port_up) and, where the source
// keeps counters (UCS Manager; not UCS Central 2.0+), the error and byte
// counters of each port and of each VIC vHBA. Shown on the FI page, the UCS
// domain page, the host page (per HBA) and in the FI step of Why-is-it-slow.

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// FIServerPort is one FI server port: the cable from the FI to one IOM
// fabric port of a chassis.
type FIServerPort struct {
	Port    string // FI server port, "1/17"
	Chassis string // "chassis-1"
	IOM     string // IOM slot, "1"
	IOMPort string // IOM fabric port, "1"
	Up      bool
	Speed   int // Gbps
	// Util: the busier direction (FI to IOM, IOM to FI) against the link
	// speed, 15 minutes; Errors: CRC, transmit errors and discards at both
	// ends, last hour. nil without counters.
	Util   *float64 `json:",omitempty"`
	Errors *float64 `json:",omitempty"`
}

// ucsErrInc is the increase over the last hour of the UCS Ethernet or VIC
// error counters named by re (a regular expression on the series name),
// summed by "by"; match is the inside of a label selector. A 15-minute
// step past what a port can count (a reset, a first sample) is left out.
func ucsErrInc(re, match, by string) string {
	return fmt.Sprintf(`sum by (%s) (sum_over_time((increase({__name__=~"%s",%s}[15m]) <= 7.2e9)[1h:15m]))`, by, re, match)
}

const (
	serverPortErrRE = "sanset_ucs_server_port_(crc_errors|tx_errors|out_discards)_total"
	iomPortErrRE    = "sanset_ucs_iom_port_(crc_errors|tx_errors|out_discards)_total"
	// The VIC's receive errors and drops: what a bad backplane lane or IOM
	// port leaves (transmit errors are the host's own and rare). One metric
	// each, named in full, so a game day's planted series lays over it.
	vhbaErrRE  = "sanset_ucs_vhba_rx_errors_total"
	vhbaDropRE = "sanset_ucs_vhba_rx_dropped_total"
)

// ucsInc is ucsErrInc for one metric named in full.
func ucsInc(metric, match, by string) string {
	return fmt.Sprintf(`sum by (%s) (sum_over_time((increase(%s{%s}[15m]) <= 7.2e9)[1h:15m]))`, by, metric, match)
}

type tryFunc func(q string, key func(map[string]string) string) map[string]float64

// serverPorts reads the server ports of the FIs of domains (side "" for
// both), keyed "domain/side", sorted by chassis and port. stats: the source
// reported counters (sanset_ucs_server_stats_available).
func serverPorts(try tryFunc, doms []string, side string) (out map[string][]FIServerPort, stats bool) {
	out = map[string][]FIServerPort{}
	if len(doms) == 0 {
		return out, false
	}
	match := "instance=~" + metricRE(uniq(append([]string(nil), doms...)))
	if side != "" {
		match += ",fi=" + strconv.Quote(side)
	}
	var mu sync.Mutex
	type link struct {
		dom string
		p   FIServerPort
		fi  string
	}
	links := map[string]*link{}
	var up, speed, fiTx, iomTx, fiErr, iomErr, avail map[string]float64
	pk := func(l map[string]string) string { return l["instance"] + "/" + l["fi"] + "/" + l["port"] }
	ik := func(l map[string]string) string {
		return l["instance"] + "/" + l["chassis"] + "/" + l["iom"] + "/" + l["port"]
	}
	parallel(
		func() {
			up = try("max by (instance, fi, port, chassis, iom, iom_port) (last_over_time(sanset_ucs_server_port_up{"+match+"}[2h]))", func(l map[string]string) string {
				k := pk(l)
				mu.Lock()
				links[k] = &link{dom: l["instance"], fi: l["fi"], p: FIServerPort{Port: l["port"], Chassis: l["chassis"], IOM: l["iom"], IOMPort: l["iom_port"]}}
				mu.Unlock()
				return k
			})
		},
		func() {
			speed = try("max by (instance, fi, port) (last_over_time(sanset_ucs_server_port_speed_gbps{"+match+"}[2h]))", pk)
		},
		func() {
			fiTx = try("max by (instance, fi, port) (rate(sanset_ucs_server_port_tx_bytes_total{"+match+"}[15m]))", pk)
		},
		func() {
			iomTx = try(`max by (instance, chassis, iom, port) (rate(sanset_ucs_iom_port_tx_bytes_total{kind="fabric",`+match+"}[15m]))", ik)
		},
		func() { fiErr = try(ucsErrInc(serverPortErrRE, match, "instance, fi, port"), pk) },
		func() {
			iomErr = try(ucsErrInc(iomPortErrRE, `kind="fabric",`+match, "instance, chassis, iom, port"), ik)
		},
		func() {
			avail = try("max(last_over_time(sanset_ucs_server_stats_available[1h]))", func(map[string]string) string { return "" })
		},
	)
	for k, l := range links {
		p := l.p
		p.Up = up[k] == 1
		p.Speed = int(speed[k])
		ik := l.dom + "/" + p.Chassis + "/" + p.IOM + "/" + p.IOMPort
		if p.Speed > 0 {
			var u *float64
			for _, bps := range []*float64{ptr(fiTx, k), ptr(iomTx, ik)} {
				if bps != nil {
					x := ethShare(*bps, float64(p.Speed))
					if u == nil || x > *u {
						u = &x
					}
				}
			}
			p.Util = u
		}
		for _, e := range []*float64{ptr(fiErr, k), ptr(iomErr, ik)} {
			if e != nil {
				if p.Errors == nil {
					p.Errors = new(float64)
				}
				*p.Errors += *e
			}
		}
		dk := l.dom + "/" + l.fi
		out[dk] = append(out[dk], p)
	}
	for _, ps := range out {
		sort.Slice(ps, func(i, j int) bool {
			a, b := ps[i], ps[j]
			if a.Chassis != b.Chassis {
				return natLess(a.Chassis, b.Chassis)
			}
			return natLess(a.Port, b.Port)
		})
	}
	return out, avail[""] == 1 || len(fiTx) > 0
}

// ethShare is bytes per second as a share of an Ethernet (FCoE) link's
// rate, 0..1.
func ethShare(bps, gbps float64) float64 {
	if gbps <= 0 {
		return 0
	}
	return min(max(bps*8/(gbps*1e9), 0), 1)
}

// natLess orders "chassis-2" before "chassis-10" and "1/2" before "1/10".
func natLess(a, b string) bool {
	split := func(s string) []string {
		return strings.FieldsFunc(s, func(r rune) bool { return r == '/' || r == '-' })
	}
	x, y := split(a), split(b)
	for i := 0; i < len(x) && i < len(y); i++ {
		if x[i] == y[i] {
			continue
		}
		nx, ex := strconv.Atoi(x[i])
		ny, ey := strconv.Atoi(y[i])
		if ex == nil && ey == nil {
			return nx < ny
		}
		return x[i] < y[i]
	}
	return len(x) < len(y)
}

// BladeLink is the blade side of one vHBA: its VIC interface, the IOM host
// port its blade is wired to on that FI's side, and the chassis' server
// ports (IOM to FI) on that FI.
type BladeLink struct {
	WWPN, Domain, Side, Server string
	Chassis, IOM, HostPort     string `json:",omitempty"`
	HostPortUp                 *bool  `json:",omitempty"`
	// HostPortErrors: CRC, transmit errors and discards on the IOM host
	// port (backplane to the blade), last hour.
	HostPortErrors *float64 `json:",omitempty"`
	// The VIC's own count for this vHBA: receive errors and drops in the last hour,
	// bytes per second in and out (15 minutes).
	VHBAErrors  *float64 `json:",omitempty"`
	VHBADropped *float64 `json:",omitempty"`
	VHBARxBps   *float64 `json:",omitempty"`
	VHBATxBps   *float64 `json:",omitempty"`
	// The chassis' server ports on this FI: how many up, the busiest, and
	// their errors in the last hour (both ends).
	Links, LinksUp int
	LinkUtil       *float64 `json:",omitempty"`
	LinkErrors     *float64 `json:",omitempty"`
	// StatsAvailable: the UCS source reported counters (UCS Manager); false
	// on UCS Central 2.0+, where only the states are known.
	StatsAvailable bool
}

// bladeKey is one vHBA whose blade side is read.
type bladeKey struct{ WWPN, Domain, Side, Server string }

// bladeLinks reads the blade side of each vHBA in keys, by WWPN.
func bladeLinks(try tryFunc, keys []bladeKey) map[string]*BladeLink {
	out := map[string]*BladeLink{}
	var doms, servers, wwpns []string
	for _, k := range keys {
		if k.Domain == "" || k.Server == "" {
			continue
		}
		out[k.WWPN] = &BladeLink{WWPN: k.WWPN, Domain: k.Domain, Side: k.Side, Server: k.Server}
		doms, servers, wwpns = append(doms, k.Domain), append(servers, k.Server), append(wwpns, k.WWPN)
	}
	if len(out) == 0 {
		return out
	}
	dsel := "instance=~" + metricRE(uniq(doms))
	ssel := dsel + ",server=~" + metricRE(uniq(servers))
	wsel := dsel + ",wwpn=~" + metricRE(uniq(wwpns))
	var mu sync.Mutex
	type hp struct{ chassis, iom, port string }
	hostPort := map[string]hp{} // domain/fi/server
	sk := func(l map[string]string) string { return l["instance"] + "/" + l["fi"] + "/" + l["server"] }
	wk := func(l map[string]string) string { return l["wwpn"] }
	var hUp, hErr, vErr, vDrop, vRx, vTx map[string]float64
	var ports map[string][]FIServerPort
	stats := false
	parallel(
		func() {
			hUp = try(`min by (instance, fi, server, chassis, iom, port) (last_over_time(sanset_ucs_iom_port_up{kind="host",`+ssel+"}[2h]))", func(l map[string]string) string {
				k := sk(l)
				mu.Lock()
				hostPort[k] = hp{l["chassis"], l["iom"], l["port"]}
				mu.Unlock()
				return k
			})
		},
		func() { hErr = try(ucsErrInc(iomPortErrRE, `kind="host",`+ssel, "instance, fi, server"), sk) },
		func() { vErr = try(ucsInc(vhbaErrRE, wsel, "wwpn"), wk) },
		func() { vDrop = try(ucsInc(vhbaDropRE, wsel, "wwpn"), wk) },
		func() { vRx = try("max by (wwpn) (rate(sanset_ucs_vhba_rx_bytes_total{"+wsel+"}[15m]))", wk) },
		func() { vTx = try("max by (wwpn) (rate(sanset_ucs_vhba_tx_bytes_total{"+wsel+"}[15m]))", wk) },
		func() { ports, stats = serverPorts(try, doms, "") },
	)
	for _, b := range out {
		k := b.Domain + "/" + b.Side + "/" + b.Server
		if h, ok := hostPort[k]; ok {
			b.Chassis, b.IOM, b.HostPort = h.chassis, h.iom, h.port
			u := hUp[k] == 1
			b.HostPortUp = &u
		} else if i := strings.Index(b.Server, "/blade-"); i > 0 {
			b.Chassis = b.Server[:i]
		}
		b.HostPortErrors = ptr(hErr, k)
		b.VHBAErrors, b.VHBADropped, b.VHBARxBps, b.VHBATxBps = ptr(vErr, b.WWPN), ptr(vDrop, b.WWPN), ptr(vRx, b.WWPN), ptr(vTx, b.WWPN)
		b.StatsAvailable = stats || b.VHBAErrors != nil || b.HostPortErrors != nil
		for _, p := range ports[b.Domain+"/"+b.Side] {
			if p.Chassis != b.Chassis || (b.IOM != "" && p.IOM != b.IOM) {
				continue
			}
			b.Links++
			if p.Up {
				b.LinksUp++
			}
			if p.Util != nil && (b.LinkUtil == nil || *p.Util > *b.LinkUtil) {
				b.LinkUtil = p.Util
			}
			if p.Errors != nil {
				if b.LinkErrors == nil {
					b.LinkErrors = new(float64)
				}
				*b.LinkErrors += *p.Errors
			}
		}
	}
	return out
}

// bladeWorst is the errors of a blade link in the last hour: the IOM host
// port and the VIC (errors and drops), and the chassis' server ports.
func (b *BladeLink) bladeErrors() *float64 {
	var sum *float64
	for _, v := range []*float64{b.HostPortErrors, b.VHBAErrors, b.VHBADropped} {
		if v != nil {
			if sum == nil {
				sum = new(float64)
			}
			*sum += *v
		}
	}
	return sum
}

// HostBladeLinks is GET /api/hosts/{vc}/{name}/ucs-links: per HBA on a UCS
// blade, its server-side link (host page).
type HostBladeLinks struct {
	Links []BladeLink
	Notes []string `json:",omitempty"`
}

func (s *Server) hostBladeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/hosts/{vc}/{name}/ucs-links", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		d, err := t.Host(r.Context(), r.PathValue("vc"), r.PathValue("name"))
		if err != nil {
			return nil, err
		}
		out := &HostBladeLinks{Links: []BladeLink{}}
		var keys []bladeKey
		for _, h := range d.Fabric {
			if h.UCSDomain != "" && h.Server != "" {
				keys = append(keys, bladeKey{WWPN: h.WWPN, Domain: h.UCSDomain, Side: h.FISide, Server: h.Server})
			}
		}
		if len(keys) == 0 || s.Metrics == nil {
			return out, nil
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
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
		by := bladeLinks(try, keys)
		stats := false
		for _, k := range keys {
			if b := by[k.WWPN]; b != nil {
				out.Links = append(out.Links, *b)
				stats = stats || b.StatsAvailable
			}
		}
		if !stats {
			out.Notes = append(out.Notes, "The UCS source keeps no port counters (UCS Central 2.0 and later): states only. A UCS Manager source per domain gives the VIC, IOM and server-port counters.")
		}
		for e := range errs {
			out.Notes = append(out.Notes, "metrics: "+e)
		}
		return out, nil
	}))
}
