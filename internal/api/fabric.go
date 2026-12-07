package api

import (
	"context"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// Port states on the fabric page, worst first.
const (
	portDown   = "down"   // link down while something was cabled (logins seen, or the metric says down)
	portErrors = "errors" // CRC errors in the last hour
	portDrain  = "drain"  // TxWait on a link under the busy threshold: frames wait for credits (slow drain)
	portBusy   = "busy"   // at or over the busy threshold (lim().PortWarn), with or without TxWait
	portNoZone = "nozone" // logged in, in no active zone
	portOK     = "ok"
	portUnused = "unused"
)

// PortCell is one port on the port map.
type PortCell struct {
	Port, State string
}

// ProblemPort is a port worth a look, with what is attached to it.
type ProblemPort struct {
	Switch, Fabric, Port, State string
	WWPN, Host, Attached        string
	CRC, Util, TxWaitPct        *float64
	Cause                       string
}

// FabricSide is one fabric's totals.
type FabricSide struct {
	Fabric                          string
	Switches                        []string
	Ports, PortsUsed, Logins, Zones int
	Problems                        int
}

// FabricHealth is the fabric page.
type FabricHealth struct {
	Sides     []FabricSide
	Symmetry  *topology.FabricSymmetry
	Maps      map[string][]PortCell // per switch
	Problems  []ProblemPort         // worst first
	Hygiene   map[string]int
	Examples  []topology.Issue
	Metrics   bool
	Errors    []string
	PortsSeen int
}

func (s *Server) fabricHealth(w http.ResponseWriter, r *http.Request) {
	t, err := s.Snaps.Get()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	sha, _ := s.Snaps.Info()
	h, err := s.fabCache.get(sha, func() (*FabricHealth, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.loadFabric(ctx, t)
	})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, h)
}

// attached says what a WWPN is: a host HBA, a PowerMax front-end port (EMC OUI 00:09:7x), or unknown.
func attached(p topology.FabricPort) string {
	switch {
	case p.Host != "":
		_, h, _ := strings.Cut(p.Host, "/")
		return h
	case strings.HasPrefix(p.WWPN, "50:00:09:7"):
		return "PowerMax front-end port"
	case p.WWPN != "":
		return "unknown device " + p.WWPN
	}
	return ""
}

func (s *Server) loadFabric(ctx context.Context, t *topology.Snapshot) (*FabricHealth, error) {
	ports, err := t.FabricPorts(ctx)
	if err != nil {
		return nil, err
	}
	sym, err := t.Symmetry(ctx)
	if err != nil {
		return nil, err
	}
	ex, counts, err := t.IssuesOf(ctx, 20, "zone_member_offline", "hba_not_zoned", "zone_member_unresolved", "hba_not_logged_in")
	if err != nil {
		return nil, err
	}
	h := &FabricHealth{Symmetry: sym, Maps: map[string][]PortCell{}, Hygiene: counts, Examples: ex, PortsSeen: len(ports), Metrics: s.Metrics != nil}

	var util, crc, up, wasUp, txw map[string]float64
	if s.Metrics != nil {
		key := func(l map[string]string) string { return l["instance"] + "/" + l["port"] }
		try := func(q string) map[string]float64 {
			v, err := s.instant(ctx, q, key)
			if err != nil {
				h.Errors = append(h.Errors, err.Error())
			}
			return v
		}
		util = try("max by (instance, port) (avg_over_time(sanset_mds_port_utilization_ratio[15m]))")
		crc = try("max by (instance, port) (increase(sanset_mds_port_crc_errors_total[1h]))")
		up = try("min by (instance, port) (min_over_time(sanset_mds_port_up[15m]))")
		// An empty port reports "down" too: only a link that was up in the last day went down.
		wasUp = try("max by (instance, port) (max_over_time(sanset_mds_port_up[1d]))")
		// The same 15-minute window as the congestion page, so the two agree.
		txw = try("max by (instance, port) (increase(sanset_mds_port_txwait_total[15m]))")
	}
	sides := map[string]*FabricSide{}
	for _, p := range ports {
		sd := sides[p.Fabric]
		if sd == nil {
			sd = &FabricSide{Fabric: p.Fabric}
			sides[p.Fabric] = sd
		}
		if len(sd.Switches) == 0 || sd.Switches[len(sd.Switches)-1] != p.Switch {
			sd.Switches = append(sd.Switches, p.Switch)
		}
		sd.Ports++
		sd.Logins += p.Logins
		k := p.Switch + "/" + p.Port
		used := p.Logins > 0
		var st string
		pp := ProblemPort{Switch: p.Switch, Fabric: p.Fabric, Port: p.Port, WWPN: p.WWPN, Host: p.Host, Attached: attached(p),
			Util: ptr(util, k), CRC: ptr(crc, k)}
		if v, ok := txw[k]; ok {
			pct := ticksPct(v) // TxWait ticks are 2.5 µs, over 15 minutes
			pp.TxWaitPct = &pct
		}
		// Down: the switch metric says a link that was up today is down, or the
		// port is down with logins on record. Empty ports are down all the time.
		mdown := false
		if v, ok := up[k]; ok && v == 0 && (used || wasUp[k] > 0) {
			mdown = true
		}
		st, pp.Cause = fabricPortState(p, pp, mdown, lim().TxWaitWarn, lim().PortWarn/100, lim().PortBad/100)
		if used {
			sd.PortsUsed++
		}
		pp.State = st
		h.Maps[p.Switch] = append(h.Maps[p.Switch], PortCell{Port: p.Port, State: st})
		if pp.Cause != "" {
			sd.Problems++
			h.Problems = append(h.Problems, pp)
		}
	}
	rank := map[string]int{portDown: 0, portErrors: 1, portDrain: 2, portBusy: 3, portNoZone: 4}
	val := func(p *float64) float64 {
		if p == nil {
			return 0
		}
		return *p
	}
	sort.SliceStable(h.Problems, func(i, j int) bool {
		a, b := h.Problems[i], h.Problems[j]
		if rank[a.State] != rank[b.State] {
			return rank[a.State] < rank[b.State]
		}
		return val(a.CRC)+val(a.Util) > val(b.CRC)+val(b.Util)
	})
	for _, cells := range h.Maps {
		sort.Slice(cells, func(i, j int) bool { return portLess(cells[i].Port, cells[j].Port) })
	}
	for _, f := range []string{"A", "B"} {
		if sd := sides[f]; sd != nil {
			sd.Zones = sym.Zones[f]
			h.Sides = append(h.Sides, *sd)
		}
	}
	h.Errors = uniq(h.Errors)
	return h, nil
}

// fabricPortState is a port's state and cause on the fabric page. TxWait is
// read with the congestion page's rule (txWaitCause): waiting on a link at or
// over utilWarn is a busy link, not slow drain. Pure, for tests.
func fabricPortState(p topology.FabricPort, pp ProblemPort, mdown bool, txWarn, utilWarn, utilBad float64) (string, string) {
	used := p.Logins > 0
	util := -1.0
	if pp.Util != nil {
		util = *pp.Util
	}
	switch {
	case mdown || (strings.EqualFold(p.State, "down") && used):
		return portDown, "Link down"
	case !used:
		return portUnused, ""
	case pp.CRC != nil && *pp.CRC > 0:
		if *pp.CRC <= 100 {
			return portErrors, "Rising CRC, check SFP"
		}
		return portErrors, "Bad cable or SFP"
	case pp.TxWaitPct != nil && *pp.TxWaitPct >= txWarn:
		if txWaitCause(util, utilWarn) == "over-utilization" {
			return portBusy, "Busy link: frames wait on a link over the busy threshold"
		}
		return portDrain, "Slow drain: frames wait for credits"
	case util >= utilBad:
		return portBusy, "Port saturated"
	case util >= utilWarn:
		return portBusy, "Busy, watch"
	case p.WWPN != "" && !p.Zoned:
		return portNoZone, "Logged in, not zoned"
	}
	return portOK, ""
}

// portLess orders fc1/2 before fc1/10: by module, then port number.
func portLess(a, b string) bool {
	am, ap := portNum(a)
	bm, bp := portNum(b)
	if am != bm {
		return am < bm
	}
	if ap != bp {
		return ap < bp
	}
	return a < b
}

func portNum(p string) (int, int) {
	p = strings.TrimLeft(p, "abcdefghijklmnopqrstuvwxyz")
	m, n, _ := strings.Cut(p, "/")
	mi, _ := strconv.Atoi(m)
	ni, _ := strconv.Atoi(n)
	return mi, ni
}
