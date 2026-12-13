package gameday

import (
	"slices"
	"time"
)

// Games on one link of the VM's path: a link that resets itself, an optic
// whose FEC works overtime, and DIRL slowing a whole FI's port-channel
// (api diagnose_linkfab.go). The ticket names symptoms only; the numbers
// are on the switch port of the game host's own path.

func init() {
	catalogue = append(catalogue, linkFabGames...)
	for _, c := range []Choice{
		{"fab-link-reset", "A link of the path resets itself (OLS, LRR) every few minutes"},
		{"fab-fec-degrading", "FEC corrects far more bit errors than usual on a link: the optic is weakening"},
		{"fab-dirl-active", "The switch rate-limits a port of the path (DIRL)"},
	} {
		if !slices.ContainsFunc(Causes, func(x Choice) bool { return x.Value == c.Value }) {
			Causes = append(Causes, c)
		}
	}
}

var linkFabGames = []Scenario{
	{
		ID: "blink", Title: "Blink and you miss it", Level: "medium", Platforms: []string{"fc", "ucs"}, Minutes: 20,
		NoRoot: "the resets are on the switch link toward the game host's own FI, which the fabric step names; the cause and fix name the link.",
		Story:  "\"{{vm}} hangs for a few seconds several times an hour. The port never shows down in monitoring.\"",
		Cause:  "fab-link-reset", Accept: []string{"fab-path-aborts", "fab-crc", "fab-credit-loss"}, Where: "switch", AcceptWhere: []string{"host"},
		Fix: "Check and replace the optic or cable on that link (both ends), then watch the link reset counters stay flat.",
		Explain: "The link between the switch and the host's fabric interconnect re-initialises itself: the switch counts OLS sent and LRR answered on it. " +
			"Each reset loses the frames in flight, so their I/Os wait out the SCSI timeout and are retried, but the link is back within a second, " +
			"long before the 5-minute up/down poll could see it down. No credit loss: these are not credit-loss recoveries.",
		Hints: []string{
			"Hangs of seconds with a port that is never down: something too short for a 5-minute poll.",
			"Read every counter of the switch port toward the host, not only TxWait and CRC.",
			"What does a link do to start over, and does the switch count it?",
		},
		Herrings: []string{herringCRC},
		Sim: append(vmSlow(9, 7), davg(8),
			portNew("sanset_mds_port_link_resets_total", "{{switch}}", "{{port}}", 3),
			port("sanset_mds_port_crc_errors_total", "{{other_switch}}", "{{other_port}}", 4),
		),
		Logs: []LogLine{{App: "vmkernel", Msg: "NMP: nmp_ThrottleLogForDevice:3893: Cmd 0x2a (0x45d8c, 20998#N) to dev \"{{naa}}\" on path \"vmhba2:C0:T0:L3\" Failed: H:0x5 D:0x0 P:0x0 Invalid sense data: 0x0 0x0 0x0. Act:EVAL",
			Every: 90 * time.Second, Before: 50 * time.Minute}},
		Clues: []Clue{
			lostBeforeArray("Time is lost before the array. Look at the path through the fabric."),
			whyTab("Find the step \"Switch ports, host side\" and read \"Link resets, last hour\" on the port in fabric {{fabric}}.",
				"The link re-initialised several times in the hour with no credit loss: each time the frames in flight were lost.", "host-port", "Link resets"),
			{Page: "/fabric/{{switch}}?port={{port_q}}", Do: "Open the port on its switch page and read its counters.",
				Look:  "The port is up in every poll, CRC is clean, but the link resets keep rising.",
				Means: "Answer: the link toward the FI resets itself. Fix: replace the optic or cable on that link."},
		},
	},
	{
		ID: "overtime", Title: "Working overtime", Level: "hard", Platforms: []string{"fc", "ucs"}, Minutes: 25,
		NoRoot: "the FEC counts are on the switch link toward the game host's own FI, which the fabric step names; the cause and fix name the link.",
		Story:  "\"{{vm}} has had short stalls for about an hour. The switch shows no CRC errors, so the network team says the fabric is fine.\"",
		Cause:  "fab-fec-degrading", Accept: []string{"fab-crc", "fab-path-aborts", "fab-link-reset"}, Where: "switch", AcceptWhere: []string{"host"},
		Fix: "Clean or replace the optic and patch cable on that link in a change window, before FEC can no longer keep up and frames are lost.",
		Explain: "On 32G and 64G links forward error correction fixes bit errors before they become CRC errors, so a weakening optic or a dirty connector " +
			"first shows as FEC corrected blocks rising far above the port's usual hour. Once FEC fails to correct some blocks, frames are lost: " +
			"I/Os time out and are retried, while the CRC counter still looks clean.",
		Hints: []string{
			"No CRC errors does not mean no bit errors on a fast link.",
			"Read the switch port's error-correction counters against its usual hour.",
			"Which counter rises before CRC on a 32G link?",
		},
		Herrings: []string{herringCRC},
		Sim: append(vmSlow(8.5, 7), davg(7.5),
			portNew("sanset_mds_port_fec_corrected_total", "{{switch}}", "{{port}}", 10000),
			portNew("sanset_mds_port_fec_uncorrected_total", "{{switch}}", "{{port}}", 1),
			port("sanset_mds_port_crc_errors_total", "{{other_switch}}", "{{other_port}}", 4),
		),
		Clues: []Clue{
			lostBeforeArray("Time is lost before the array. Look at the path through the fabric."),
			whyTab("Find the step \"Switch ports, host side\" and read \"FEC corrected blocks, last hour\" on the port in fabric {{fabric}}.",
				"FEC corrects tens of thousands of blocks an hour and fails some: the link's optic or cable is degrading.", "host-port", "FEC corrected"),
			{Page: "/fabric/{{switch}}?port={{port_q}}", Do: "Open the port on its switch page and read its error counters.",
				Look:  "CRC is still clean; FEC corrected blocks climb and a few are uncorrected.",
				Means: "Answer: the optic or cable on that link is degrading. Fix: clean or replace it in a window."},
		},
	},
	{
		ID: "speed-limit", Title: "Speed limit", Level: "hard", Platforms: []string{"fc", "ucs"}, Minutes: 25,
		NoRoot: "the rate limit is on the switch port toward the game host's own FI, which the fabric step names; the cause and fix name that port.",
		Story:  "\"{{vm}} and other VMs on the same blade chassis got slow together. TxWait on the switch is clean, the array is fine.\"",
		Cause:  "fab-dirl-active", Accept: []string{"fab-slow-drain-host", "fi-uplink-busy", "host-wide"}, Where: "switch", AcceptWhere: []string{"host"},
		Fix: "Find the congested device behind that FI (the host reading more than its link drains) and fix it; consider excluding shared FI uplinks from DIRL.",
		Explain: "Dynamic Ingress Rate Limiting on the switch judged a device on the FI's port-channel congested and cut the port's rate to 40 %. " +
			"Behind a UCS fabric interconnect in NPV mode that port carries every server of the domain, so all of them slow down, not only the slow one. " +
			"TxWait looks clean because DIRL removed the symptom.",
		Hints: []string{
			"Several hosts behind one FI slow at once, no congestion counter red: something on the switch holds the port back on purpose.",
			"Read the switch port's protection state, not only its counters.",
			"What does the switch do to a port that it thinks feeds a slow device?",
		},
		Herrings: []string{herringCRC},
		Sim: append(vmSlow(9.5, 8), davg(8.5),
			Rule{Metric: "sanset_mds_port_dirl_rate_percent", Labels: map[string]string{"instance": "{{switch}}", "port": "{{port}}"}, Value: 40, Add: true},
			// "what changed" reads how much of the rate DIRL holds back (100 - rate)
			Rule{Metric: "sanset_mds_port_dirl_rate_percent", Query: []string{"100 - "}, Labels: map[string]string{"instance": "{{switch}}", "port": "{{port}}"}, Value: 60, Add: true},
			port("sanset_mds_port_crc_errors_total", "{{other_switch}}", "{{other_port}}", 4),
		),
		Clues: []Clue{
			lostBeforeArray("Time is lost before the array. Look at the path through the fabric."),
			whyTab("Find the step \"Switch ports, host side\" and read \"DIRL rate limit\" on the port in fabric {{fabric}}.",
				"DIRL holds the port at 40 % of its rate: every host behind it is slowed.", "host-port", "DIRL rate limit"),
			{Page: "/congestion?view=protection", Do: "Open Congestion, Protection, and find the switch {{switch}}.",
				Look:  "DIRL is on for this switch's edge ports.",
				Means: "Answer: DIRL rate-limits the FI's port. Fix: find and fix the congested device behind it; exclude shared FI uplinks from DIRL if it hurts more than it helps."},
		},
	},
}

// portNew is a port counter the estate may not store for the port yet (the
// link counters are listed only for ports that ever counted one): the game
// adds the series when the read finds none.
func portNew(metric, sw, p string, v float64) Rule {
	r := port(metric, sw, p, v)
	r.Add = true
	return r
}
