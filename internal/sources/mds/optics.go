package mds

// Optics: "show interface transceiver details" (digital optical monitoring),
// read once an hour in its own NX-API call. The JSON layout is not in Cisco's
// MDS NX-API reference and differs by release and optic (one row per lane on
// QSFPs), so the parser looks for the interface rows and, anywhere beneath
// each, keys that name Rx/Tx power, temperature and their low warning and
// alarm thresholds. Values may be numbers or strings with units ("-2.53 dBm").

import (
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// OpticsCommand is the hourly optics read.
const OpticsCommand = "show interface transceiver details"

// Optic is one port's transceiver reading. NaN = not reported.
type Optic struct {
	RxDBm, TxDBm, TempC float64
	RxWarnLo, RxAlarmLo float64
	TxWarnLo, TxAlarmLo float64
	Keys                []string // which NX-OS keys fed it (probe)
}

var leadingNum = regexp.MustCompile(`^\s*(-?[0-9]+(?:\.[0-9]+)?)`)

// dbm reads -2.53, "-2.53", "-2.53 dBm"; "N/A" and "--" are not numbers.
func dbm(v any) (float64, bool) {
	if f, ok := num(v); ok {
		return f, true
	}
	s, _ := v.(string)
	m := leadingNum.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	f, err := strconv.ParseFloat(m[1], 64)
	return f, err == nil
}

// opticField names what a squashed key holds: "rx", "rxwarnlo", "rxalarmlo",
// "tx", ..., "temp"; "" for anything else (high thresholds, current, voltage).
func opticField(k string) string {
	sk := squash(k)
	var dir string
	switch {
	case hasAny(sk, "rxpwr", "rxpower", "rxoptical"):
		dir = "rx"
	case hasAny(sk, "txpwr", "txpower", "txoptical"):
		dir = "tx"
	case sk == "temperature" || sk == "temp" || sk == "tempc":
		return "temp"
	default:
		return ""
	}
	switch {
	case hasAny(sk, "hi", "high", "flag", "unit"):
		if hasAny(sk, "warnlo", "lowwarn", "warninglo", "alrmlo", "alarmlo", "lowalarm") {
			break
		}
		return ""
	}
	switch {
	case hasAny(sk, "warnlo", "lowwarn", "warninglo", "warninglow"):
		return dir + "warnlo"
	case hasAny(sk, "alrmlo", "alarmlo", "lowalarm", "alarmlow"):
		return dir + "alarmlo"
	case hasAny(sk, "warn", "alrm", "alarm", "thresh"):
		return ""
	}
	return dir
}

func hasAny(s string, subs ...string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

// ParseOptics reads the transceiver output: port -> reading. Ports with no
// optic, or an optic without monitoring, are left out. On a multi-lane optic
// the weakest lane counts.
func ParseOptics(body any) map[string]*Optic {
	if txt, ok := body.(string); ok {
		return ParseOpticsText(txt)
	}
	out := map[string]*Optic{}
	walk(body, nil, func(o, _ map[string]any) {
		// NX-OS 9.4 names the port "interface_sfp" (TABLE_interface_trans /
		// ROW_interface_trans{interface_sfp, TABLE_calib/ROW_calib{...,
		// TABLE_calibration/ROW_calibration/TABLE_detail/ROW_detail{rx_pwr
		// "1.01 dBm", rx_pwr_warn_lo, ...}}}): real MDS 9132T 9.4(3) and
		// 9148V 9.4(5) answers in NetApp Harvest's test data,
		// https://github.com/NetApp/harvest/tree/main/cmd/collectors/cisco/plugins/optic/testdata
		// Reading only "interface" found no port there, so every 9.4 switch
		// fell back to a second (text) call each hour.
		name := str(first(o, nil, "interface", "interface_sfp"))
		if name == "" || !FCPort(name) {
			return
		}
		nan := math.NaN()
		op := &Optic{RxDBm: nan, TxDBm: nan, TempC: nan, RxWarnLo: nan, RxAlarmLo: nan, TxWarnLo: nan, TxAlarmLo: nan}
		seen := map[string]bool{}
		walk(o, nil, func(m, _ map[string]any) {
			if n := str(first(m, nil, "interface", "interface_sfp")); n != "" && n != name {
				return
			}
			for k, v := range m {
				f := opticField(k)
				if f == "" {
					continue
				}
				x, ok := dbm(v)
				if !ok {
					continue
				}
				if !seen[k] {
					seen[k] = true
					op.Keys = append(op.Keys, k)
				}
				set := func(p *float64, worse func(a, b float64) bool) {
					if math.IsNaN(*p) || worse(x, *p) {
						*p = x
					}
				}
				lower := func(a, b float64) bool { return a < b }
				higher := func(a, b float64) bool { return a > b }
				switch f {
				case "rx":
					set(&op.RxDBm, lower)
				case "tx":
					set(&op.TxDBm, lower)
				case "temp":
					set(&op.TempC, higher)
				case "rxwarnlo":
					set(&op.RxWarnLo, higher)
				case "rxalarmlo":
					set(&op.RxAlarmLo, higher)
				case "txwarnlo":
					set(&op.TxWarnLo, higher)
				case "txalarmlo":
					set(&op.TxAlarmLo, higher)
				}
			}
		})
		if math.IsNaN(op.RxDBm) && math.IsNaN(op.TxDBm) {
			return
		}
		if prev := out[name]; prev != nil && len(prev.Keys) >= len(op.Keys) {
			return // the outer row already read the whole subtree
		}
		out[name] = op
	})
	return out
}

// OpticSamples turns readings into state series (true until the next hourly read).
func OpticSamples(sw, fabric string, optics map[string]*Optic, now time.Time) []metrics.Sample {
	var out []metrics.Sample
	for _, name := range sortedOptics(optics) {
		o := optics[name]
		l := []metrics.Label{metrics.L("instance", sw), metrics.L("fabric", fabric), metrics.L("port", name)}
		for _, x := range []struct {
			name string
			v    float64
		}{
			{"sanset_mds_sfp_rx_power_dbm", o.RxDBm}, {"sanset_mds_sfp_tx_power_dbm", o.TxDBm},
			{"sanset_mds_sfp_temperature_celsius", o.TempC},
			{"sanset_mds_sfp_rx_power_warn_low_dbm", o.RxWarnLo}, {"sanset_mds_sfp_rx_power_alarm_low_dbm", o.RxAlarmLo},
			{"sanset_mds_sfp_tx_power_warn_low_dbm", o.TxWarnLo}, {"sanset_mds_sfp_tx_power_alarm_low_dbm", o.TxAlarmLo},
		} {
			if !math.IsNaN(x.v) {
				out = append(out, metrics.NewSample(x.name, x.v, now, l...))
			}
		}
	}
	return out
}

func sortedOptics(m map[string]*Optic) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var (
	opticPortLine = regexp.MustCompile(`^\s*(fc\d+/\d+(?:/\d+)?)\b`)
	// "Optical Tx Power : -4.22 dBm --" is the layout of the short form
	// (Dell/EMC community post, see testdata/README.md); the details form has no "Optical" and no colon.
	opticRowLine = regexp.MustCompile(`(?i)^\s*(?:optical\s+)?(temperature|tx\s*power|rx\s*power)\b\s*:?(.*)$`)
	opticNumber  = regexp.MustCompile(`-?\d+(?:\.\d+)?`)
)

// ParseOpticsText reads the printed "show interface transceiver details"
// (cli_show_ascii), for releases that refuse JSON for it. Each port starts
// at "fc1/1 sfp is present" and its table has one row per measurement:
// current value, high alarm, low alarm, high warning, low warning.
//
//	Rx Power      -3.08 dBm       3.00 dBm  -15.90 dBm    0.00 dBm    -11.90 dBm
//
// On a multi-lane optic the weakest lane counts, as in ParseOptics.
func ParseOpticsText(text string) map[string]*Optic {
	out := map[string]*Optic{}
	var cur *Optic
	for _, ln := range textLines(text) {
		if m := opticPortLine.FindStringSubmatch(ln); m != nil {
			nan := math.NaN()
			cur = &Optic{RxDBm: nan, TxDBm: nan, TempC: nan, RxWarnLo: nan, RxAlarmLo: nan, TxWarnLo: nan, TxAlarmLo: nan}
			if strings.Contains(strings.ToLower(ln), "not present") {
				cur = nil
				continue
			}
			out[m[1]] = cur
			continue
		}
		if cur == nil {
			continue
		}
		m := opticRowLine.FindStringSubmatch(ln)
		if m == nil {
			continue
		}
		// The first thing after the label is the measurement; "N/A" or "--"
		// there means none, and the thresholds must not move into its place.
		toks := strings.Fields(m[2])
		if len(toks) == 0 || opticNumber.FindString(toks[0]) != toks[0] {
			continue // N/A
		}
		var v []float64
		for i, tk := range toks {
			if opticNumber.FindString(tk) == tk {
				n, _ := strconv.ParseFloat(tk, 64)
				unit := ""
				if i+1 < len(toks) {
					unit = strings.ToLower(toks[i+1])
				}
				v = append(v, powerDBm(n, unit, strings.Contains(strings.ToLower(m[1]), "power")))
			}
		}
		lower := func(p *float64, x float64) {
			if math.IsNaN(*p) || x < *p {
				*p = x
			}
		}
		higher := func(p *float64, x float64) {
			if math.IsNaN(*p) || x > *p {
				*p = x
			}
		}
		kind := squash(m[1])
		key := "text:" + kind
		switch kind {
		case "temperature":
			higher(&cur.TempC, v[0])
		case "rxpower":
			lower(&cur.RxDBm, v[0])
			if len(v) >= 5 {
				higher(&cur.RxAlarmLo, v[2])
				higher(&cur.RxWarnLo, v[4])
			}
		case "txpower":
			lower(&cur.TxDBm, v[0])
			if len(v) >= 5 {
				higher(&cur.TxAlarmLo, v[2])
				higher(&cur.TxWarnLo, v[4])
			}
		}
		if !slices.Contains(cur.Keys, key) {
			cur.Keys = append(cur.Keys, key)
		}
	}
	for name, o := range out {
		if math.IsNaN(o.RxDBm) && math.IsNaN(o.TxDBm) {
			delete(out, name)
		}
	}
	return out
}

// powerDBm turns a power reading in mW or uW into dBm (some optics and
// releases print linear power); other units and temperatures pass through.
func powerDBm(v float64, unit string, isPower bool) float64 {
	if !isPower || v <= 0 {
		return v
	}
	switch unit {
	case "mw":
		return 10 * math.Log10(v)
	case "uw", "\u00b5w":
		return 10 * math.Log10(v/1000)
	}
	return v
}
