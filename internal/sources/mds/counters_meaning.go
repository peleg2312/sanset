package mds

// What the MDS numbers mean (units, line rate, which keys are counters).
//
// Vendor facts this file relies on:
//   - "show interface" JSON gives oper_speed as a string with its unit
//     ("8 Gbps"); a down port and a port-channel row may carry no speed at
//     all. Rates come as rx_rate_bytes_ps / rx_rate_bits_ps (bits = bytes*8).
//     https://developer.cisco.com/docs/mds-9000-nx-api-reference/interface
//   - A Fibre Channel link named "N Gbps" carries N*100 MB/s per direction,
//     not N/8 GB/s: 8GFC 800 MB/s, 16GFC 1600, 32GFC 3200, 64GFC 6400
//     (8b/10b, 64b/66b and 256b/257b line coding). Measured against N/8 GB/s
//     a saturated port reads 80%, so a 90% "bad" level could never fire.
//     https://en.wikipedia.org/wiki/Fibre_Channel (variants table)
//   - TxWait and RxWait count 2.5 µs intervals at zero credits; the CLI
//     also prints them as a percentage over the last 1s/1m/1h/72h
//     ("Percentage Tx credits not available for last 1s/1m/1h/72h").
//     https://www.cisco.com/c/en/us/td/docs/dcn/whitepapers/identifying-san-congestion-victims-with-cisco-mds-rxwait-counter.html
//     https://www.cisco.com/c/en/us/support/docs/storage-networking/mds-9000-series-multilayer-switches/212530-tech-notw-on-priority-transmit-b2b-credi.html
//     Those percentage and window fields must never be summed into the
//     tick counter: a gauge that goes down reads as a counter reset, and the
//     next increase() counts the whole counter again.

import (
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// fcPayloadBytesPerGbps is what one "Gbps" of FC speed carries per second
// and direction (1GFC = 100 MB/s).
const fcPayloadBytesPerGbps = 100e6

// LineRateBytes is the most data the port can carry per second and
// direction, from its operating speed. 0 = unknown (auto, down, no speed).
// FC and FC port-channels use the FC rule (N Gbps = N*100 MB/s); vfc
// (FCoE over Ethernet) uses bits/8.
func (p Port) LineRateBytes() float64 {
	b := p.SpeedBits()
	if b <= 0 {
		return 0
	}
	if strings.HasPrefix(strings.ToLower(p.Name), "vfc") {
		return b / 8
	}
	return b / 1e9 * fcPayloadBytesPerGbps
}

// utilization is the busier direction's share of the line rate, 0..1.
// ok is false when it cannot be told (no speed, no finite rate).
func utilization(rx, tx float64, hasRx, hasTx bool, p Port) (float64, bool) {
	lr := p.LineRateBytes()
	if lr <= 0 || !hasRx && !hasTx {
		return 0, false
	}
	v := 0.0
	if hasRx && finite(rx) {
		v = max(v, rx)
	}
	if hasTx && finite(tx) {
		v = max(v, tx)
	}
	// Frame headers and rounding can put a full link a little over its
	// nominal rate; a share above 1 is a full link, not a 120% one.
	return math.Min(math.Max(v/lr, 0), 1), true
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// windowField reports whether a counter-detail key names a percentage, an
// average or a time window rather than the cumulative count itself:
// "tx_wait_pct_1s", "rxwait_last_1m", "tx_wait_unavbl_72hr", "txwait_avg",
// "rx_wait_percentage", "txwait_hist", "txwait_threshold".
func windowField(key string) bool {
	k := strings.ToLower(key)
	sk := squash(k)
	if hasAny(sk, "hist", "percent", "pct", "last", "avg", "average", "unavbl", "unavail", "notavail",
		"thresh", "rate", "ratio", "max", "min", "peak", "delta", "interval", "duration", "timestamp") {
		return true
	}
	for _, tok := range strings.FieldsFunc(k, func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9') }) {
		if windowToken(tok) {
			return true
		}
	}
	return false
}

// windowToken: "1s", "1m", "1h", "1hr", "72h", "72hr", "15min", "5sec", "24hrs".
func windowToken(t string) bool {
	i := 0
	for i < len(t) && t[i] >= '0' && t[i] <= '9' {
		i++
	}
	if i == 0 || i == len(t) {
		return false
	}
	switch t[i:] {
	case "s", "sec", "secs", "m", "min", "mins", "h", "hr", "hrs", "hour", "hours", "d", "day", "days":
		return true
	}
	return false
}

// txCreditZeroKey matches the "Transmit B2B credit transitions to zero"
// counter in the spellings releases may use (tx_b2b_credit_transitions_to_zero,
// tx_b2b_credit_to_zero, txbbcredit_trans_zero, ...); receive-side
// transitions are left out.
func txCreditZeroKey(sk string) bool {
	if !strings.Contains(sk, "credit") || !strings.Contains(sk, "zero") {
		return false
	}
	// "from zero" is the older wording of the same counter (CSCug35184,
	// https://www.cisco.com/c/en/us/support/docs/storage-networking/mds-9000-nx-os-san-os-software/226524-understanding-mds-congestion-counters.html).
	if strings.HasPrefix(sk, "rx") || strings.Contains(sk, "receive") {
		return false
	}
	return strings.HasPrefix(sk, "tx") || strings.Contains(sk, "transmit")
}

// fillPortChannelSpeed gives a port-channel that reports no operating speed
// (Cisco's reference shows port-channel rows without one) the sum of its up
// members' speeds, so its utilisation can still be told.
func fillPortChannelSpeed(ifaces map[string]*Iface, pcs []PortChannel) {
	for _, pc := range pcs {
		f := ifaces[pc.Name]
		if f == nil || f.Port.SpeedBits() > 0 {
			continue
		}
		var sum float64
		for _, m := range pc.Members {
			if mf := ifaces[m.Port]; mf != nil && mf.Port.Up() {
				sum += mf.Port.SpeedBits()
			}
		}
		if sum > 0 {
			f.Port.Speed = strconv.FormatFloat(sum/1e9, 'f', -1, 64) + " Gbps"
		}
	}
}

// flatten copies the scalar fields of one interface row, and of the counter
// groups nested in it, into f.Fields. A field read nearer the row's top wins
// over the same key deeper down: "counters detailed" may repeat rx_bytes or
// rx_frames under per-class or unicast/multicast groups, and taking whichever
// group Go's map order visited last made a counter jump between the total
// and a part of it from one cycle to the next (read as a reset, then the
// whole counter counted again). Groups at one depth are visited in key
// order, "total" groups first. A nested row naming another interface (a
// port-channel member) is skipped with everything under it.
func (f *Iface) flatten(o map[string]any, name string) {
	if f.depth == nil {
		f.depth = map[string]int{}
	}
	here := map[string]bool{} // set from this row: the first group at a depth wins
	var rec func(v any, d int)
	rec = func(v any, d int) {
		switch t := v.(type) {
		case []any:
			for _, x := range t {
				rec(x, d)
			}
		case map[string]any:
			if n := str(t["interface"]); n != "" && n != name {
				return
			}
			var groups []string
			for k, x := range t {
				switch x.(type) {
				case map[string]any, []any:
					groups = append(groups, k)
					continue
				}
				if old, ok := f.depth[k]; ok && (old < d || old == d && here[k]) {
					continue
				}
				f.Fields[k], f.depth[k], here[k] = x, d, true
			}
			sort.Slice(groups, func(i, j int) bool {
				ti, tj := strings.Contains(strings.ToLower(groups[i]), "total"), strings.Contains(strings.ToLower(groups[j]), "total")
				if ti != tj {
					return ti
				}
				return groups[i] < groups[j]
			})
			for _, k := range groups {
				rec(t[k], d+1)
			}
		}
	}
	rec(o, 0)
}

// rateFromBits fills a missing bytes-per-second rate from its bits-per-second
// twin (rx_rate_bits_ps = rx_rate_bytes_ps * 8 in "show interface"), so a
// release or row that sends only one of them still has a utilisation.
func rateFromBits(fields map[string]any, vals map[string]float64) {
	for _, d := range []struct{ bits, metric string }{
		{"rx_rate_bits_ps", "sanset_mds_port_rx_bytes_per_second"},
		{"tx_rate_bits_ps", "sanset_mds_port_tx_bytes_per_second"},
	} {
		if _, ok := vals[d.metric]; ok {
			continue
		}
		if v, ok := num(fields[d.bits]); ok && finite(v) && v >= 0 {
			vals[d.metric] = v / 8
		}
	}
}

// restamped is a copy of h whose samples carry t (the values, read_at
// included, stay those of the read).
func (h *Health) restamped(t time.Time) *Health {
	c := *h
	c.At = t
	return &c
}

// FCLineRateBytes is the most an FC link of the given speed ("N Gbps" = N*100
// MB/s) carries per second and direction. The UCS side (FI uplinks) uses it
// too, so both ends of an uplink show the same percent.
func FCLineRateBytes(gbps float64) float64 { return gbps * fcPayloadBytesPerGbps }
