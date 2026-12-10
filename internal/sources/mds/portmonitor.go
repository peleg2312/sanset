package mds

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Port-monitor policy parsing (docs/port-monitor.md). Reads the port-monitor
// part of a cleaned running config (the daily backup, no switch call):
//
//	port-monitor name <policy>
//	  logical-type {edge|core|all}                       (8.1(1)+)
//	  port-type {access-port|trunks|all}                 (before 8.1(1))
//	  counter <name> poll-interval <s> {delta|absolute} rising-threshold <n> event <e> falling-threshold <n> event <e>
//	      [warning-threshold <n>] [alerts syslog rmon obfl] [portguard errordisable|flap|cong-isolate|cong-isolate-recover|dirl|fpin]
//	      [datarate <pct>] [percentage <pct>]             (alerts and warning-threshold: 8.5(1)+)
//	  counter txwait warning-signal-threshold <n> alarm-signal-threshold <n> portguard congestion-signals  (FPIN, 8.5(1)+)
//	  monitor counter <name> | no monitor counter <name>
//	port-monitor activate [<policy>] | no port-monitor activate <policy>
//	[no] port-monitor enable | port-monitor check-interval <s>
//	port-monitor {fpin|dirl|cong-isolation-recover} ...   (8.5(1)+)
//	system timeout {congestion-drop|no-credit-drop|slowport-monitor} <ms|default> {logical-type core|edge | mode E|F}
//	feature fpm | fpm ... | feature congestion-isolation | congestion-isolation ...
//	interface ... / switchport logical-type {auto|core|edge}
//
// Lines inside these sections that are not understood are kept in Unknown.

// PMonCounter is one counter of a policy.
type PMonCounter struct {
	Name         string   `json:"name"`
	Monitored    bool     `json:"monitored"`
	Explicit     bool     `json:"explicit"` // a counter line sets its values (else the switch's defaults apply)
	Poll         int      `json:"poll"`
	Mode         string   `json:"mode"` // delta | absolute
	Rising       int64    `json:"rising"`
	RisingEvent  int      `json:"rising_event"`
	Falling      int64    `json:"falling"`
	FallingEvent int      `json:"falling_event"`
	Warning      int64    `json:"warning"` // -1: none
	Datarate     int      `json:"datarate,omitempty"`
	Percentage   int      `json:"percentage,omitempty"`
	Alerts       []string `json:"alerts"` // nil: no alerts keyword (release default)
	Portguard    string   `json:"portguard,omitempty"`
	WarnSignal   int64    `json:"warn_signal,omitempty"`
	AlarmSignal  int64    `json:"alarm_signal,omitempty"`
	Line         string   `json:"line,omitempty"`
	Unknown      []string `json:"unknown,omitempty"` // tokens not understood
}

// PMonPolicy is one port-monitor policy.
type PMonPolicy struct {
	Name     string         `json:"name"`
	Type     string         `json:"type"`      // edge | core | all
	TypeLine string         `json:"type_line"` // as written ("port-type access-port")
	Builtin  bool           `json:"builtin"`   // the switch's own "default" policy (values not in running-config)
	Counters []*PMonCounter `json:"counters"`
	Unknown  []string       `json:"unknown,omitempty"`
}

// Counter returns the named counter, nil if the policy does not name it.
func (p *PMonPolicy) Counter(name string) *PMonCounter {
	for _, c := range p.Counters {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func (p *PMonPolicy) counter(name string) *PMonCounter {
	if c := p.Counter(name); c != nil {
		return c
	}
	c := &PMonCounter{Name: name, Warning: -1}
	p.Counters = append(p.Counters, c)
	return c
}

// PMonConfig is everything port-monitor related in one switch's config.
type PMonConfig struct {
	Release       string            `json:"release"` // "9.4(1)", from the version line
	Major         int               `json:"-"`
	Minor         int               `json:"-"`
	Enabled       bool              `json:"enabled"`        // port-monitor enable (the default)
	CheckInterval int               `json:"check_interval"` // 0: not set
	Policies      []*PMonPolicy     `json:"policies"`
	Activated     []string          `json:"activated"`   // "port-monitor activate" names, in order ("default" for a bare activate)
	Deactivated   []string          `json:"deactivated"` // "no port-monitor activate"
	Slowport      map[string]int    `json:"slowport"`    // edge|core -> ms
	CongDrop      map[string]int    `json:"cong_drop"`   // edge|core -> ms
	NoCreditDrop  map[string]int    `json:"no_credit_drop"`
	NPIV          bool              `json:"npiv"`           // feature npiv: NPV switches (UCS FIs) log in here, on core ports
	PortChannels  int               `json:"port_channels"`  // interface port-channel blocks
	FPM           []string          `json:"fpm"`            // FPIN, DIRL, congestion isolation lines
	TypeOverrides map[string]string `json:"type_overrides"` // interface -> switchport logical-type
	Unknown       []string          `json:"unknown"`
}

var (
	versionRe = regexp.MustCompile(`^version (\d+)\.(\d+)\(([^)]*)\)`)
	timeoutRe = regexp.MustCompile(`^system timeout (fcoe )?(congestion-drop|no-credit-drop|slowport-monitor)\s+(\S+)\s+(logical-type|mode)\s+(\S+)`)
)

// AtLeast reports whether the release is at least major.minor (unknown release: true).
func (c *PMonConfig) AtLeast(major, minor int) bool {
	if c.Major == 0 {
		return true
	}
	return c.Major > major || c.Major == major && c.Minor >= minor
}

// ParsePortMonitor reads the port-monitor part of a running config.
func ParsePortMonitor(text string) *PMonConfig {
	c := &PMonConfig{Enabled: true, Policies: []*PMonPolicy{}, Activated: []string{}, Deactivated: []string{},
		Slowport: map[string]int{}, CongDrop: map[string]int{}, NoCreditDrop: map[string]int{}, FPM: []string{},
		TypeOverrides: map[string]string{}, Unknown: []string{}}
	var pol *PMonPolicy
	iface, fpm := "", false
	for _, raw := range lines(text) {
		line := strings.TrimRight(raw, " \t\r")
		trim := strings.TrimSpace(line)
		indented := line != "" && (line[0] == ' ' || line[0] == '\t')
		if trim == "" || strings.HasPrefix(trim, "!") {
			continue
		}
		if !indented {
			pol, iface, fpm = nil, "", false
		}
		switch {
		case indented && pol != nil:
			parsePolicyLine(pol, trim)
			continue
		case indented && iface != "":
			f := strings.Fields(trim)
			if len(f) == 3 && f[0] == "switchport" && f[1] == "logical-type" {
				c.TypeOverrides[iface] = f[2]
			}
			continue
		case indented && fpm:
			c.FPM = append(c.FPM, "  "+trim)
			continue
		case indented:
			continue
		}
		f := strings.Fields(trim)
		switch {
		case versionRe.MatchString(trim):
			m := versionRe.FindStringSubmatch(trim)
			c.Major, _ = strconv.Atoi(m[1])
			c.Minor, _ = strconv.Atoi(m[2])
			c.Release = m[1] + "." + m[2] + "(" + m[3] + ")"
		case f[0] == "interface" && len(f) >= 2:
			iface = strings.Join(f[1:], " ")
			if strings.HasPrefix(strings.ToLower(f[1]), "port-channel") {
				c.PortChannels++
			}
		case trim == "feature npiv":
			c.NPIV = true
		case f[0] == "port-monitor":
			pol = c.parseTop(f, trim)
		case len(f) >= 3 && f[0] == "no" && f[1] == "port-monitor":
			switch {
			case len(f) == 3 && f[2] == "enable":
				c.Enabled = false
			case f[2] == "activate":
				n := "default"
				if len(f) > 3 {
					n = f[3]
				}
				c.Deactivated = append(c.Deactivated, n)
			default:
				c.Unknown = append(c.Unknown, trim)
			}
		case strings.HasPrefix(trim, "system timeout "):
			c.parseTimeout(trim)
		case trim == "feature fpm" || trim == "feature congestion-isolation" || f[0] == "fpm" || f[0] == "congestion-isolation":
			c.FPM = append(c.FPM, trim)
			fpm = f[0] == "fpm" || f[0] == "congestion-isolation"
		}
	}
	return c
}

// parseTop reads one top-level port-monitor line; it returns the policy a
// "port-monitor name" line opens.
func (c *PMonConfig) parseTop(f []string, trim string) *PMonPolicy {
	if len(f) < 2 {
		c.Unknown = append(c.Unknown, trim)
		return nil
	}
	switch f[1] {
	case "name":
		if len(f) < 3 {
			c.Unknown = append(c.Unknown, trim)
			return nil
		}
		for _, p := range c.Policies {
			if p.Name == f[2] {
				return p
			}
		}
		// A new policy: all port types and the default counters until said otherwise.
		p := &PMonPolicy{Name: f[2], Type: "all", Counters: []*PMonCounter{}}
		c.Policies = append(c.Policies, p)
		return p
	case "activate":
		n := "default"
		if len(f) > 2 {
			n = f[2]
		}
		c.Activated = append(c.Activated, n)
	case "enable":
		c.Enabled = true
	case "check-interval":
		if len(f) > 2 {
			c.CheckInterval, _ = strconv.Atoi(f[2])
		}
	case "fpin", "dirl", "cong-isolation-recover":
		c.FPM = append(c.FPM, trim)
	default:
		c.Unknown = append(c.Unknown, trim)
	}
	return nil
}

// parseTimeout reads "system timeout congestion-drop|no-credit-drop|slowport-monitor <ms> logical-type core|edge"
// (8.1(1)+) and the older "... mode E|F" (E = core, F = edge).
func (c *PMonConfig) parseTimeout(trim string) {
	m := timeoutRe.FindStringSubmatch(trim)
	if m == nil {
		if strings.Contains(trim, "congestion-drop") || strings.Contains(trim, "no-credit-drop") || strings.Contains(trim, "slowport-monitor") {
			c.Unknown = append(c.Unknown, trim)
		}
		return
	}
	if m[1] != "" { // FCoE: not FC ports
		return
	}
	t := strings.ToLower(m[5])
	switch t {
	case "e":
		t = "core"
	case "f":
		t = "edge"
	}
	if t != "core" && t != "edge" {
		c.Unknown = append(c.Unknown, trim)
		return
	}
	ms, err := strconv.Atoi(m[3])
	if err != nil {
		if m[3] != "default" {
			c.Unknown = append(c.Unknown, trim)
		}
		return
	}
	switch m[2] {
	case "congestion-drop":
		c.CongDrop[t] = ms
	case "no-credit-drop":
		c.NoCreditDrop[t] = ms
	case "slowport-monitor":
		c.Slowport[t] = ms
	}
}

// pmonType maps a policy's type keyword to edge, core or all.
func pmonType(s string) string {
	switch s {
	case "edge", "access-port":
		return "edge"
	case "core", "trunks":
		return "core"
	case "all":
		return "all"
	}
	return ""
}

// parsePolicyLine reads one line inside a "port-monitor name" block.
func parsePolicyLine(p *PMonPolicy, trim string) {
	f := strings.Fields(trim)
	switch {
	case len(f) == 2 && (f[0] == "logical-type" || f[0] == "port-type") && pmonType(f[1]) != "":
		p.Type, p.TypeLine = pmonType(f[1]), trim
	case len(f) == 3 && f[0] == "monitor" && f[1] == "counter":
		c := p.counter(f[2])
		c.Monitored = true
	case len(f) == 4 && f[0] == "no" && f[1] == "monitor" && f[2] == "counter":
		c := p.counter(f[3])
		c.Monitored = false
		c.Explicit = true
	case len(f) >= 2 && f[0] == "counter":
		c := p.counter(f[1])
		c.Monitored, c.Explicit, c.Line = true, true, trim
		parseCounterTokens(c, f[2:])
	case f[0] == "description":
	default:
		p.Unknown = append(p.Unknown, trim)
	}
}

// parseCounterTokens reads the keywords of a counter line, in any order.
func parseCounterTokens(c *PMonCounter, f []string) {
	num := func(i int) (int64, bool) {
		if i >= len(f) {
			return 0, false
		}
		n, err := strconv.ParseInt(f[i], 10, 64)
		return n, err == nil
	}
	last := "" // the threshold the next "event" belongs to
	for i := 0; i < len(f); i++ {
		switch f[i] {
		case "poll-interval":
			if n, ok := num(i + 1); ok {
				c.Poll = int(n)
				i++
			}
		case "delta", "absolute":
			c.Mode = f[i]
		case "rising-threshold", "falling-threshold", "warning-threshold", "datarate", "percentage",
			"warning-signal-threshold", "alarm-signal-threshold":
			n, ok := num(i + 1)
			if !ok {
				c.Unknown = append(c.Unknown, f[i])
				continue
			}
			i++
			switch f[i-1] {
			case "rising-threshold":
				c.Rising, last = n, "rising"
			case "falling-threshold":
				c.Falling, last = n, "falling"
			case "warning-threshold":
				c.Warning = n
			case "datarate":
				c.Datarate = int(n)
			case "percentage":
				c.Percentage = int(n)
			case "warning-signal-threshold":
				c.WarnSignal = n
			case "alarm-signal-threshold":
				c.AlarmSignal = n
			}
		case "event":
			if n, ok := num(i + 1); ok {
				i++
				switch last {
				case "rising":
					c.RisingEvent = int(n)
				case "falling":
					c.FallingEvent = int(n)
				default: // 8.5(1)+ may give one event for the counter
					c.RisingEvent, c.FallingEvent = int(n), int(n)
				}
			}
		case "alerts":
			c.Alerts = []string{}
			for i+1 < len(f) && (f[i+1] == "syslog" || f[i+1] == "rmon" || f[i+1] == "obfl" || f[i+1] == "none") {
				i++
				c.Alerts = append(c.Alerts, f[i])
			}
		case "portguard":
			if i+1 < len(f) {
				i++
				c.Portguard = f[i]
			}
		default:
			c.Unknown = append(c.Unknown, f[i])
		}
	}
	if c.FallingEvent == 0 && c.RisingEvent != 0 && last == "falling" {
		c.FallingEvent = c.RisingEvent
	}
}

// Policy returns the named policy; "default" (when not defined in the
// config) is the switch's built-in one, whose values running-config does not show.
func (c *PMonConfig) Policy(name string) *PMonPolicy {
	for _, p := range c.Policies {
		if p.Name == name {
			return p
		}
	}
	if name == "default" {
		return &PMonPolicy{Name: "default", Type: "all", Builtin: true, Counters: []*PMonCounter{}}
	}
	return nil
}

// Active returns the policy in force for a port type (edge or core), nil
// when none is. A policy for the exact type wins over one for all types;
// the switch's built-in default policy comes last.
func (c *PMonConfig) Active(ptype string) *PMonPolicy {
	if !c.Enabled {
		return nil
	}
	names := append([]string{}, c.Activated...)
	deact := map[string]bool{}
	for _, n := range c.Deactivated {
		deact[n] = true
	}
	// The built-in default policy (all types) stays active unless deactivated
	// ("no port-monitor activate default" shows in the config): it covers a
	// type no activated policy covers.
	if !deact["default"] {
		names = append(names, "default")
	}
	var all *PMonPolicy
	for _, n := range names {
		if deact[n] {
			continue
		}
		p := c.Policy(n)
		if p == nil {
			continue
		}
		switch p.Type {
		case ptype:
			return p
		case "all":
			if all == nil {
				all = p
			}
		}
	}
	return all
}

// Effective is a counter as the active policy runs it: explicit values, or
// "default values" (Explicit false) when the policy does not name it but
// monitors it by default. nil: not monitored.
func (p *PMonPolicy) Effective(name string) *PMonCounter {
	if c := p.Counter(name); c != nil {
		if !c.Monitored {
			return nil
		}
		return c
	}
	if PMonDefaultCounters[name] {
		return &PMonCounter{Name: name, Monitored: true, Warning: -1}
	}
	return nil
}

// Sig is a short text of a counter's settings, for compares ("off" when not monitored).
func (c *PMonCounter) Sig() string {
	if c == nil {
		return "off"
	}
	if !c.Explicit {
		return "default values"
	}
	s := fmt.Sprintf("poll %ds %s rising %d/ev%d falling %d/ev%d", c.Poll, c.Mode, c.Rising, c.RisingEvent, c.Falling, c.FallingEvent)
	if c.Warning >= 0 {
		s += fmt.Sprintf(" warning %d", c.Warning)
	}
	if c.Datarate > 0 {
		s += fmt.Sprintf(" datarate %d", c.Datarate)
	}
	if c.Portguard != "" {
		s += " portguard " + c.Portguard
	}
	return s
}
