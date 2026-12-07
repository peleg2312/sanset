package api

// Fabric congestion: which switch port is the culprit, which are victims and
// which links spread it, by Cisco's reading of the MDS counters
// (docs/congestion.md):
//   - TxWait on an F port: the attached device is slow to return credits
//     (slow drain): culprit.
//   - High Tx utilization on an F port (over the "bad" level, or TxWait on a
//     port over the "warning" level): the device asks for more than the link
//     carries (over-utilization): culprit.
//   - RxWait on an F port: the switch holds credits back from the device
//     because its own buffers are full: victim.
//   - TxWait on an ISL: the switch at the other end is not taking frames;
//     RxWait on an ISL: this switch holds credits back on the link. Either way
//     congestion is spreading between switches.

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// CongestedPort is one port with a congestion role.
type CongestedPort struct {
	Switch, Fabric, Port string
	Kind                 string  // host | array | isl | fi | other
	Attached             string  // host name, "PMAX …0412 FA-1D:4", "ISL", ...
	Host                 string  // vc/host for a host link
	Role                 string  // culprit | victim | spreading
	Cause                string  // slow-drain | over-utilization | victim | isl-tx | isl-rx
	Text                 string  // one line for people
	TxWaitPct, RxWaitPct float64 // % of the last 15 minutes
	Util                 float64 // 0-1, last 15 minutes
	CreditLoss           float64 // last 24 h
	Discards             float64 // timeout discards, last 24 h
	TxWaitPeak           float64 // worst 15 minutes in 24 h, %
}

type congestionResp struct {
	Ports                         []CongestedPort // culprits first
	Culprits, Victims, Spreading  int
	RxWait                        bool // any switch reports RxWait (NX-OS 8.5+/9.x)
	TxWaitWarn, UtilWarn, UtilBad float64
	Errors                        []string
	At                            time.Time
}

func (s *Server) congestion(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	t, err := s.Snaps.Get()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	sha, _ := s.Snaps.Info()
	v, err := s.congCache.get(sha, func() (*congestionResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.loadCongestion(ctx, t)
	})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, v)
}

// congCounters is what the rules read per "switch/port".
type congCounters struct {
	txw, rxw, util, loss, disc, txwPk map[string]float64
}

func (s *Server) loadCongestion(ctx context.Context, t *topology.Snapshot) (*congestionResp, error) {
	ports, err := t.FabricPorts(ctx)
	if err != nil {
		return nil, err
	}
	key := func(l map[string]string) string { return l["instance"] + "/" + l["port"] }
	var c congCounters
	var e [6]error
	by := "max by (instance, port) "
	parallel(
		func() { c.txw, e[0] = s.instant(ctx, by+"(increase(sanset_mds_port_txwait_total[15m]))", key) },
		func() { c.rxw, e[1] = s.instant(ctx, by+"(increase(sanset_mds_port_rxwait_total[15m]))", key) },
		func() {
			c.util, e[2] = s.instant(ctx, by+"(avg_over_time(sanset_mds_port_utilization_ratio[15m]))", key)
		},
		func() { c.loss, e[3] = s.instant(ctx, by+"(increase(sanset_mds_port_credit_loss_total[24h]))", key) },
		func() {
			c.disc, e[4] = s.instant(ctx, by+"(increase(sanset_mds_port_timeout_discards_total[24h]))", key)
		},
		func() {
			c.txwPk, e[5] = s.instant(ctx, by+"(max_over_time(increase(sanset_mds_port_txwait_total[15m])[24h:15m]))", key)
		},
	)
	out := classifyCongestion(ports, c, lim().TxWaitWarn, lim().PortWarn/100, lim().PortBad/100)
	for i, err := range e {
		if err != nil {
			out.Errors = append(out.Errors, []string{"TxWait", "RxWait", "utilization", "credit loss", "timeout discards", "TxWait peak"}[i]+": "+err.Error())
		}
	}
	return out, nil
}

// ticksPct turns TxWait/RxWait ticks (2.5 µs) over 15 minutes into % of the time.
func ticksPct(ticks float64) float64 { return round2(ticks * 2.5e-6 / 900 * 100) }

func portKind(p topology.FabricPort) string {
	m := strings.ToUpper(p.Mode)
	switch {
	case m == "E" || m == "TE" || strings.HasPrefix(strings.ToLower(p.Port), "port-channel") && p.Logins == 0:
		return "isl"
	case p.Array != "" || strings.HasPrefix(p.WWPN, "50:00:09:7") || strings.Contains(p.WWPN, ":00:a0:98:"):
		return "array" // PowerMax (EMC OUI) or NetApp (00:a0:98) target
	case p.Logins > 1:
		return "fi" // a UCS fabric interconnect (NPV uplink) carrying many vHBAs
	case p.Host != "":
		return "host"
	}
	return "other"
}

// attachedName says what is on the other end of a switch port.
func attachedName(p topology.FabricPort, kind string) string {
	switch kind {
	case "host":
		_, h, _ := strings.Cut(p.Host, "/")
		return h
	case "array":
		if p.Array != "" {
			return "PMAX …" + tail(p.Array, 4) + " " + p.ArrayPort
		}
		if strings.Contains(p.WWPN, ":00:a0:98:") {
			return "NetApp LIF " + p.WWPN
		}
		return "PowerMax"
	case "isl":
		return "ISL"
	case "fi":
		return "UCS uplink"
	}
	return p.WWPN
}

// txWaitCause names why frames wait for credits on a non-ISL port: waiting
// on a link at or over the busy threshold (utilWarn, 0-1) is the link being
// too small (over-utilization), not a slow device (slow drain). The fabric
// page and the congestion page both use it, so they agree.
func txWaitCause(util, utilWarn float64) string {
	if util >= utilWarn {
		return "over-utilization"
	}
	return "slow-drain"
}

// classifyCongestion applies the rules. Pure, for tests.
func classifyCongestion(ports []topology.FabricPort, c congCounters, warnPct, utilWarn, utilBad float64) *congestionResp {
	out := &congestionResp{Ports: []CongestedPort{}, TxWaitWarn: warnPct, UtilWarn: utilWarn, UtilBad: utilBad, At: time.Now().UTC()}
	out.RxWait = len(c.rxw) > 0
	for _, p := range ports {
		k := p.Switch + "/" + p.Port
		cp := CongestedPort{Switch: p.Switch, Fabric: p.Fabric, Port: p.Port, Kind: portKind(p), Host: p.Host,
			TxWaitPct: ticksPct(c.txw[k]), RxWaitPct: ticksPct(c.rxw[k]), Util: round2(c.util[k]),
			CreditLoss: c.loss[k], Discards: c.disc[k], TxWaitPeak: ticksPct(c.txwPk[k])}
		cp.Attached = attachedName(p, cp.Kind)
		tx := cp.TxWaitPct >= warnPct || cp.CreditLoss > 0
		rx := cp.RxWaitPct >= warnPct
		switch {
		case cp.Kind == "isl" && tx:
			cp.Role, cp.Cause = "spreading", "isl-tx"
			cp.Text = "The switch at the other end of this link is not taking frames: congestion spreading between switches."
		case cp.Kind == "isl" && rx:
			cp.Role, cp.Cause = "spreading", "isl-rx"
			cp.Text = "This switch holds credits back on the link because its buffers are full: look for a slow device on this switch."
		case cp.Kind != "isl" && tx:
			cp.Role, cp.Cause = "culprit", txWaitCause(cp.Util, utilWarn)
			if cp.Cause == "slow-drain" {
				cp.Text = "Slow drain: the attached device is slow to return buffer credits, so frames for it queue in the switch."
				if cp.CreditLoss > 0 {
					cp.Text += " The link was reset for lack of credits (credit loss)."
				}
			} else {
				cp.Text = "Over-utilization: the device asks for more data than its link carries, so frames queue in the switch."
			}
		case cp.Kind != "isl" && cp.Util >= utilBad:
			cp.Role, cp.Cause = "culprit", "over-utilization"
			cp.Text = "Over-utilization: the link runs near line rate; the device asks for more than it can take."
		case cp.Kind != "isl" && rx:
			cp.Role, cp.Cause = "victim", "victim"
			cp.Text = "Victim: the device has frames to send but the switch holds credits back, because congestion elsewhere filled its buffers."
		default:
			continue
		}
		switch cp.Role {
		case "culprit":
			out.Culprits++
		case "victim":
			out.Victims++
		default:
			out.Spreading++
		}
		out.Ports = append(out.Ports, cp)
	}
	// Culprits, then spreading links, then victims; slow drain before
	// over-utilization; then the longest wait.
	rank := map[string]int{"slow-drain": 0, "over-utilization": 1, "isl-rx": 2, "isl-tx": 3, "victim": 4}
	sort.SliceStable(out.Ports, func(i, j int) bool {
		a, b := out.Ports[i], out.Ports[j]
		if rank[a.Cause] != rank[b.Cause] {
			return rank[a.Cause] < rank[b.Cause]
		}
		if wa, wb := a.TxWaitPct+a.RxWaitPct, b.TxWaitPct+b.RxWaitPct; wa != wb {
			return wa > wb
		}
		return a.Util > b.Util
	})
	return out
}
