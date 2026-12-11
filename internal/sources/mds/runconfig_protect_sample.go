package mds

import "strings"

// Slow-drain protection in the sample running config (demo and sansim,
// docs/slow-drain-protection.md). It edits the active EDGE policy of
// SampleConfig (Cisco's sample policy, docs/port-monitor.md). level is one of:
//
//	"none" or ""  the sample as it is: no portguard action
//	"flap"        portguard flap on tx-credit-not-available
//	"fpin"        feature fpm, FPIN and congestion signals on TxWait
//	"dirl"        feature fpm, DIRL on TxWait and Tx data rate
//	"dirl+fpin"   both
//
// slowport sets "system timeout slowport-monitor 10 logical-type edge" and
// "system timeout no-credit-drop 300 logical-type edge" in place of the
// sample's values. The lines follow the Cisco MDS 9000 Interfaces
// Configuration Guide 9.x, Congestion Management.
func SampleProtect(text, level string, slowport bool) string {
	if (level == "" || level == "none") && !slowport {
		return text
	}
	fpm := strings.Contains(level, "dirl") || strings.Contains(level, "fpin")
	fpin, dirl := strings.Contains(level, "fpin"), strings.Contains(level, "dirl")
	var b strings.Builder
	inEdge := false
	for _, line := range strings.SplitAfter(text, "\n") {
		t := strings.TrimRight(line, "\n")
		nl := strings.HasSuffix(line, "\n")
		if !strings.HasPrefix(t, " ") {
			inEdge = false
		}
		switch {
		case t == "feature nxapi" && fpm:
			t += "\nfeature fpm"
		case slowport && strings.HasPrefix(t, "system timeout slowport-monitor ") && strings.HasSuffix(t, "logical-type edge"):
			t = "system timeout slowport-monitor 10 logical-type edge"
		case slowport && strings.HasPrefix(t, "system timeout no-credit-drop ") && strings.HasSuffix(t, "logical-type edge"):
			t = "system timeout no-credit-drop 300 logical-type edge"
		case t == "  logical-type edge":
			inEdge = true
		case inEdge && strings.HasPrefix(t, "  counter tx-credit-not-available ") && level == "flap":
			t += " portguard flap"
		case inEdge && strings.HasPrefix(t, "  counter txwait ") && (fpin || dirl):
			var add []string
			if fpin {
				add = append(add,
					"  counter txwait warning-signal-threshold 40 alarm-signal-threshold 60 portguard congestion-signals",
					"  counter txwait poll-interval 1 delta rising-threshold 20 event 4 falling-threshold 0 event 4 alerts syslog rmon portguard FPIN")
			} else {
				add = append(add, "  counter txwait poll-interval 1 delta rising-threshold 20 event 4 falling-threshold 0 event 4 alerts syslog rmon portguard DIRL")
			}
			t = strings.Join(add, "\n")
		case inEdge && strings.HasPrefix(t, "  counter tx-datarate ") && dirl:
			t += " portguard DIRL"
		}
		b.WriteString(t)
		if nl {
			b.WriteString("\n")
		}
	}
	return b.String()
}
