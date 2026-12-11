package mds

import (
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/config"
)

// The reference port-monitor policies the audit compares against
// (docs/port-monitor.md). Values are Cisco's sample policies "EdgePorts"
// and "CorePorts" from the MDS monitoring quick start guide (written for
// NX-OS 8.4(2), last updated 2021-01-11):
// https://www.cisco.com/c/en/us/td/docs/dcn/whitepapers/qsg-monitoring-alerting-cisco-san-100.html
// The guide also recommends slowport-monitor at 1 ms on core and edge ports
// and no portguard action until the thresholds have soaked for a few weeks.
// collector.port_monitor.reference replaces single values.

// PMonRefSource names where the built-in reference comes from.
const PMonRefSource = "Cisco quick start guide, monitoring and alerting on Cisco SAN (NX-OS 8.4(2)): sample EdgePorts and CorePorts policies"

// PMonRefURL is the guide.
const PMonRefURL = "https://www.cisco.com/c/en/us/td/docs/dcn/whitepapers/qsg-monitoring-alerting-cisco-san-100.html"

// DefaultSlowportMs is the slowport-monitor admin delay Cisco recommends on core and edge ports.
const DefaultSlowportMs = 1

// PMonRefValue is one counter of a reference policy.
type PMonRefValue struct {
	Poll         int    `json:"poll"`
	Mode         string `json:"mode"`
	Rising       int64  `json:"rising"`
	RisingEvent  int    `json:"rising_event"`
	Falling      int64  `json:"falling"`
	FallingEvent int    `json:"falling_event"`
	Off          bool   `json:"off"` // not monitored in the reference
}

// pmonRefRow: counter, then edge and core values (poll, mode, rising/event, falling/event).
type pmonRefRow struct {
	counter    string
	edge, core PMonRefValue
}

func rv(poll int, mode string, rising int64, rev int, falling int64, fev int) PMonRefValue {
	return PMonRefValue{Poll: poll, Mode: mode, Rising: rising, RisingEvent: rev, Falling: falling, FallingEvent: fev}
}

var off = PMonRefValue{Off: true}

// pmonReference is the one table of reference values (Cisco's sample policies, see above).
var pmonReference = []pmonRefRow{
	{"link-loss", rv(60, "delta", 5, 4, 0, 4), rv(60, "delta", 5, 4, 0, 4)},
	{"sync-loss", rv(60, "delta", 5, 4, 0, 4), rv(60, "delta", 5, 4, 0, 4)},
	{"signal-loss", rv(60, "delta", 5, 4, 0, 4), rv(60, "delta", 5, 4, 0, 4)},
	{"invalid-words", rv(60, "delta", 1, 4, 0, 4), rv(60, "delta", 1, 4, 0, 4)},
	{"invalid-crc", rv(60, "delta", 5, 4, 0, 4), rv(60, "delta", 5, 4, 0, 4)},
	{"tx-discards", rv(60, "delta", 50, 3, 10, 3), rv(60, "delta", 100, 3, 10, 3)},
	{"lr-rx", rv(60, "delta", 5, 2, 1, 2), rv(60, "delta", 5, 2, 1, 2)},
	{"lr-tx", rv(60, "delta", 5, 2, 1, 2), rv(60, "delta", 5, 2, 1, 2)},
	{"timeout-discards", rv(60, "delta", 50, 3, 10, 3), rv(60, "delta", 100, 3, 10, 3)},
	{"credit-loss-reco", rv(60, "delta", 4, 2, 0, 2), rv(60, "delta", 1, 2, 0, 2)},
	{"tx-credit-not-available", rv(1, "delta", 10, 4, 0, 4), rv(1, "delta", 10, 4, 0, 4)},
	{"tx-datarate", rv(10, "delta", 80, 4, 79, 4), rv(10, "delta", 80, 4, 79, 4)},
	{"err-pkt-from-port", off, rv(60, "delta", 50, 3, 0, 3)},
	{"err-pkt-to-xbar", off, rv(60, "delta", 50, 3, 0, 3)},
	{"err-pkt-from-xbar", off, rv(60, "delta", 50, 3, 0, 3)},
	{"tx-slowport-oper-delay", rv(1, "absolute", 50, 4, 0, 4), rv(1, "absolute", 80, 4, 0, 4)},
	{"txwait", rv(1, "delta", 20, 4, 0, 4), rv(1, "delta", 20, 4, 0, 4)},
	{"state-change", off, off},
	{"rx-datarate", off, off},
}

// PMonDefaultCounters are the counters a new policy (and the switch's
// built-in "default" policy) monitors without a "monitor counter" line, per
// the NX-OS 9.x command reference (port-monitor name). Others (err-pkt-*,
// the datarate-burst and SFP counters, input-errors) need "monitor counter"
// or a counter line.
var PMonDefaultCounters = map[string]bool{
	"link-loss": true, "sync-loss": true, "signal-loss": true, "invalid-words": true, "invalid-crc": true,
	"state-change": true, "tx-discards": true, "lr-rx": true, "lr-tx": true, "timeout-discards": true,
	"credit-loss-reco": true, "tx-credit-not-available": true, "rx-datarate": true, "tx-datarate": true,
	"tx-slowport-oper-delay": true, "txwait": true,
}

// pmonSlowDrain are the counters that catch slow drain and congestion:
// a gap on one of them is a warning, on others a note.
var pmonSlowDrain = map[string]bool{
	"credit-loss-reco": true, "tx-credit-not-available": true, "txwait": true, "tx-slowport-oper-delay": true,
	"timeout-discards": true, "tx-discards": true, "lr-rx": true, "lr-tx": true,
}

// pmonUnit says how a counter's threshold reads, for the looser/stricter
// math: "count" (events per poll interval: compared as a rate per second),
// "percent" (share of the poll interval or of the link speed) and "ms".
func pmonUnit(counter string) string {
	switch counter {
	case "tx-credit-not-available", "txwait", "tx-datarate", "rx-datarate":
		return "percent"
	case "tx-slowport-oper-delay":
		return "ms"
	}
	return "count"
}

// PMonReference is the reference in use: the built-in table with the
// configured values on top. ref[type][counter], type edge or core.
type PMonReference struct {
	Ref        map[string]map[string]PMonRefValue `json:"ref"`
	SlowportMs int                                `json:"slowport_ms"`
	Overrides  int                                `json:"overrides"` // configured entries applied
	Source     string                             `json:"source"`
}

// NewPMonReference builds the reference from the built-in table and the config.
func NewPMonReference(c config.PortMonitor) *PMonReference {
	r := &PMonReference{Ref: map[string]map[string]PMonRefValue{"edge": {}, "core": {}}, SlowportMs: DefaultSlowportMs, Source: PMonRefSource}
	for _, row := range pmonReference {
		r.Ref["edge"][row.counter] = row.edge
		r.Ref["core"][row.counter] = row.core
	}
	if c.SlowportMs > 0 {
		r.SlowportMs = c.SlowportMs
	}
	for _, o := range c.Reference {
		t := strings.ToLower(strings.TrimSpace(o.Type))
		if t != "edge" && t != "core" || o.Counter == "" {
			continue
		}
		v := PMonRefValue{Off: o.Off}
		if !o.Off {
			v = rv(o.Poll, strings.ToLower(o.Mode), o.Rising, o.Event, o.Falling, o.Event)
			if v.Poll <= 0 {
				v.Poll = 60
			}
			if v.Mode != "absolute" {
				v.Mode = "delta"
			}
		}
		r.Ref[t][strings.ToLower(strings.TrimSpace(o.Counter))] = v
		r.Overrides++
	}
	return r
}

// Counters lists the reference's counters for a port type, in the table's order (extra configured ones last, sorted).
func (r *PMonReference) Counters(ptype string) []string {
	var out []string
	seen := map[string]bool{}
	for _, row := range pmonReference {
		if _, ok := r.Ref[ptype][row.counter]; ok {
			out = append(out, row.counter)
			seen[row.counter] = true
		}
	}
	var extra []string
	for c := range r.Ref[ptype] {
		if !seen[c] {
			extra = append(extra, c)
		}
	}
	sort.Strings(extra)
	return append(out, extra...)
}
