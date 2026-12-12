package mds

import (
	"regexp"
	"sort"
	"strings"
)

// Link counters that ride in the answers the cycle already reads ("show
// interface" and "show interface counters detailed"): no new command.
// Research: Cisco "Monitoring and alerting in SAN fabric with MDS 9000"
// and "Understanding MDS congestion counters" (docs/diagnosis.md,
// fab-link-reset, fab-fec-degrading).
//
//   - sanset_mds_port_link_resets_total: OLS, NOS and LRR primitives in and
//     out (the link re-initialised; in-flight frames are lost). Per Cisco the
//     printed form is "N input OLS, N LRR, N NOS" / "N output OLS, ...".
//   - sanset_mds_port_link_failures_total: link failures, loss of sync and
//     loss of signal (Cisco spells one "rx_link_faliures" on 9.4).
//   - sanset_mds_port_fec_corrected_total / _fec_uncorrected_total: FEC
//     blocks corrected / not correctable (32G and 64G links; FEC is mandatory
//     there). A weakening optic shows here before CRC errors start.
//
// The JSON keys of "counters detailed" are not documented per release
// (sanset probe lists the keys that matched, like the TxWait keys). One
// counter printed under two spellings (show interface and counters
// detailed) counts once: per kind and direction the larger value is kept,
// and only the kinds are summed.
type linkCounter struct {
	metric string
	// kind: the counter a key names ("" = not this metric), from its squashed form.
	kind func(sk string) string
}

var (
	// rx_ols, tx_lrr, input_nos, output_ols_cnt, ols (printed text: rx_ols).
	reLinkPrim = regexp.MustCompile(`^(rx|tx|in|out|input|output|ingress|egress)?(ols|nos|lrr)(cnt|count|counts|frames|s)?$`)
	reLinkFail = regexp.MustCompile(`^(rx|tx)?(linkfail|linkfaliure|linkfailure|syncloss|lossofsync|signalloss|lossofsignal|sigloss)`)
	reFEC      = regexp.MustCompile(`^(rx|tx)?fec(un)?correct`)
)

var linkCounters = []linkCounter{
	{"sanset_mds_port_link_resets_total", func(sk string) string {
		m := reLinkPrim.FindStringSubmatch(sk)
		if m == nil {
			return ""
		}
		return dirOf(m[1]) + m[2]
	}},
	{"sanset_mds_port_link_failures_total", func(sk string) string {
		m := reLinkFail.FindStringSubmatch(sk)
		if m == nil {
			return ""
		}
		k := m[2]
		switch {
		case strings.HasPrefix(k, "link"):
			k = "link"
		case strings.Contains(k, "sync"):
			k = "sync"
		default:
			k = "signal"
		}
		return k // one count per port, whichever direction prints it
	}},
	{"sanset_mds_port_fec_corrected_total", func(sk string) string {
		if m := reFEC.FindStringSubmatch(sk); m != nil && m[2] == "" {
			return "fec"
		}
		return ""
	}},
	{"sanset_mds_port_fec_uncorrected_total", func(sk string) string {
		if m := reFEC.FindStringSubmatch(sk); m != nil && m[2] != "" {
			return "fec"
		}
		return ""
	}},
}

func dirOf(p string) string {
	switch p {
	case "tx", "out", "output", "egress":
		return "tx"
	}
	return "rx"
}

// linkValues adds the link counters of one port's fields to vals and the
// keys that fed them to matched.
func linkValues(fields map[string]any, vals map[string]float64, matched map[string]string) {
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, lc := range linkCounters {
		per := map[string]float64{}
		var fed []string
		for _, k := range keys {
			sk := squash(k)
			if notCounter(sk) || windowField(k) {
				continue
			}
			kind := lc.kind(sk)
			if kind == "" {
				continue
			}
			v, ok := num(fields[k])
			if !ok || !finite(v) || v < 0 {
				continue
			}
			if old, had := per[kind]; !had || v > old {
				per[kind] = v
			}
			fed = append(fed, k)
		}
		if len(fed) == 0 {
			continue
		}
		sum := 0.0
		for _, v := range per {
			sum += v
		}
		vals[lc.metric] = sum
		matched[lc.metric] = strings.Join(fed, ",")
	}
}
