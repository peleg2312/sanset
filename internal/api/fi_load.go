package api

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	mdssrc "github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/topology"
)

// FI uplink oversubscription and "one uplink down" (docs/ucs.md): per FI
// uplink or SAN port-channel, the vHBAs and hosts on it, their nominal speed
// against the uplink's, last week's peak load at the MDS end, and the same
// if one uplink (or one port-channel member) goes down and its vHBAs repin
// to what the FI has left on that fabric. No new call: UCS speeds, pinning
// and MDS logins come from the snapshot, the load from the MDS counters
// already stored.

// fiVHBAGbps: UCS reports no speed for a vHBA (the VIC shares its links), so
// the combined speed counts each vHBA at this nominal rate, and says so.
const fiVHBAGbps = 10

// fiOneDownWarn: after one uplink down, a lane past this share of its line
// rate at last week's peak is an issue.
const fiOneDownWarn = 0.8

// FILane is one FI uplink or SAN port-channel and its load.
type FILane struct {
	Lane        string // "pc-10" or "1/25"
	PortChannel bool
	State       string
	SpeedGbps   int // members up (UCS); 0 not known
	Members     int `json:",omitempty"`
	MembersUp   int `json:",omitempty"`
	// Switch and Ports: where the lane lands on the MDS (the load is read there).
	Switch string   `json:",omitempty"`
	Ports  []string `json:",omitempty"`
	VHBAs  int
	Hosts  int
	// CountedBy: "ucs" (the FI's pinning), "logins" (MDS FLOGI/FDISC behind the
	// lane's MDS port: UCS gave no pinning), "only" (the FI's one lane).
	CountedBy string
	VHBAGbps  int      // VHBAs x fiVHBAGbps
	Ratio     float64  // VHBAGbps / SpeedGbps; 0 when the speed is not known
	PeakUtil  *float64 `json:",omitempty"` // last 7 days' peak (5-minute), share of the line rate
	// One down: DownWhat is "one member" (a port-channel keeps the rest) or
	// "the lane" (its vHBAs repin to the FI's other lanes on this fabric).
	DownWhat      string
	DownSpeedGbps int      // what carries this lane's vHBAs after it: the lane's rest, or the FI's other lanes
	DownRatio     float64  `json:",omitempty"`
	DownUtil      *float64 `json:",omitempty"` // at last week's peak; may pass 1 (more than the links carry)
	Over          bool     // DownUtil past fiOneDownWarn
	DownNote      string   `json:",omitempty"`
}

// FIUplinkLoad is the oversubscription block of the FI page.
type FIUplinkLoad struct {
	Lanes           []FILane
	AssumedVHBAGbps int
	Issues          []string
	Notes           []string
}

// fiLanePorts: where each lane lands on the MDS, for its load; and every MDS
// port of the lane (channel and members), for counting the vHBAs behind it.
func fiLanes(p *topology.FIPage) (lanes []FILane, match []map[[2]string]bool) {
	add := func(l FILane, ports [][2]string, extra ...[2]string) {
		m := map[[2]string]bool{}
		for _, x := range append(ports, extra...) {
			if x[0] != "" && x[1] != "" {
				m[x] = true
			}
		}
		for _, x := range ports {
			if x[0] == "" || x[1] == "" {
				continue
			}
			if l.Switch == "" {
				l.Switch = x[0]
			}
			if l.Switch == x[0] {
				l.Ports = append(l.Ports, x[1])
			}
		}
		lanes, match = append(lanes, l), append(match, m)
	}
	for _, pc := range p.PortChannels {
		l := FILane{Lane: "pc-" + pc.ID, PortChannel: true, State: pc.State, SpeedGbps: pc.Speed, Members: pc.Members, MembersUp: pc.MembersUp}
		var ports, extra [][2]string
		switch {
		case pc.Switch != "" && len(pc.MDSMembers) > 0:
			for _, m := range pc.MDSMembers {
				ports = append(ports, [2]string{pc.Switch, m})
			}
			extra = append(extra, [2]string{pc.Switch, pc.SwitchPort})
		case pc.Switch != "" && pc.SwitchPort != "":
			ports = append(ports, [2]string{pc.Switch, pc.SwitchPort})
		default:
			for _, u := range p.Uplinks {
				if u.PortChannel == pc.ID && u.Switch != "" {
					ports = append(ports, [2]string{u.Switch, u.SwitchPort})
				}
			}
		}
		add(l, ports, extra...)
	}
	for _, u := range p.Uplinks {
		if u.PortChannel != "" {
			continue
		}
		add(FILane{Lane: u.Port, State: u.State, SpeedGbps: u.Speed}, [][2]string{{u.Switch, u.SwitchPort}})
	}
	return lanes, match
}

// fiLoadCount fills each lane's vHBAs and hosts: by the FI's pinning when
// UCS gave it, else by the MDS logins behind the lane's ports, else (one
// lane only) all of them.
func fiLoadCount(p *topology.FIPage, lanes []FILane, match []map[[2]string]bool) {
	hostOf := func(v topology.FIVHBA) string {
		switch {
		case v.Host != "":
			return v.VC + "/" + v.Host
		case v.Server != "":
			return v.Server
		}
		return v.WWPN
	}
	up := 0
	for _, l := range lanes {
		if laneUp(l.State) {
			up++
		}
	}
	for i := range lanes {
		l := &lanes[i]
		hosts := map[string]bool{}
		for _, v := range p.VHBAs {
			hit := false
			switch {
			case p.PinningKnown:
				l.CountedBy = "ucs"
				hit = v.Pinned == l.Lane
			case len(lanes) == 1 || up == 1 && laneUp(l.State):
				l.CountedBy = "only"
				hit = true
			default:
				l.CountedBy = "logins"
				hit = match[i][[2]string{v.Switch, v.SwitchPort}]
			}
			if hit {
				l.VHBAs++
				hosts[hostOf(v)] = true
			}
		}
		if l.CountedBy == "" {
			l.CountedBy = map[bool]string{true: "ucs", false: "logins"}[p.PinningKnown]
		}
		l.Hosts = len(hosts)
		l.VHBAGbps = l.VHBAs * fiVHBAGbps
		if l.SpeedGbps > 0 {
			l.Ratio = float64(l.VHBAGbps) / float64(l.SpeedGbps)
		}
	}
}

func laneUp(st string) bool {
	s := strings.ToLower(st)
	return s == "up" || s == "link-up" || s == "trunking"
}

// fiOneDown works out each lane's "one down" from last week's peak load in
// bytes/s: peak per lane (ok false: not read), fiPeak the FI's lanes added
// at each moment (one coincident peak, not peaks summed).
func fiOneDown(p *topology.FIPage, lanes []FILane, peak []float64, peakOK []bool, fiPeak float64, fiPeakOK bool) (issues []string) {
	memberMax := map[string]int{}
	for _, u := range p.Uplinks {
		if u.PortChannel != "" && laneUp(u.State) && u.Speed > memberMax[u.PortChannel] {
			memberMax[u.PortChannel] = u.Speed
		}
	}
	totalSpeed, totalVHBAGbps := 0, 0
	for _, l := range lanes {
		if laneUp(l.State) && l.SpeedGbps > 0 {
			totalSpeed += l.SpeedGbps
		}
		totalVHBAGbps += l.VHBAGbps
	}
	util := func(bps float64, gbps int) *float64 {
		lr := mdssrc.FCLineRateBytes(float64(gbps))
		if lr <= 0 {
			return nil
		}
		u := bps / lr
		return &u
	}
	for i := range lanes {
		l := &lanes[i]
		if peakOK[i] && l.SpeedGbps > 0 {
			l.PeakUtil = util(peak[i], l.SpeedGbps)
		}
		if !laneUp(l.State) || l.SpeedGbps <= 0 {
			l.DownNote = "down or speed not reported: nothing to lose"
			continue
		}
		if l.PortChannel && l.MembersUp >= 2 && memberMax[strings.TrimPrefix(l.Lane, "pc-")] > 0 {
			l.DownWhat = "one member"
			l.DownSpeedGbps = l.SpeedGbps - memberMax[strings.TrimPrefix(l.Lane, "pc-")]
			l.DownRatio = float64(l.VHBAGbps) / float64(l.DownSpeedGbps)
			if peakOK[i] {
				l.DownUtil = util(peak[i], l.DownSpeedGbps)
			} else {
				l.DownNote = "no MDS load read for this port-channel"
			}
		} else {
			l.DownWhat = "the lane"
			l.DownSpeedGbps = totalSpeed - l.SpeedGbps
			if l.DownSpeedGbps <= 0 {
				l.DownNote = "the FI's only uplink on fabric " + p.Side + ": its vHBAs lose this fabric until it is back (the other FI carries their I/O)"
				continue
			}
			l.DownRatio = float64(totalVHBAGbps) / float64(l.DownSpeedGbps)
			if fiPeakOK {
				l.DownUtil = util(fiPeak, l.DownSpeedGbps)
			} else {
				l.DownNote = "MDS load not read for every uplink of this FI"
			}
		}
		if l.DownUtil != nil && *l.DownUtil > fiOneDownWarn {
			l.Over = true
			what := "one member of " + l.Lane
			if l.DownWhat == "the lane" {
				what = l.Lane + " (vHBAs repin to the FI's other uplinks)"
			}
			issues = append(issues, fmt.Sprintf("%s/%s: with %s down, last week's peak would run the remaining %d Gb/s at %.0f%%",
				p.Domain, p.Side, what, l.DownSpeedGbps, *l.DownUtil*100))
		}
	}
	return issues
}

// fiLoad reads last week's peaks and fills the FI's uplink load.
func (s *Server) fiLoad(ctx context.Context, p *topology.FIPage) *FIUplinkLoad {
	lanes, match := fiLanes(p)
	fiLoadCount(p, lanes, match)
	out := &FIUplinkLoad{Lanes: lanes, AssumedVHBAGbps: fiVHBAGbps}
	if !p.PinningKnown && len(lanes) > 1 {
		out.Notes = append(out.Notes, "UCS gives no pinning for this FI: vHBAs are counted by the MDS logins behind each uplink's port (a vHBA not logged in is on none).")
	}
	out.Notes = append(out.Notes, fmt.Sprintf("UCS reports no vHBA speed: combined speed counts %d Gb/s per vHBA.", fiVHBAGbps))
	peak := make([]float64, len(lanes))
	peakOK := make([]bool, len(lanes))
	var fiPeak float64
	fiPeakOK := false
	if s.Metrics == nil {
		out.Notes = append(out.Notes, "No metrics store: no load, ratios only.")
		fiOneDown(p, lanes, peak, peakOK, 0, false)
		out.Lanes = lanes
		return out
	}
	sel := func(sw string, ports []string, m string) string {
		return fmt.Sprintf("%s{instance=%q,port=~%s}", m, sw, metricRE(ports))
	}
	// The busier direction's peak: rx and tx read apart (two unlabelled
	// series cannot be joined with "or").
	peakOf := func(expr func(m string) string) (float64, bool) {
		var best float64
		got := false
		for _, m := range []string{"sanset_mds_port_rx_bytes_per_second", "sanset_mds_port_tx_bytes_per_second"} {
			v, err := s.instant(ctx, fmt.Sprintf("max_over_time((sum(%s))[7d:5m])", expr(m)), func(map[string]string) string { return "" })
			if err != nil {
				continue
			}
			if x, ok := v[""]; ok {
				best, got = max(best, x), true
			}
		}
		return best, got
	}
	var loads []func()
	all := true
	var allParts []func(string) string
	for i := range lanes {
		l := lanes[i]
		if len(l.Ports) == 0 {
			if laneUp(l.State) {
				all = false
			}
			continue
		}
		f := func(m string) string { return sel(l.Switch, l.Ports, m) }
		if laneUp(l.State) {
			allParts = append(allParts, f)
		}
		loads = append(loads, func() { peak[i], peakOK[i] = peakOf(f) })
	}
	if all && len(allParts) > 0 {
		// One switch (the usual FI): one selector; else each lane's, joined.
		sws := map[string]bool{}
		var ports []string
		for _, l := range lanes {
			if laneUp(l.State) && len(l.Ports) > 0 {
				sws[l.Switch] = true
				ports = append(ports, l.Ports...)
			}
		}
		loads = append(loads, func() {
			fiPeak, fiPeakOK = peakOf(func(m string) string {
				if len(sws) == 1 {
					for sw := range sws {
						return sel(sw, ports, m)
					}
				}
				var ps []string
				for _, f := range allParts {
					ps = append(ps, f(m))
				}
				return strings.Join(ps, " or ")
			})
		})
	}
	parallel(loads...)
	out.Issues = fiOneDown(p, lanes, peak, peakOK, fiPeak, fiPeakOK)
	out.Lanes = lanes
	return out
}

// SwitchFILoad is one FI's lanes that land on a switch, for the switch page.
type SwitchFILoad struct {
	FI     string // "domain/A"
	Lanes  []FILane
	Issues []string
}

// fiLoadRoutes: the switch page's FI port-channel rows, and every FI whose
// one-down load passes the warning (the issue list).
func (s *Server) fiLoadRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/fabric/fi-load", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		sw := r.URL.Query().Get("switch")
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		fis, err := t.FIs(ctx)
		if err != nil {
			return nil, err
		}
		out := []SwitchFILoad{}
		for _, f := range fis {
			p, err := t.FIDetail(ctx, f.Domain, f.Side)
			if err != nil {
				continue
			}
			if sw != "" && !fiOnSwitch(p, sw) {
				continue
			}
			ld := s.fiLoad(ctx, p)
			row := SwitchFILoad{FI: f.Domain + "/" + f.Side, Issues: ld.Issues}
			for _, l := range ld.Lanes {
				if sw == "" || l.Switch == sw {
					row.Lanes = append(row.Lanes, l)
				}
			}
			if sw == "" && len(row.Issues) == 0 {
				continue // the fleet list: only FIs with an issue
			}
			out = append(out, row)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].FI < out[j].FI })
		return out, nil
	}))
}

func fiOnSwitch(p *topology.FIPage, sw string) bool {
	for _, pc := range p.PortChannels {
		if pc.Switch == sw {
			return true
		}
	}
	for _, u := range p.Uplinks {
		if u.Switch == sw {
			return true
		}
	}
	return false
}
