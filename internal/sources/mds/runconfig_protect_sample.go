package mds

import "strings"

// Slow-drain protection in the sample running config (demo and sansim,
// docs/slow-drain-protection.md). level is one of:
//
//	"flap"      the sample as it is: portguard flap on tx-credit-not-available
//	"none"      no portguard action at all
//	"fpin"      feature fpm, FPIN and congestion signals on TxWait
//	"dirl"      feature fpm, DIRL on TxWait and Tx data rate
//	"dirl+fpin" both
//
// slowport adds "system timeout slowport-monitor 10 logical-type edge" and
// "system timeout no-credit-drop 300 logical-type edge". The lines follow
// the Cisco MDS 9000 Interfaces Configuration Guide 9.x, Congestion Management.
func SampleProtect(text, level string, slowport bool) string {
	if level == "" || level == "flap" {
		if !slowport {
			return text
		}
	}
	fpm := strings.Contains(level, "dirl") || strings.Contains(level, "fpin")
	var b strings.Builder
	for _, line := range strings.SplitAfter(text, "\n") {
		t := strings.TrimRight(line, "\n")
		if level != "flap" && level != "" {
			t = strings.Replace(t, " portguard flap", "", 1)
		}
		switch {
		case t == "feature nxapi" && fpm:
			b.WriteString(t + "\nfeature fpm\n")
			continue
		case t == "system default switchport trunk mode auto" && slowport:
			b.WriteString(t + "\nsystem timeout slowport-monitor 10 logical-type edge\nsystem timeout no-credit-drop 300 logical-type edge\n")
			continue
		case strings.HasPrefix(t, "port-monitor activate "):
			if strings.Contains(level, "fpin") {
				b.WriteString("  counter txwait warning-signal-threshold 40 alarm-signal-threshold 60 portguard congestion-signals\n")
				b.WriteString("  counter txwait poll-interval 1 delta rising-threshold 30 event 4 falling-threshold 10 event 4 portguard FPIN\n")
			}
			if strings.Contains(level, "dirl") {
				b.WriteString("  counter tx-datarate poll-interval 10 delta rising-threshold 80 event 4 falling-threshold 60 event 4 portguard DIRL\n")
				if !strings.Contains(level, "fpin") {
					b.WriteString("  counter txwait poll-interval 1 delta rising-threshold 30 event 4 falling-threshold 10 event 4 portguard DIRL\n")
				}
			}
		}
		if strings.HasSuffix(line, "\n") {
			t += "\n"
		}
		b.WriteString(t)
	}
	return b.String()
}
