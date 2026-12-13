package gameday

import (
	"slices"
	"time"
)

// Games whose only evidence is the ESXi host's own log (syslog): commands
// aborted, the array's thin pool out of space, the VMFS heartbeat failing,
// SCSI reservation conflicts (api diagnose_esxlog.go). Every average looks
// fine; the player has to read what the host logged and say who is behind it.

func init() {
	catalogue = append(catalogue, esxLogGames...)
	for _, c := range []Choice{
		{"host-scsi-aborts", "ESXi aborts commands to the LUN (timeouts)"},
		{"host-thinprov-space", "The array's thin pool behind the LUN is out of space"},
		{"host-vmfs-heartbeat", "VMFS heartbeat to the datastore fails, paths up"},
		{"host-reservation-conflict", "Another host holds a SCSI reservation on the LUN"},
	} {
		if !slices.ContainsFunc(Causes, func(x Choice) bool { return x.Value == c.Value }) {
			Causes = append(Causes, c)
		}
	}
}

// eventsClue opens the host's events, where the log lines are.
func eventsClue(look, means string) Clue {
	return Clue{Page: "/events?host={{host_q}}", Do: "Click the device in the step \"ESXi log (syslog)\" to open the Events page for the host {{host}}.",
		Look: look, Means: means}
}

var esxLogGames = []Scenario{
	{
		ID: "timed-out", Title: "Timed out", Level: "medium", Platforms: []string{"fc"}, Minutes: 15,
		NoRoot: "the aborts land on the game VM's own device and host, which the ESXi log step names; the question is which layer drops the I/O, which the cause and fix answer.",
		Story:  "\"{{vm}} freezes for a few seconds now and then. The app log says its disk I/O was retried.\"",
		Cause:  "host-scsi-aborts", Where: "array", AcceptWhere: []string{"host"},
		Fix:     "Open a case with the array team for that one LUN (its naa and array serial): only it times out, through every path.",
		Explain: "ESXi gives up on commands to the LUN after their timeout and aborts them (H:0x5). Only this LUN on the host aborts, through both HBAs, so it is the LUN or the array behind it, not the host's HBA. The 5-minute averages hide the frozen seconds.",
		Hints: []string{
			"The averages look fine. Read what the host logged.",
			"What does host status H:0x5 mean?",
			"One LUN or every LUN of the host? One HBA or both?",
		},
		Sim: append(vmSlow(9, 7), davg(8.5)),
		// through both HBAs: the LUN, not one lane of the path; from the minute the latency rose
		Logs: []LogLine{
			{App: "vmkernel", Msg: "NMP: nmp_ThrottleLogForDevice:3893: Cmd 0x2a (0x45d8c, 20998#N) to dev \"{{naa}}\" on path \"vmhba2:C0:T1:L4\" Failed: H:0x5 D:0x0 P:0x0 Invalid sense data: 0x0 0x0 0x0. Act:EVAL",
				Every: time.Minute},
			{App: "vmkernel", Msg: "NMP: nmp_ThrottleLogForDevice:3893: Cmd 0x28 (0x45d8c, 20998#N) to dev \"{{naa}}\" on path \"vmhba3:C0:T0:L4\" Failed: H:0x5 D:0x0 P:0x0 Invalid sense data: 0x0 0x0 0x0. Act:EVAL",
				Every: time.Minute},
		},
		Clues: []Clue{
			whyTab("Find the step \"ESXi log (syslog)\" and read \"Commands aborted or reset (last hour)\" and its note.",
				"Dozens of commands to this LUN were aborted after their timeout, and only this LUN on the host.", "log", "Commands aborted"),
			eventsClue("The aborted commands, all for the same device.",
				"Each line is a command ESXi waited for and gave up on: the guest froze that long."),
			{Page: "/luns?q={{naa}}", Do: "Open the LUN list and search for {{naa}}: its array and storage group.",
				Look:  "The array and group behind the LUN; the other LUNs of the host do not abort.",
				Means: "Answer: commands to one LUN time out. Fix: an array case for that LUN, with its naa and the array serial."},
		},
	},
	{
		ID: "no-room", Title: "No room", Level: "hard", Platforms: []string{"fc"}, Minutes: 20,
		NoRoot: "the out-of-space sense codes come from the game VM's own LUN; the cause (the thin pool behind it is full) and the fix name where to act.",
		Story:  "\"{{vm}} has been hanging on writes for about an hour. Reads still work. Nothing changed on our side.\"",
		Cause:  "host-thinprov-space", Accept: []string{"pmax-srp-full"}, Where: "backend", AcceptWhere: []string{"array"},
		Fix:     "Free or add space in the array pool behind the LUN (expire old snapshots, run UNMAP, grow the pool); then retry the stuck jobs.",
		Explain: "The LUN is thin. Its pool on the array ran out of space, so every write that needs a new block is refused (sense 0x7 0x27 0x7, space allocation failed) and retried; reads of written blocks still work. The datastore itself still shows free space: the shortage is on the array.",
		Hints: []string{
			"Writes hang, reads work: what does a write need that a read does not?",
			"The host logged sense data. Look it up.",
			"The datastore has space. Who else has to have space?",
		},
		Herrings: []string{"The datastore still shows free space in vSphere: true, the shortage is in the array's pool, not in VMFS."},
		// On a PowerMax LUN its SRP shows the shortage too (the rule drops on other arrays).
		Sim: append(vmSlow(14, 3), davg(13),
			Rule{Metric: "sanset_powermax_srp_used_bytes", Labels: map[string]string{"array": "{{pmax_array}}"}, Factor: 1.92}),
		Logs: []LogLine{
			{App: "vobd", Msg: "[esx.problem.scsi.device.thinprov.atquota] Space utilization on thin-provisioned device {{naa}} exceeded configured threshold. Affected datastores (if any): {{datastore}}.",
				Every: 3 * time.Hour, Before: 6 * time.Hour},
			{App: "vmkernel", Msg: "ScsiDeviceIO: 4325: Cmd(0x45d8c#N) 0x2a, CmdSN 0x1 from world 2099400 to dev \"{{naa}}\" failed H:0x0 D:0x2 P:0x0 Valid sense data: 0x7 0x27 0x7.",
				Every: time.Minute},
		},
		Clues: []Clue{
			whyTab("Find the step \"ESXi log (syslog)\" and read \"Array thin pool out of space (24 h)\".",
				"The array refused writes to this LUN for lack of space.", "log", "Array thin pool"),
			eventsClue("First a soft-threshold warning hours ago (thinprov.atquota), then writes refused with sense 0x7 0x27 0x7.",
				"The pool was filling up for hours, nobody acted, and now it is full."),
			{Page: "/luns?q={{naa}}", Do: "Open the LUN list and search for {{naa}}: the array and pool it lives in.",
				Look:  "The LUN's array and pool; every LUN on that pool can be next.",
				Means: "Answer: the array's thin pool is out of space. Fix: free or add space in that pool."},
		},
	},
	{
		ID: "heartbeat", Title: "Skipped heartbeats", Level: "hard", Platforms: []string{"fc"}, Minutes: 20,
		NoRoot: "the heartbeat failures are on the game VM's own datastore, which the ESXi log step names; the cause and fix name the setting and the layer.",
		Story:  "\"Every few minutes {{vm}} stops for a few seconds, then carries on. The network team says every link is up.\"",
		Cause:  "host-vmfs-heartbeat", Where: "array", AcceptWhere: []string{"host"},
		Fix:     "Open a case with the array vendor for that LUN about ATS heartbeat miscompares (array code, VAAI ATS); on a VMFS5 datastore, where they approve, turn off ATS for the heartbeat on every host of it (VMFS3.UseATSForHBOnVMFS5 = 0); on VMFS6 move the VMs if it goes on.",
		Explain: "ESXi writes a heartbeat to the datastore with ATS. The array answered it with a miscompare, so the host thought it lost the volume, dropped it and got it back a few seconds later. No path died: it is the heartbeat I/O, not the fabric.",
		Hints: []string{
			"The links are up. What else makes a host lose a datastore for seconds?",
			"Read the host's log around the freezes.",
			"ATS: who answers the compare, the host or the array?",
		},
		Herrings: []string{"\"Lost access to volume\" sounds like a path problem, but no path went dead at those times."},
		Sim:      append(vmSlow(11, 9), davg(10)),
		Logs: []LogLine{
			{App: "vmkernel", Msg: "HBX: 297: ATS Miscompare detected between test and set HB images at offset 3866624 on vol '{{datastore}}'.",
				Every: 6 * time.Minute},
			{App: "vobd", Msg: "[esx.problem.vmfs.heartbeat.timedout] Lost access to volume 5f1a0000-7c3e0000-1a2b-001b21aabbcc ({{datastore}}) due to connectivity issues. Recovery attempt is in progress and outcome will be reported shortly.",
				Every: 6 * time.Minute},
		},
		Clues: []Clue{
			whyTab("Find the step \"ESXi log (syslog)\" and read \"VMFS heartbeat failures, paths up (24 h)\".",
				"The host lost the datastore's heartbeat again and again, while no path died.", "log", "VMFS heartbeat"),
			eventsClue("ATS miscompares on the heartbeat, each followed by lost access to the volume; no dead path anywhere.",
				"The array answered the host's heartbeat with a miscompare: the host thought it lost the volume."),
			{Page: "/luns?q={{naa}}", Do: "Open the LUN list and search for {{naa}}: the array behind the datastore.",
				Look:  "The array that answers the heartbeat.",
				Means: "Answer: VMFS heartbeat (ATS) failing on the array, paths up. Fix: the vendor's advice, or ATS off for the heartbeat."},
		},
	},
	{
		ID: "taken", Title: "Taken", Level: "medium", Platforms: []string{"fc"}, Minutes: 15,
		NoRoot: "the reservation conflicts are on the game VM's own device, which the ESXi log step names; the cause and fix say who holds the reservation.",
		Story:  "\"{{vm}} hangs, and so does anything else on its LUN, since someone added a new server to the cluster.\"",
		Cause:  "host-reservation-conflict", Where: "host",
		Fix:     "Find the host that holds the SCSI reservation on the LUN and release it (fix its multipathing or ATS setting); check the array supports ATS for VMFS locking.",
		Explain: "Another host holds a SCSI reservation on the LUN, so the array answers this host with RESERVATION CONFLICT (D:0x18) and it retries until the reservation is released. The array and fabric are healthy; the problem is between the hosts that share the LUN.",
		Hints: []string{
			"The array answers fast, but refuses. Read the status it sends.",
			"What does D:0x18 mean?",
			"Who else sees this LUN?",
		},
		// The new server: vCenter's inventory sync records it joining the cluster just before.
		Changes: []ChangeRow{{At: -5 * time.Minute, Kind: "host", Action: "added", Object: "{{lun_peer_host}}",
			Detail: "host {{lun_peer_host}} added to cluster {{cluster}} ({{vc}})", Refs: []string{"host:{{vc}}/{{lun_peer_host}}", "lun:{{naa}}"}}},
		Sim: vmSlow(12, 10),
		Logs: []LogLine{{App: "vmkernel", Msg: "NMP: nmp_ThrottleLogForDevice:3893: Cmd 0x2a (0x45d8c, 20998#N) to dev \"{{naa}}\" on path \"vmhba3:C0:T0:L4\" Failed: H:0x0 D:0x18 P:0x0 Invalid sense data: 0x0 0x0 0x0. Act:NONE",
			Every: 20 * time.Second}},
		Clues: []Clue{
			whyTab("Find the step \"ESXi log (syslog)\" and read \"Reservation conflicts (last hour)\".",
				"The array refused many commands to this LUN with RESERVATION CONFLICT.", "log", "Reservation conflicts"),
			eventsClue("The refused commands, all D:0x18, all for the same device.",
				"Another initiator holds a SCSI reservation on the LUN; this host keeps retrying."),
			{Page: "/luns?q={{naa}}", Do: "Open the LUN list and search for {{naa}}: the hosts that see it.",
				Look:  "Every host that sees the LUN, the new one among them.",
				Means: "Answer: reservation conflicts, another host holds the LUN. Fix: find and fix the holder."},
		},
	},
}
