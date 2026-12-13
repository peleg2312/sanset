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
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// CongestedPort is one port with a congestion role.
type CongestedPort struct {
	Switch, Fabric, Port string
	Kind                 string  // host | array | isl | fi | other
	Attached             string  // host name, "PowerMax 000120000412 FA-1D:4", "ISL", ...
	Host                 string  // vc/host for a host link
	Role                 string  // culprit | victim | spreading
	Cause                string  // slow-drain | over-utilization | victim | isl-tx | isl-rx
	Text                 string  // one line for people
	TxWaitPct, RxWaitPct float64 // % of the last 15 minutes
	Util                 float64 // 0-1, last 15 minutes
	CreditLoss           float64 // last 24 h
	Discards             float64 // timeout discards, last 24 h
	TxWaitPeak           float64 // worst 15 minutes in 24 h, %
	// Array and ArrayPort: the array front-end port on an array link
	// (PowerMax serial or NetApp cluster, and its port), for a link.
	Array     string `json:",omitempty"`
	ArrayPort string `json:",omitempty"`
	// Drainer: on a UCS FI uplink (NPV, many vHBAs behind one port), the
	// vHBA SAN Analytics points at as the slow drainer, or why that is not
	// known (fidrain.go).
	Drainer string `json:",omitempty"`
}

type congestionResp struct {
	Ports                         []CongestedPort // culprits first
	Culprits, Victims, Spreading  int
	RxWait                        bool // any switch reports RxWait (NX-OS 8.5+/9.x)
	TxWaitWarn, UtilWarn, UtilBad float64
	Errors                        []string
	At                            time.Time

	// NoTxWait: switches whose ports report load but no TxWait (NX-OS 8.2:
	// no JSON for "show interface counters detailed"). Slow drain is not
	// measured there: "no congestion" would be a guess.
	NoTxWait []string `json:",omitempty"`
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
	out := congestionView(v, r.URL.Query().Get("switch"))
	if s.gameBlind {
		out = blindCongestion(out)
	}
	writeJSON(w, out)
}

// blindCongestion: in a detective game day the port's numbers stay, the
// cause ("slow drain", "over-utilization") and its sentence go. A copy: the
// cached answer is shared.
func blindCongestion(v *congestionResp) *congestionResp {
	c := *v
	c.Ports = slices.Clone(v.Ports)
	for i := range c.Ports {
		c.Ports[i].Cause, c.Ports[i].Text = "", ""
		c.Ports[i].Drainer = "" // the slow-drainer sentence is a verdict too (fidrain.go)
	}
	return &c
}

// congestionView keeps one switch's ports and counts them (the switch page's
// Congestion tab); no switch: the cached answer as it is.
func congestionView(v *congestionResp, sw string) *congestionResp {
	if sw == "" {
		return v
	}
	c := *v
	c.Ports = []CongestedPort{}
	c.Culprits, c.Victims, c.Spreading = 0, 0, 0
	for _, p := range v.Ports {
		if p.Switch != sw {
			continue
		}
		switch p.Role {
		case "culprit":
			c.Culprits++
		case "victim":
			c.Victims++
		default:
			c.Spreading++
		}
		c.Ports = append(c.Ports, p)
	}
	return &c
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
		func() {
			c.txw, e[0] = s.instant(ctx, by+"("+counterInc("sanset_mds_port_txwait_total", "", "15m")+")", key)
		},
		func() {
			c.rxw, e[1] = s.instant(ctx, by+"("+counterInc("sanset_mds_port_rxwait_total", "", "15m")+")", key)
		},
		func() {
			c.util, e[2] = s.instant(ctx, by+"(avg_over_time(sanset_mds_port_utilization_ratio[15m]))", key)
		},
		func() {
			c.loss, e[3] = s.instant(ctx, by+"("+counterInc("sanset_mds_port_credit_loss_total", "", "24h")+")", key)
		},
		func() {
			c.disc, e[4] = s.instant(ctx, by+"("+counterInc("sanset_mds_port_timeout_discards_total", "", "24h")+")", key)
		},
		func() {
			c.txwPk, e[5] = s.instant(ctx, by+"("+counterPeak("sanset_mds_port_txwait_total", "")+")", key)
		},
	)
	out := classifyCongestion(ports, c, lim().TxWaitWarn, lim().PortWarn/100, lim().PortBad/100)
	s.fiDrainers(ctx, t, len(out.Ports), func(i int) (string, string, bool) {
		p := out.Ports[i]
		return p.Switch, p.Port, p.Kind == "fi" && p.Role == "culprit" && p.Cause == "slow-drain"
	}, func(i int, d *FIDrain) { out.Ports[i].Drainer = d.Text })
	for i, err := range e {
		if err != nil {
			out.Errors = append(out.Errors, []string{"TxWait", "RxWait", "utilization", "credit loss", "timeout discards", "TxWait peak"}[i]+": "+err.Error())
		}
	}
	return out, nil
}

// discardsMin: timeout discards in 24 h that list a port with no TxWait of
// note (a frame or two is noise; dozens are I/Os the hosts retried).
const discardsMin = 20.0

// ticksPct turns TxWait/RxWait ticks (2.5 µs) over 15 minutes into % of
// the time, at most 100.
func ticksPct(ticks float64) float64 { return round2(min(ticks*2.5e-6/900*100, 100)) }

// counterPerSec is the most a port can count per second, per MDS counter:
// TxWait/RxWait tick every 2.5 µs; a credit-loss recovery takes at least a
// second; timeout discards are frames held past 500 ms, so at most the
// port's buffers (a few thousand frames) twice a second; frames and errors
// at most a 64G link's frame rate. A 15-minute step past this is not
// traffic: the counter was reset or the series just appeared and its first
// sample was counted from 0 (2.99 million credit losses in one step).
var counterPerSec = map[string]float64{
	"sanset_mds_port_txwait_total":           1 / 2.5e-6,
	"sanset_mds_port_rxwait_total":           1 / 2.5e-6,
	"sanset_mds_port_credit_loss_total":      1,
	"sanset_mds_port_timeout_discards_total": 20000,
	"sanset_mds_port_tx_credit_zero_total":   4e6,
	"sanset_mds_port_crc_errors_total":       4e6,

	// Link resets and failures: a re-initialisation takes milliseconds at
	// least; FEC blocks at most a 64G link's block rate (diagnose_linkfab.go).
	"sanset_mds_port_link_resets_total":     1000,
	"sanset_mds_port_link_failures_total":   1000,
	"sanset_mds_port_fec_corrected_total":   1e8,
	"sanset_mds_port_fec_uncorrected_total": 1e8,
}

// counterStep is the 15-minute increase of an MDS counter, left out where
// it is implausible. sel is a label selector ("{...}" or "").
//
// Left out too where the series has no sample before the step: a series
// that just appeared (a new install, a new port) has no earlier value, and
// VictoriaMetrics' increase() then counts a small first value from 0. MDS
// counters count since the switch came up, so a port's 4 link resets of
// last month would read as 4 resets in the last 15 minutes for the first
// hour after SANset starts (fab-link-reset blamed on every path).
func counterStep(metric, sel string) string {
	// Twice the window: the increase also spans the sample before it.
	return fmt.Sprintf("(increase(%s%s[15m]) <= %g and tfirst_over_time(%s%s[1h]) <= time() - 900)",
		metric, sel, counterPerSec[metric]*1800, metric, sel)
}

// counterInc is a counter's increase over win ("15m", "1h", "24h"): the sum
// of its plausible 15-minute steps, so one reset or first sample cannot
// count as millions of events.
func counterInc(metric, sel, win string) string {
	if win == "15m" {
		return counterStep(metric, sel)
	}
	return fmt.Sprintf("sum_over_time(%s[%s:15m])", counterStep(metric, sel), win)
}

// counterPeak is a counter's worst plausible 15 minutes in the last 24 hours.
func counterPeak(metric, sel string) string {
	return fmt.Sprintf("max_over_time(%s[24h:15m])", counterStep(metric, sel))
}

// portKind: what the port connects to (topology.PortKind, one rule set for every page).
func portKind(p topology.FabricPort) string { return p.KindOf() }

// attachedName says what is on the other end of a switch port.
func attachedName(p topology.FabricPort, kind string) string {
	switch kind {
	case "host":
		_, h, _ := strings.Cut(p.Host, "/")
		return h
	case "array":
		if p.Array != "" {
			return arrayName(p.Array) + " " + p.ArrayPort
		}
		if strings.Contains(p.WWPN, ":00:a0:98:") {
			return "NetApp LIF " + p.WWPN
		}
		if strings.HasPrefix(p.WWPN, "50:00:09:7") {
			return "PowerMax"
		}
		return "array " + p.WWPN
	case "isl":
		return "ISL"
	case "core":
		return "core switch (NPV uplink)"
	case "fi":
		return "UCS uplink"
	}
	return p.WWPN
}

// arrayOf and arrayPortOf are the array and its front-end port on an array
// link, so the UI links them without parsing Attached.
func arrayOf(p topology.FabricPort, kind string) string {
	if kind != "array" {
		return ""
	}
	return p.Array
}

func arrayPortOf(p topology.FabricPort, kind string) string {
	if kind != "array" || p.Array == "" {
		return ""
	}
	return p.ArrayPort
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
	// A port-channel member is reported through its port-channel (its
	// counters are the members' sum): listed alone too, one busy UCS FI
	// uplink showed as five culprits, the members as "other".
	hasPC := map[string]bool{}
	for _, p := range ports {
		if topology.IsPortChannel(p.Port) {
			hasPC[p.Switch+"/"+p.Port] = true
		}
	}
	for _, p := range ports {
		if p.Channel != "" && hasPC[p.Switch+"/"+p.Channel] {
			continue
		}
		k := p.Switch + "/" + p.Port
		cp := CongestedPort{Switch: p.Switch, Fabric: p.Fabric, Port: p.Port, Kind: portKind(p), Host: p.Host,
			TxWaitPct: ticksPct(c.txw[k]), RxWaitPct: ticksPct(c.rxw[k]), Util: round2(c.util[k]),
			CreditLoss: c.loss[k], Discards: c.disc[k], TxWaitPeak: ticksPct(c.txwPk[k])}
		cp.Attached = attachedName(p, cp.Kind)
		cp.Array, cp.ArrayPort = arrayOf(p, cp.Kind), arrayPortOf(p, cp.Kind)
		// Compare the unrounded load, as the fabric page does: 0.896 shows as 90% but is
		// under a 90% port_bad, so the two pages count the same busy ports.
		util := c.util[k]
		tx := cp.TxWaitPct >= warnPct || cp.CreditLoss > 0
		rx := cp.RxWaitPct >= warnPct
		// An NPV MDS's core uplink is a link between switches as an ISL is.
		isl := cp.Kind == "isl" || cp.Kind == "core"
		switch {
		case isl && tx:
			cp.Role, cp.Cause = "spreading", "isl-tx"
			cp.Text = "The switch at the other end of this link is not taking frames: congestion spreading between switches."
		case isl && rx:
			cp.Role, cp.Cause = "spreading", "isl-rx"
			cp.Text = "This switch holds credits back on the link because its buffers are full: look for a slow device on this switch."
		case !isl && tx:
			cp.Role, cp.Cause = "culprit", txWaitCause(util, utilWarn)
			if cp.Cause == "slow-drain" {
				cp.Text = "Slow drain: the attached device is slow to return buffer credits, so frames for it queue in the switch."
				if cp.CreditLoss > 0 {
					cp.Text += " The link was reset for lack of credits (credit loss)."
				}
			} else {
				cp.Text = "Over-utilization: the device asks for more data than its link carries, so frames queue in the switch."
			}
		case !isl && util >= utilBad:
			cp.Role, cp.Cause = "culprit", "over-utilization"
			cp.Text = "Over-utilization: the link runs near line rate; the device asks for more than it can take."
		case !isl && cp.Discards >= discardsMin:
			// Frames dropped past the drop timeout with little TxWait: the
			// stalls are short, the drops are what shows them (fab-timeout-drops).
			cp.Role, cp.Cause = "culprit", "timeout-drops"
			cp.Text = fmt.Sprintf("Frames dropped: the switch threw away %s frames toward the attached device in 24 h after they waited past the drop timeout. Each one is an I/O the host times out and retries.", num(&cp.Discards))
		case !isl && rx:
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
	rank["timeout-drops"] = 1 // with over-utilization: a port at fault, after slow drain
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
	out.NoTxWait = noTxWait(ports, c)
	return out
}
