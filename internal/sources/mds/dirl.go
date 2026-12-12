package mds

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/advisory"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/probe"
)

// DIRL (Dynamic Ingress Rate Limiting, NX-OS 8.5(1)+): which ports the
// switch is rate-limiting now (docs/mds.md, "DIRL state"; diagnosis cause
// fab-dirl-active). Behind a UCS FI in NPV mode every host-side port is the
// FI's F port-channel, so a limited port slows every server on that FI.
//
// The command rides in the 5-minute joined counter call (no new call; a
// slow switch in one-command-per-call mode makes it one more call), and only
// on a switch that can and does run DIRL:
//   - its release (show version, hourly inventory) is 8.5(1) or later;
//   - its newest running-config copy (daily, docs/config-backup.md) has
//     feature fpm and an active edge port-monitor policy with portguard DIRL.
//
// A release that refuses it is asked again a day later. The answer lists
// only the ports with a rate limit (Cisco NX-API reference, fpm):
//
//	{"TABLE_interface_ingress_rate": {"ROW_interface_ingress_rate": [
//	  {"interface": "fc1/1", "ingress_rate_perc": "40.0000", "ingress_type": "dynamic",
//	   "prev_action": "reduction", "time": "Thu Feb 25 07:40:12 2021\n"}]},
//	 "dirl_configuration": {"recovery_rate_perc": "5", "reduction_rate_perc": "50"}}
//
// and printed:
//
//	Interface   Ingress-rate(%)  Rate-limit-type  Previous action  Last update time
//	fc1/1       40.0000          dynamic          reduction        Thu Feb 25 07:40:12 2021
const cmdDIRL = "show fpm ingress-rate-limit status"

// DIRLCommand is the command, for sansim and tests.
const DIRLCommand = cmdDIRL

// nxosDIRL: the first release with DIRL.
const nxosDIRL = "8.5(1)"

// DIRLPort is one rate-limited port.
type DIRLPort struct {
	Port string
	Pct  float64 // ingress rate allowed, % of the port's rate (100 = not limited)
	Type string  // dynamic | static
}

var reDIRLText = regexp.MustCompile(`(?i)^\s*((?:fc|vfc|port-channel|san-port-channel)\s*\d+(?:/\d+)*)\s+(\d+(?:\.\d+)?)\s*%?(?:\s+(\S+))?`)

// ParseDIRL reads the JSON or printed answer. ok false: neither layout
// (no row, and no sign of the DIRL table either).
func ParseDIRL(body any) (ports []DIRLPort, ok bool) {
	if txt, isText := body.(string); isText {
		for _, ln := range strings.Split(strings.ReplaceAll(txt, "\r", ""), "\n") {
			m := reDIRLText.FindStringSubmatch(ln)
			if m == nil {
				continue
			}
			v, err := strconv.ParseFloat(m[2], 64)
			if err != nil {
				continue
			}
			ports = append(ports, DIRLPort{Port: NormIface(m[1]), Pct: v, Type: strings.ToLower(m[3])})
		}
		low := strings.ToLower(txt)
		return sortDIRL(ports), len(ports) > 0 || strings.Contains(low, "ingress-rate") || strings.Contains(low, "dirl") || strings.TrimSpace(txt) == ""
	}
	if body == nil {
		return nil, true // an empty body: no port limited
	}
	seen := false
	walk(body, nil, func(o, _ map[string]any) {
		var pk string
		for k := range o {
			if sk := squash(k); strings.Contains(sk, "ingressrate") || strings.Contains(sk, "dirl") {
				seen = true
				if strings.Contains(sk, "perc") || strings.Contains(sk, "pct") {
					pk = k
				}
			}
		}
		name := str(first(o, nil, "interface", "intf", "if_name", "port"))
		if pk == "" || name == "" {
			return
		}
		v, ok := num(o[pk])
		if !ok || !finite(v) || v < 0 {
			return
		}
		ports = append(ports, DIRLPort{Port: NormIface(name), Pct: v, Type: strings.ToLower(str(o["ingress_type"]))})
	})
	if m, isMap := body.(map[string]any); isMap && len(m) == 0 {
		seen = true
	}
	return sortDIRL(ports), seen || len(ports) > 0
}

func sortDIRL(p []DIRLPort) []DIRLPort {
	sort.Slice(p, func(i, j int) bool { return p[i].Port < p[j].Port })
	return p
}

// DIRLConfigured: the running config turns DIRL on for edge ports
// (feature fpm and portguard DIRL in the active edge port-monitor policy).
func DIRLConfigured(text string) bool {
	c := ParsePortMonitor(text)
	fpm := false
	for _, l := range c.FPM {
		if strings.TrimSpace(l) == "feature fpm" {
			fpm = true
		}
	}
	if !fpm {
		return false
	}
	p := c.Active("edge")
	if p == nil {
		return false
	}
	for _, k := range p.Counters {
		if k.Monitored && strings.EqualFold(k.Portguard, "dirl") {
			return true
		}
	}
	return false
}

// dirlState is the collector's DIRL read.
type dirlState struct {
	cfgKnown bool      // the config copy was looked at
	cfg      bool      // it turns DIRL on
	off      time.Time // the release refused the command (asked again a day later)
	at       time.Time // the last read
	ports    []DIRLPort
	why      string // why it is not asked (probe)
}

// dirlWanted: ask the DIRL state in this cycle.
func (col *Collector) dirlWanted(now time.Time) bool {
	d := &col.dirl
	if !d.cfgKnown && col.Dir != "" {
		if c := LatestConfig(col.Dir, col.c.src.Name); c != nil {
			d.cfg, d.cfgKnown = DIRLConfigured(c.Text), true
		}
	}
	switch {
	case col.inv == nil || col.inv.Version == "":
		d.why = "release not known yet"
	case advisory.Compare(col.inv.Version, nxosDIRL) < 0:
		d.why = "NX-OS " + col.inv.Version + " has no DIRL (8.5(1)+)"
	case !d.cfgKnown:
		d.why = "no running-config copy read: DIRL configuration not known"
	case !d.cfg:
		d.why = "DIRL not configured (no portguard DIRL in the active edge policy)"
	case now.Sub(d.off) < 24*time.Hour:
		d.why = "refused by this release (asked again a day later)"
	default:
		d.why = ""
		return true
	}
	return false
}

// dirlAnswer takes the DIRL output of the joined call. The command is never
// a failed cycle: a refusal waits a day, anything else is a side note.
func (col *Collector) dirlAnswer(ctx context.Context, o Output, now time.Time) (side string) {
	d := &col.dirl
	body, err := o.Body, o.Err
	if errors.Is(err, errNoJSON) { // no JSON on this release: its printed form
		if t, terr := col.c.ShowText(ctx, cmdDIRL); terr == nil && len(t) == 1 && t[0].Err == nil {
			body, err = t[0].Body, nil
		}
	}
	if err != nil {
		if refusedCmd(ctx, err) || errors.Is(err, errNoJSON) {
			d.off = now
			slog.Info("DIRL status refused, asked again in a day", "switch", col.c.src.Name, "err", err)
			return ""
		}
		return "DIRL status: " + Why(err)
	}
	ports, ok := ParseDIRL(body)
	if !ok {
		return fmt.Sprintf("DIRL status: no row read (keys seen: %s)", strings.Join(KeysSeen(10, body), ", "))
	}
	d.ports, d.at = ports, now
	return ""
}

// dirlSamples: the rate-limited ports (under 100 %) and the count, while
// the last read is from this cycle or the one before.
func (col *Collector) dirlSamples(now time.Time) []metrics.Sample {
	d := &col.dirl
	if d.at.IsZero() || now.Sub(d.at) > 11*time.Minute {
		return nil
	}
	src := col.c.src
	n := 0
	var out []metrics.Sample
	for _, p := range d.ports {
		if p.Pct >= 100 {
			continue
		}
		n++
		out = append(out, metrics.NewSample("sanset_mds_port_dirl_rate_percent", p.Pct, now,
			metrics.L("instance", src.Name), metrics.L("fabric", src.MDS.Fabric), metrics.L("port", p.Port)))
	}
	return append(out, metrics.NewSample("sanset_mds_dirl_limited_ports", float64(n), now,
		metrics.L("instance", src.Name), metrics.L("fabric", src.MDS.Fabric)))
}

// probeDIRL: the probe's DIRL line.
func (col *Collector) probeDIRL(rec *probe.Recorder) {
	d := &col.dirl
	switch {
	case !d.at.IsZero():
		var ps []string
		for _, p := range d.ports {
			ps = append(ps, fmt.Sprintf("%s %.0f%%", p.Port, p.Pct))
		}
		rec.R.Note("dirl", fmt.Sprintf("read (%s, in the counter call): %d ports listed %s", cmdDIRL, len(d.ports), strings.Join(ps, ", ")))
	case d.why != "":
		rec.R.Note("dirl", "not asked: "+d.why)
	default:
		rec.R.Note("dirl", "not read")
	}
}
