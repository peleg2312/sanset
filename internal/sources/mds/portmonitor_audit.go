package mds

import (
	"fmt"
	"sort"
	"strings"
)

// Port-monitor policy audit (docs/port-monitor.md): each switch's active
// policies against the reference (Cisco's sample policies, config
// overrides), its fabric twin and the majority of switches. Findings carry
// plain text and the config lines that would fix them, as text: SANset
// never applies them.

// PMonFinding is one thing the audit found on one switch.
type PMonFinding struct {
	Switch   string   `json:"switch"`
	Fabric   string   `json:"fabric"`
	Severity string   `json:"severity"` // crit | warn | info
	Kind     string   `json:"kind"`
	Type     string   `json:"type,omitempty"` // edge | core
	Policy   string   `json:"policy,omitempty"`
	Counter  string   `json:"counter,omitempty"`
	Text     string   `json:"text"`
	Fix      []string `json:"fix"` // config lines, never applied
}

// PMonSwitch is one switch's audit.
type PMonSwitch struct {
	Switch   string        `json:"switch"`
	Fabric   string        `json:"fabric"`
	Release  string        `json:"release"`
	Twin     string        `json:"twin,omitempty"`
	Edge     string        `json:"edge"` // active policy for edge ports ("" none)
	Core     string        `json:"core"`
	Config   *PMonConfig   `json:"config"`
	Findings []PMonFinding `json:"findings"`
	Crit     int           `json:"crit"`
	Warn     int           `json:"warn"`
	Info     int           `json:"info"`
}

// Finding kinds.
const (
	PMonNotEnabled    = "monitor_off"      // no port-monitor enable
	PMonNoPolicy      = "no_policy"        // no active policy for a port type
	PMonDefaultOnly   = "default_only"     // only the built-in default policy
	PMonMissing       = "missing_counter"  // reference counter not monitored
	PMonImplicit      = "implicit_counter" // counter on default values (not in the config)
	PMonLooser        = "looser"           // threshold looser than the reference
	PMonStricter      = "stricter"         // threshold stricter than the reference
	PMonEdgeCore      = "edge_core"        // edge/core mix-up
	PMonOneForAll     = "one_policy_all"   // one policy for every port type
	PMonPortguardDown = "portguard_shut"   // portguard errordisable
	PMonPortguardFlap = "portguard_flap"   // portguard flap
	PMonSlowportOff   = "slowport_off"     // system timeout slowport-monitor missing
	PMonSlowportHigh  = "slowport_high"    // slowport-monitor delay above the reference
	PMonNoSyslog      = "no_syslog"        // alerts without syslog
	PMonTwin          = "twin_differs"     // differs from the fabric twin
	PMonMajority      = "majority_differs" // differs from most switches
	PMonUnknown       = "unknown_lines"    // lines the parser does not know
)

var pmonTypes = []string{"edge", "core"}

// pmonTypeWhat says, in site terms, what ports a type covers.
func pmonTypeWhat(ptype string, c *PMonConfig) string {
	if ptype == "core" {
		if c.NPIV {
			return "core ports (ISLs and the uplinks from NPV switches such as UCS fabric interconnects: every host behind them)"
		}
		return "core ports (ISLs and links to NPV switches)"
	}
	return "edge ports (array ports and hosts cabled straight to the switch)"
}

// AuditPortMonitor audits every switch. configs: switch -> cleaned running
// config; fabrics: switch -> fabric (A|B); twinOf gives a switch's twin ("" none).
func AuditPortMonitor(configs, fabrics map[string]string, ref *PMonReference, twinOf func(string) string) []*PMonSwitch {
	var names []string
	for n := range configs {
		names = append(names, n)
	}
	sort.Strings(names)
	parsed := map[string]*PMonConfig{}
	for _, n := range names {
		parsed[n] = ParsePortMonitor(configs[n])
	}
	sigs := map[string]map[string]string{} // switch -> key -> signature
	for _, n := range names {
		sigs[n] = pmonSigs(parsed[n], ref)
	}
	out := make([]*PMonSwitch, 0, len(names))
	for _, n := range names {
		c := parsed[n]
		s := &PMonSwitch{Switch: n, Fabric: fabrics[n], Release: c.Release, Config: c, Findings: []PMonFinding{}}
		if p := c.Active("edge"); p != nil {
			s.Edge = p.Name
		}
		if p := c.Active("core"); p != nil {
			s.Core = p.Name
		}
		if twinOf != nil {
			s.Twin = twinOf(n)
			if _, ok := configs[s.Twin]; !ok {
				s.Twin = ""
			}
		}
		add := func(f PMonFinding) {
			f.Switch, f.Fabric = n, s.Fabric
			if f.Fix == nil {
				f.Fix = []string{}
			}
			s.Findings = append(s.Findings, f)
		}
		auditOne(c, ref, add)
		auditPeers(n, s.Twin, fabrics[s.Twin], names, sigs, add)
		sort.SliceStable(s.Findings, func(i, j int) bool { return sevRank(s.Findings[i].Severity) < sevRank(s.Findings[j].Severity) })
		for _, f := range s.Findings {
			switch f.Severity {
			case "crit":
				s.Crit++
			case "warn":
				s.Warn++
			default:
				s.Info++
			}
		}
		out = append(out, s)
	}
	return out
}

func sevRank(s string) int {
	switch s {
	case "crit":
		return 0
	case "warn":
		return 1
	}
	return 2
}

// auditOne compares one switch with the reference.
func auditOne(c *PMonConfig, ref *PMonReference, add func(PMonFinding)) {
	if !c.Enabled {
		add(PMonFinding{Severity: "crit", Kind: PMonNotEnabled,
			Text: "Port monitor is turned off (no port-monitor enable): no counter on any port raises an alert.",
			Fix:  []string{"port-monitor enable"}})
		return
	}
	edge, core := c.Active("edge"), c.Active("core")
	if edge != nil && edge.Builtin && core != nil && core.Builtin {
		add(PMonFinding{Severity: "warn", Kind: PMonDefaultOnly, Policy: "default",
			Text: "Only the switch's built-in default policy is active: one set of values for edge and core ports, " +
				"and its thresholds are not in the running config, so they cannot be checked. Cisco suggests separate edge and core policies.",
			Fix: append(RefPolicyLines(c, ref, "edge", "SANset_Edge"), RefPolicyLines(c, ref, "core", "SANset_Core")...)})
	}
	bothDefault := edge != nil && edge.Builtin && core != nil && core.Builtin
	if edge != nil && core != nil && edge == core && !edge.Builtin {
		add(PMonFinding{Severity: "info", Kind: PMonOneForAll, Policy: edge.Name,
			Text: fmt.Sprintf("Policy %s covers edge and core ports alike. Cisco's samples differ by type "+
				"(credit-loss-reco 4 on edge, 1 on core; tx-discards and timeout-discards 50 vs 100; tx-slowport-oper-delay 50 vs 80 ms).", edge.Name),
			Fix: append(RefPolicyLines(c, ref, "edge", "SANset_Edge"), RefPolicyLines(c, ref, "core", "SANset_Core")...)})
	}
	for _, t := range pmonTypes {
		p := c.Active(t)
		if bothDefault {
			break // one finding above says it all
		}
		if p == nil {
			sev := "warn"
			if t == "core" && c.NPIV {
				sev = "crit"
			}
			add(PMonFinding{Severity: sev, Kind: PMonNoPolicy, Type: t,
				Text: fmt.Sprintf("No active port-monitor policy watches %s: slow drain and link errors there raise no alert.", pmonTypeWhat(t, c)),
				Fix:  RefPolicyLines(c, ref, t, "SANset_"+titleType(t))})
			continue
		}
		if p.Builtin {
			add(PMonFinding{Severity: "warn", Kind: PMonDefaultOnly, Type: t, Policy: "default",
				Text: fmt.Sprintf("%s run on the built-in default policy: its thresholds are not in the running config and are not Cisco's %s sample.", capFirst(pmonTypeWhat(t, c)), t),
				Fix:  RefPolicyLines(c, ref, t, "SANset_"+titleType(t))})
			continue
		}
		lname := strings.ToLower(p.Name)
		other := "core"
		if t == "core" {
			other = "edge"
		}
		if p.Type == t && strings.Contains(lname, other) && !strings.Contains(lname, t) {
			add(PMonFinding{Severity: "warn", Kind: PMonEdgeCore, Type: t, Policy: p.Name,
				Text: fmt.Sprintf("Policy %s is named for %s ports but is active on %s ports (logical-type %s): check that the right policy went to each type.", p.Name, other, t, t)})
		}
		auditCounters(c, ref, t, p, add)
	}
	auditSlowport(c, ref, edge, core, add)
	var unk []string
	unk = append(unk, c.Unknown...)
	for _, p := range c.Policies {
		for _, u := range p.Unknown {
			unk = append(unk, "port-monitor name "+p.Name+" > "+u)
		}
		for _, k := range p.Counters {
			if len(k.Unknown) > 0 {
				unk = append(unk, fmt.Sprintf("port-monitor name %s > counter %s: %s", p.Name, k.Name, strings.Join(k.Unknown, " ")))
			}
		}
	}
	if len(unk) > 0 {
		add(PMonFinding{Severity: "info", Kind: PMonUnknown,
			Text: fmt.Sprintf("%d port-monitor line%s SANset does not know (newer release?), left out of the audit: %s", len(unk), pmonS(len(unk)), strings.Join(unk, " | "))})
	}
}

func titleType(t string) string { return strings.ToUpper(t[:1]) + t[1:] }

func capFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func pmonS(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// auditCounters compares one active policy, counter by counter, with the reference for its port type.
func auditCounters(c *PMonConfig, ref *PMonReference, t string, p *PMonPolicy, add func(PMonFinding)) {
	for _, name := range ref.Counters(t) {
		rv := ref.Ref[t][name]
		k := p.Effective(name)
		if rv.Off {
			continue // the reference leaves it out; monitoring it anyway is fine
		}
		if k == nil {
			sev := "info"
			if pmonSlowDrain[name] {
				sev = "warn"
			}
			add(PMonFinding{Severity: sev, Kind: PMonMissing, Type: t, Policy: p.Name, Counter: name,
				Text: fmt.Sprintf("%s does not monitor %s on %s ports (%s).", p.Name, name, t, counterWhat(name)),
				Fix:  []string{"port-monitor name " + p.Name, "  " + RefCounterLine(c, name, rv)}})
			continue
		}
		if !k.Explicit {
			add(PMonFinding{Severity: "info", Kind: PMonImplicit, Type: t, Policy: p.Name, Counter: name,
				Text: fmt.Sprintf("%s monitors %s with the switch's default values (no counter line in the config), so they cannot be checked here.", p.Name, name),
				Fix:  []string{"port-monitor name " + p.Name, "  " + RefCounterLine(c, name, rv)}})
			continue
		}
		auditThreshold(c, t, p, k, rv, add)
		auditPortguard(c, t, p, k, add)
		if k.Alerts != nil && !contains(k.Alerts, "syslog") {
			add(PMonFinding{Severity: "info", Kind: PMonNoSyslog, Type: t, Policy: p.Name, Counter: name,
				Text: fmt.Sprintf("%s %s alerts go to %s, not syslog: SANset's Events page and the syslog server do not see them.", p.Name, name, orNone(k.Alerts)),
				Fix:  []string{"port-monitor name " + p.Name, "  " + withAlerts(k.Line)}})
		}
	}
	// Portguard on counters outside the reference (e.g. invalid-crc on a site value).
	for _, k := range p.Counters {
		if _, inRef := ref.Ref[t][k.Name]; !inRef && k.Monitored && k.Explicit {
			auditPortguard(c, t, p, k, add)
		}
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func orNone(l []string) string {
	if len(l) == 0 {
		return "nowhere"
	}
	return strings.Join(l, " and ")
}

// withAlerts rewrites a counter line with "alerts syslog rmon" (other alerts kept).
func withAlerts(line string) string {
	f := strings.Fields(line)
	var out []string
	var alerts []string
	for i := 0; i < len(f); i++ {
		if f[i] == "alerts" {
			for i+1 < len(f) && (f[i+1] == "syslog" || f[i+1] == "rmon" || f[i+1] == "obfl" || f[i+1] == "none") {
				i++
				if f[i] != "none" {
					alerts = append(alerts, f[i])
				}
			}
			continue
		}
		out = append(out, f[i])
	}
	if !contains(alerts, "syslog") {
		alerts = append([]string{"syslog"}, alerts...)
	}
	if !contains(alerts, "rmon") {
		alerts = append(alerts, "rmon")
	}
	// alerts go before portguard / warning-threshold, after the thresholds.
	at := len(out)
	for i, x := range out {
		if x == "portguard" || x == "warning-threshold" || x == "datarate" || x == "percentage" {
			at = i
			break
		}
	}
	res := append([]string{}, out[:at]...)
	res = append(res, "alerts")
	res = append(res, alerts...)
	res = append(res, out[at:]...)
	return strings.Join(res, " ")
}

// counterWhat says in a few words what a counter catches.
func counterWhat(name string) string {
	switch name {
	case "credit-loss-reco":
		return "a port out of credits for a full second and reset: slow drain"
	case "tx-credit-not-available":
		return "share of time the port had no credit to send: slow drain"
	case "txwait":
		return "time frames waited for credit: slow drain"
	case "tx-slowport-oper-delay":
		return "how long the port waited for credit, needs slowport-monitor on"
	case "timeout-discards":
		return "frames dropped after waiting too long: congestion"
	case "tx-discards":
		return "frames dropped on the way out: congestion"
	case "lr-rx", "lr-tx":
		return "link resets: credit loss or a bad link"
	case "link-loss", "sync-loss", "signal-loss":
		return "the link went down or lost sync: cable, optic or host"
	case "invalid-crc", "invalid-words":
		return "bad frames: dirty or failing optic or cable"
	case "tx-datarate", "rx-datarate":
		return "link use above a share of its speed: over-use"
	case "err-pkt-from-port", "err-pkt-to-xbar", "err-pkt-from-xbar":
		return "frames with errors inside the switch"
	}
	return "port counter"
}

// pmonLooseness is how much looser (>1) or stricter (<1) a counter is than
// the reference. Counts are compared as a rate (threshold per second of poll
// interval), percentages and milliseconds by the threshold, and a longer poll
// interval on those (an average over a longer time hides short stalls) as
// the ratio of intervals; the larger of the two wins.
func pmonLooseness(name string, k *PMonCounter, rv PMonRefValue) float64 {
	kp, rp := float64(max(k.Poll, 1)), float64(max(rv.Poll, 1))
	switch pmonUnit(name) {
	case "count":
		rr := float64(rv.Rising) / rp
		kr := float64(k.Rising) / kp
		if rr == 0 {
			if kr == 0 {
				return 1
			}
			return kr + 1
		}
		return kr / rr
	default:
		th := 1.0
		if rv.Rising > 0 {
			th = float64(k.Rising) / float64(rv.Rising)
		} else if k.Rising > 0 {
			th = float64(k.Rising) + 1
		}
		pr := kp / rp
		if th >= 1 && pr >= 1 {
			return max(th, pr)
		}
		if th <= 1 && pr <= 1 {
			return min(th, pr)
		}
		return th * pr // one looser, one stricter: the net effect
	}
}

func auditThreshold(c *PMonConfig, t string, p *PMonPolicy, k *PMonCounter, rv PMonRefValue, add func(PMonFinding)) {
	if k.Poll == 0 || k.Mode == "" {
		return // no threshold on the line (e.g. only FPIN signal thresholds)
	}
	l := pmonLooseness(k.Name, k, rv)
	have := fmt.Sprintf("rising %d every %ds", k.Rising, k.Poll)
	want := fmt.Sprintf("rising %d every %ds", rv.Rising, rv.Poll)
	fix := []string{"port-monitor name " + p.Name, "  " + RefCounterLine(c, k.Name, rv)}
	switch {
	case l >= 1.05:
		sev := "info"
		if pmonSlowDrain[k.Name] && l >= 2 {
			sev = "warn"
		}
		add(PMonFinding{Severity: sev, Kind: PMonLooser, Type: t, Policy: p.Name, Counter: k.Name,
			Text: fmt.Sprintf("%s %s on %s ports is %s looser than Cisco's sample (%s vs %s): it alerts later or not at all.", p.Name, k.Name, t, ratio(l), have, want),
			Fix:  fix})
	case l <= 0.95:
		add(PMonFinding{Severity: "info", Kind: PMonStricter, Type: t, Policy: p.Name, Counter: k.Name,
			Text: fmt.Sprintf("%s %s on %s ports is %s stricter than Cisco's sample (%s vs %s): more alerts; fine if they are wanted.", p.Name, k.Name, t, ratio(1/l), have, want),
			Fix:  fix})
	case k.Mode != "" && rv.Mode != "" && k.Mode != rv.Mode:
		add(PMonFinding{Severity: "info", Kind: PMonLooser, Type: t, Policy: p.Name, Counter: k.Name,
			Text: fmt.Sprintf("%s %s on %s ports counts %s, Cisco's sample %s: the threshold means something else.", p.Name, k.Name, t, k.Mode, rv.Mode),
			Fix:  fix})
	}
}

func ratio(x float64) string {
	if x >= 10 {
		return fmt.Sprintf("×%.0f", x)
	}
	return fmt.Sprintf("×%.1f", x)
}

func auditPortguard(c *PMonConfig, t string, p *PMonPolicy, k *PMonCounter, add func(PMonFinding)) {
	switch k.Portguard {
	case "errordisable":
		sev := "warn"
		what := "an array port or a host cabled straight to the switch loses this path until someone runs shut / no shut"
		if t == "core" {
			what = "an ISL or an uplink from an NPV switch is shut until someone brings it back"
			if c.NPIV {
				sev = "crit"
				what = "a UCS fabric interconnect uplink (or a port-channel member) is shut until someone brings it back: every host behind it loses this path"
			}
		}
		add(PMonFinding{Severity: sev, Kind: PMonPortguardDown, Type: t, Policy: p.Name, Counter: k.Name,
			Text: fmt.Sprintf("%s %s on %s ports has portguard errordisable: when it trips, %s. Cisco suggests notifications only until the thresholds have soaked for weeks.", p.Name, k.Name, t, what),
			Fix:  []string{"port-monitor name " + p.Name, "  " + noPortguard(k.Line)}})
	case "flap":
		sev := "info"
		if t == "core" && c.NPIV {
			sev = "warn"
		}
		add(PMonFinding{Severity: sev, Kind: PMonPortguardFlap, Type: t, Policy: p.Name, Counter: k.Name,
			Text: fmt.Sprintf("%s %s on %s ports has portguard flap: when it trips the link is reset and the hosts on it see their paths drop and come back.", p.Name, k.Name, t),
			Fix:  []string{"port-monitor name " + p.Name, "  " + noPortguard(k.Line)}})
	}
}

// noPortguard drops "portguard <action>" from a counter line.
func noPortguard(line string) string {
	f := strings.Fields(line)
	var out []string
	for i := 0; i < len(f); i++ {
		if f[i] == "portguard" {
			i++
			continue
		}
		out = append(out, f[i])
	}
	return strings.Join(out, " ")
}

func auditSlowport(c *PMonConfig, ref *PMonReference, edge, core *PMonPolicy, add func(PMonFinding)) {
	for _, t := range pmonTypes {
		ms, ok := c.Slowport[t]
		line := SlowportLine(c, ref.SlowportMs, t)
		pol := edge
		if t == "core" {
			pol = core
		}
		if !ok {
			text := fmt.Sprintf("Slowport-monitor is off on %s ports (off by default): the switch does not record ports that wait for credit. Cisco suggests %d ms.", t, ref.SlowportMs)
			if pol != nil {
				if k := pol.Effective("tx-slowport-oper-delay"); k != nil {
					text += fmt.Sprintf(" Policy %s monitors tx-slowport-oper-delay, which stays at 0 while it is off.", pol.Name)
				}
			}
			add(PMonFinding{Severity: "warn", Kind: PMonSlowportOff, Type: t, Text: text, Fix: []string{line}})
			continue
		}
		if ms > ref.SlowportMs {
			add(PMonFinding{Severity: "info", Kind: PMonSlowportHigh, Type: t,
				Text: fmt.Sprintf("Slowport-monitor on %s ports is %d ms; Cisco suggests %d ms (shorter waits are missed).", t, ms, ref.SlowportMs),
				Fix:  []string{line}})
		}
	}
}

// SlowportLine is the slowport-monitor line for a type in the switch's release syntax.
func SlowportLine(c *PMonConfig, ms int, t string) string {
	if !c.AtLeast(8, 1) {
		mode := "F"
		if t == "core" {
			mode = "E"
		}
		return fmt.Sprintf("system timeout slowport-monitor %d mode %s", ms, mode)
	}
	return fmt.Sprintf("system timeout slowport-monitor %d logical-type %s", ms, t)
}

// RefCounterLine is the reference counter line in the switch's release syntax
// (alerts from 8.5(1)).
func RefCounterLine(c *PMonConfig, name string, rv PMonRefValue) string {
	if rv.Off {
		return "no monitor counter " + name
	}
	s := fmt.Sprintf("counter %s poll-interval %d %s rising-threshold %d event %d falling-threshold %d event %d",
		name, rv.Poll, rv.Mode, rv.Rising, rv.RisingEvent, rv.Falling, rv.FallingEvent)
	if c.AtLeast(8, 5) {
		s += " alerts syslog rmon"
	}
	return s
}

// RefPolicyLines is a whole reference policy for one port type, named name,
// and its activation, in the switch's release syntax.
func RefPolicyLines(c *PMonConfig, ref *PMonReference, t, name string) []string {
	out := []string{"port-monitor name " + name}
	if c.AtLeast(8, 1) {
		out = append(out, "  logical-type "+t)
	} else if t == "core" {
		out = append(out, "  port-type trunks")
	} else {
		out = append(out, "  port-type access-port")
	}
	for _, n := range ref.Counters(t) {
		rv := ref.Ref[t][n]
		if rv.Off && !PMonDefaultCounters[n] {
			continue // not monitored by default anyway
		}
		if !rv.Off && !PMonDefaultCounters[n] {
			out = append(out, "  monitor counter "+n)
		}
		out = append(out, "  "+RefCounterLine(c, n, rv))
	}
	return append(out, "port-monitor activate "+name)
}

// pmonSigs are the settings compared across switches: per port type, each
// counter's signature, the slowport delay and the active policy kind.
func pmonSigs(c *PMonConfig, ref *PMonReference) map[string]string {
	out := map[string]string{}
	if !c.Enabled {
		out["enabled"] = "port monitor off"
		return out
	}
	out["enabled"] = "on"
	for _, t := range pmonTypes {
		if ms, ok := c.Slowport[t]; ok {
			out[t+"|slowport"] = fmt.Sprintf("%d ms", ms)
		} else {
			out[t+"|slowport"] = "off"
		}
		p := c.Active(t)
		switch {
		case p == nil:
			out[t+"|policy"] = "none"
			continue
		case p.Builtin:
			out[t+"|policy"] = "built-in default"
			continue
		}
		out[t+"|policy"] = "custom"
		names := map[string]bool{}
		for _, n := range ref.Counters(t) {
			names[n] = true
		}
		for _, k := range p.Counters {
			names[k.Name] = true
		}
		for n := range names {
			out[t+"|"+n] = p.Effective(n).Sig()
		}
	}
	return out
}

// auditPeers compares a switch with its twin and with the majority of switches.
func auditPeers(sw, twin, twinFabric string, names []string, sigs map[string]map[string]string, add func(PMonFinding)) {
	mine := sigs[sw]
	var keys []string
	for k := range mine {
		keys = append(keys, k)
	}
	for _, n := range names { // keys only other switches have
		for k := range sigs[n] {
			if _, ok := mine[k]; !ok {
				mine[k] = "off"
				if strings.HasSuffix(k, "|policy") {
					mine[k] = "none"
				}
				keys = append(keys, k)
			}
		}
	}
	sort.Strings(keys)
	keys = uniqSorted(keys)
	flagged := map[string]bool{}
	if len(names) >= 3 {
		for _, k := range keys {
			count := map[string]int{}
			for _, n := range names {
				v, ok := sigs[n][k]
				if !ok {
					v = absent(k)
				}
				count[v]++
			}
			best, bn := "", 0
			for v, x := range count {
				if x > bn || x == bn && v < best {
					best, bn = v, x
				}
			}
			if bn*2 <= len(names) || mine[k] == best {
				continue
			}
			flagged[k] = true
			add(PMonFinding{Severity: "info", Kind: PMonMajority, Type: keyType(k), Counter: keyCounter(k),
				Text: fmt.Sprintf("%s: %s here, %s on %d of %d switches.", keyLabel(k), mine[k], best, bn, len(names))})
		}
	}
	if twin == "" {
		return
	}
	for _, k := range keys {
		tv, ok := sigs[twin][k]
		if !ok {
			tv = absent(k)
		}
		if flagged[k] || tv == mine[k] {
			continue
		}
		add(PMonFinding{Severity: "info", Kind: PMonTwin, Type: keyType(k), Counter: keyCounter(k),
			Text: fmt.Sprintf("%s: %s here, %s on twin %s (fabric %s).", keyLabel(k), mine[k], tv, twin, twinFabric)})
	}
}

func absent(k string) string {
	if strings.HasSuffix(k, "|policy") {
		return "none"
	}
	return "off"
}

func uniqSorted(l []string) []string {
	var out []string
	for i, s := range l {
		if i == 0 || s != l[i-1] {
			out = append(out, s)
		}
	}
	return out
}

func keyType(k string) string {
	t, _, ok := strings.Cut(k, "|")
	if !ok {
		return ""
	}
	return t
}

func keyCounter(k string) string {
	_, c, ok := strings.Cut(k, "|")
	if !ok || c == "policy" || c == "slowport" {
		return ""
	}
	return c
}

func keyLabel(k string) string {
	t, c, ok := strings.Cut(k, "|")
	if !ok {
		return "Port monitor"
	}
	switch c {
	case "policy":
		return "Active " + t + " policy"
	case "slowport":
		return "Slowport-monitor on " + t + " ports"
	}
	return capFirst(t) + " " + c
}
