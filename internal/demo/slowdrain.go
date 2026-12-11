package demo

import (
	"math"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/mds"
)

// Slow-drain protection coverage in the demo (docs/slow-drain-protection.md):
// switches with and without DIRL, FPIN and portguard in their config, on
// releases with (9.3(2)) and without (8.4(2c), mds-*-05/06) DIRL, and a few
// host ports that stalled again and again over the last 30 days.

// slowDrainLevel is each switch position's protection (both fabrics alike,
// so the fabric twins stay twins): 01 DIRL and FPIN, 02 FPIN only, 03 and
// 05 the sample's portguard flap, 04 and 06 nothing.
var slowDrainLevel = map[string]string{"01": "dirl+fpin", "02": "fpin", "03": "flap", "04": "none", "05": "flap", "06": "none"}

// sampleProtect applies the switch's protection to its sample config.
func sampleProtect(sw, text string) string {
	pos := sw[max(0, len(sw)-2):]
	lvl, ok := slowDrainLevel[pos]
	if !ok {
		return text
	}
	return mds.SampleProtect(text, lvl, pos == "01" || pos == "02")
}

// slowDrainOffenders: per "switch/port", the slow-drain 15-minute windows
// on each of the last 30 days (index 0 = today) and credit losses per day.
// The live incident's slow-drain ports, one quiet host port per switch and
// a few UCS uplink port-channels.
func (e *Estate) slowDrainOffenders() map[string][2][30]float64 {
	out := map[string][2][30]float64{}
	add := func(p PortInfo, every, peak float64, loss bool) {
		var h [2][30]float64
		k := p.Switch + "/" + p.Port
		for d := 0; d < 30; d++ {
			ds := k + "/" + string(rune('a'+d))
			if frac(ds) < every {
				h[0][d] = math.Round(1 + peak*frac(ds+"n"))
				if loss && frac(ds+"l") < 0.3 {
					h[1][d] = 1
				}
			}
		}
		out[k] = h
	}
	picked := map[string]bool{}
	var cand []PortInfo
	for _, p := range e.Ports {
		switch {
		case p.TxWait >= 0.1 && p.Util < 0.7:
			add(p, 0.5, 6, true) // today's incident has a past
			picked[p.Switch] = true
		case p.HostPort && !p.Down && p.Util < 0.5 && p.TxWait == 0 && p.CreditLoss == 0 && p.RxWait == 0 && !strings.HasPrefix(p.Port, "port-channel"):
			cand = append(cand, p)
		}
	}
	sort.Slice(cand, func(i, j int) bool {
		return frac(cand[i].Switch+cand[i].Port+"sd") < frac(cand[j].Switch+cand[j].Port+"sd")
	})
	n := 0
	for _, p := range cand {
		if picked[p.Switch] || n >= 9 {
			continue
		}
		picked[p.Switch] = true
		n++
		add(p, 0.25+0.3*frac(p.Switch+"every"), 10, n%3 == 0)
	}
	// Behind a UCS uplink (the site's usual case): a slow vHBA stalls the FI's
	// F port-channel, shared by every host of the domain. On mds-a-02 (FPIN
	// only, which these hosts do not act on).
	for _, fi := range e.FIs {
		if fi.mdsPC >= 0 && fi.mdsPC < len(e.Ports) && fi.Switch == "mds-a-02" && !picked["fi"] {
			picked["fi"] = true
			add(e.Ports[fi.mdsPC], 0.4, 8, false)
		}
	}
	// A slow array port on the switches with no action (04, 06) or a release
	// with no DIRL (05, 06: NX-OS 8.4(2c)), fabric A.
	for _, sw := range []string{"mds-a-04", "mds-a-05", "mds-a-06"} {
		for _, p := range e.Ports {
			if p.Switch == sw && strings.HasPrefix(p.Port, "fc9/") && !p.Down && p.Util < 0.5 && p.TxWait == 0 && p.RxWait == 0 && !picked[sw] {
				picked[sw] = true
				add(p, 0.3, 5, sw == "mds-a-06")
			}
		}
	}
	return out
}

// slowDrainHistory answers the coverage page's two 30-day reads: per day,
// slow-drain windows (count_over_time ... [1d:15m]) and credit losses
// (sum_over_time ... [1d:15m]). ok is false for every other query.
func (m *Metrics) slowDrainHistory(name, q string, start, end float64, step time.Duration) ([]metrics.Series, bool) {
	if !strings.Contains(q, "[1d:15m]") {
		return nil, false
	}
	which := -1
	switch {
	case name == "sanset_mds_port_txwait_total" && strings.Contains(q, "count_over_time("):
		which = 0
	case name == "sanset_mds_port_credit_loss_total" && strings.Contains(q, "sum_over_time("):
		which = 1
	default:
		return nil, false
	}
	now := m.now()
	fabric := map[string]string{}
	for _, p := range m.E.Ports {
		fabric[p.Switch] = p.Fabric
	}
	out := []metrics.Series{}
	for k, h := range m.E.slowDrainOffenders() {
		sw, port, _ := strings.Cut(k, "/")
		s := metrics.Series{Labels: map[string]string{"instance": sw, "port": port, "fabric": fabric[sw]}}
		for t := start; t <= end+0.5; t += step.Seconds() {
			d := int((now - t) / 86400)
			if d < 0 || d >= 30 || h[which][d] == 0 {
				continue
			}
			s.Points = append(s.Points, [2]float64{t, h[which][d]})
		}
		if len(s.Points) > 0 {
			out = append(out, s)
		}
	}
	return out, true
}
