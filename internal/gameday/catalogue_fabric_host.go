package gameday

import (
	"slices"
	"time"
)

// Games on the way between the VM and the array: the ESXi host (its
// queues and HBAs), the UCS fabric interconnect and the MDS switch ports.
// Most answers are not the first red number but what is behind it: which
// VM on the host fills the queue or the link, which HBA end is bad, why one
// port-channel member carries the load (docs/gamedays.md).

func init() {
	catalogue = append(catalogue, fabricHostGames...)
	// The causes these games need in the player's list.
	for _, c := range []Choice{
		{"host-kavg", "I/O waits in the ESXi host's queues (KAVG/QAVG)"},
		{"host-hba-one", "One HBA of the host is slow (its own link)"},
		{"host-lun-qdepth", "The LUN's queue depth on the host is too small"},
		{"fab-credit-loss", "Buffer credits lost on a switch port"},
		{"host-guest", "Inside the guest: the SAN and the host answer fast"},
		{"fab-timeout-drops", "The switch drops frames after a timeout on a port of the path"},
		{"fab-path-aborts", "I/Os are aborted on one path between the host and the array"},
	} {
		if !slices.ContainsFunc(Causes, func(x Choice) bool { return x.Value == c.Value }) {
			Causes = append(Causes, c)
		}
	}
}

// hostVMsPage lists the VMs of the game's host, sorted by a load column.
func hostVMsPage(sort string) (page, api string) {
	q := "?host={{host_q}}&sort=" + sort
	return "/vms" + q, "/api/vms" + q
}

// esx is a per-LUN or per-HBA ESXi number (Aria) on the game's host.
func esx(metric string, labels map[string]string, v float64) Rule {
	l := map[string]string{"vc": "{{vc}}", "host": "{{host}}"}
	for k, x := range labels {
		l[k] = x
	}
	return Rule{Metric: metric, Labels: l, Value: v}
}

// rootLoad gives the root VM a load (IOPS or KBps) far above its neighbours'.
func rootLoad(metric string, v float64) Rule {
	return Rule{Metric: metric, Labels: map[string]string{"vc": "{{root_vc}}", "vm": "{{root_vm}}"}, Value: v}
}

var (
	pageIOPS, apiIOPS       = hostVMsPage("-iops")
	pageMBps, apiMBps       = hostVMsPage("-mbps")
	pageIOPSMax, apiIOPSMax = hostVMsPage("-iopsmax")
)

const herringBusyOther = "A switch port in the other fabric runs about 74% busy: busy, but it never waits for credits and carries none of the slow I/O; it is that busy at this hour every day."

var fabricHostGames = []Scenario{
	{
		ID: "crowded-house", Title: "The crowded house", Level: "hard", Platforms: []string{"fc"}, Minutes: 25,
		Story: "\"{{vm}} got slow about an hour ago. Its own load is the same as always, and the storage team says the array is idle.\"",
		Cause: "host-kavg", Accept: []string{"host-queue", "host-wide", "host-lun-qdepth"}, Where: "host",
		Root: &Root{Kind: "host-vm", Ask: "Which VM on the same ESXi host is behind it?"},
		Fix:  "Rein in the busy VM: put an IOPS limit on its disks in vCenter (or Storage I/O Control shares), or vMotion it to a host with room on its HBAs.",
		Explain: "Another VM on the same ESXi host started a job that pushes many times its usual IOPS. The host's HBAs have one queue for all of its VMs, so the commands of every VM on the host now wait in ESXi before they are sent: " +
			"QAVG and KAVG are high on every LUN of the host while DAVG (the device: fabric and array) stays low. {{vm}}'s own load never changed. The queue is the symptom; the root is the VM that fills it.",
		Hints: []string{
			"The array answers fast. Where does the I/O wait before it leaves the host?",
			"Is it one LUN, or every LUN of the host?",
			"Who on the host does far more I/O than usual?",
		},
		Herrings: []string{herringCRC},
		Sim: append(vmSlow(16, 12),
			esx("sanset_esx_lun_queue_latency_ms", nil, 8.5),
			esx("sanset_esx_lun_kernel_latency_ms", nil, 9),
			esx("sanset_esx_hba_queue_ms", nil, 7),
			rootLoad("sanset_vm_write_iops", 21000),
			rootLoad("sanset_vm_read_iops", 14000),
			port("sanset_mds_port_crc_errors_total", "{{other_switch}}", "{{other_port}}", 5),
		),
		Clues: []Clue{
			whyTab("Find the step \"ESXi latency\" (Aria, per LUN on the host) and read \"QAVG (queued)\" and \"KAVG (kernel)\".",
				"Both are many milliseconds: I/O waits inside ESXi before it is even sent to the SAN.", "host-esx", "QAVG"),
			{Page: whyPage, Do: "Stay in the step \"ESXi latency\" and compare \"DAVG (device)\" with QAVG, then look at the step \"ESXi HBAs\" and its \"Queue latency in the HBA driver\".",
				Look:  "DAVG is low (the fabric and the array answer fast), and the HBAs' driver queues are slow on both HBAs, not just one.",
				Means: "The host's shared queues are full. Something on this host sends far more than the HBAs can take at once, and {{vm}} waits in line behind it."},
			{Page: pageIOPS, Do: "Open the Hosts and VMs list, filter on the host {{host}} and sort by IOPS, busiest first.",
				Look:  "One VM on the host does tens of thousands of IOPS, many times any other.",
				Means: "That VM fills the host's queues.", API: apiIOPS, Want: "{{root}}"},
			{Do: "Check when that VM's IOPS rose.", Look: "Its IOPS jumped at the time {{vm}} slowed down.",
				Means: "Answer: I/O waits in the ESXi host's queues, on the host, root = the busy VM on the same host. Fix: limit its disk IOPS in vCenter or move it to another host."},
		},
	},
	{
		ID: "midnight-copy", Title: "The midnight copy", Level: "hard", Platforms: []string{"fc"}, Minutes: 25,
		Story: "\"Reads on {{vm}} have taken ages for about an hour. Writes are a bit slow too.\"",
		Cause: "fab-slow-drain-host", Accept: []string{"fab-overload", "fab-rxwait-host", "host-hba-one"}, Where: "host", AcceptWhere: []string{"switch"},
		Root: &Root{Kind: "host-vm", Ask: "Which VM on the same ESXi host causes it?"},
		Fix:  "Move the big reader off the host (vMotion), or cap its throughput (disk IOPS limit) and run its copy at a quieter time.",
		Explain: "One VM on the same ESXi host reads far more than the host's FC links can carry (a backup or copy at full speed). The array sends its frames, the host side cannot take them as fast, " +
			"and the switch port toward the host spends a big share of its time at zero credits (TxWait): slow drain toward the host. Every VM on the host waits behind those frames, {{vm}} too. " +
			"The port speed and the cable are fine; the root is the VM that asks for more than the link can drain.",
		Hints: []string{
			"The array answers fast. Look at the path between the switch and the host.",
			"Frames wait for credits toward the host. Who on the host asks for so much data?",
			"Throughput, not IOPS.",
		},
		Herrings: []string{herringBusyOther},
		Sim: append(vmSlow(14, 23),
			port("sanset_mds_port_txwait_total", "{{switch}}", "{{port}}", txwaitTicks(14)),
			port("sanset_mds_port_utilization_ratio", "{{switch}}", "{{port}}", 0.62),
			daily(port("sanset_mds_port_utilization_ratio", "{{other_switch}}", "{{other_port}}", 0.74)), // busy at this hour every day
			rootLoad("sanset_vm_read_kbps", 1.6e6),
			rootLoad("sanset_vm_read_iops", 1700),
			// the host's HBA in this fabric carries the big reader's load (Who drives the load on the port card)
			Rule{Metric: "sanset_esx_hba_read_kbps", Labels: map[string]string{"wwpn": "{{hba_wwpn}}"}, Value: 1.7e6},
			Rule{Metric: "sanset_mds_port_tx_bytes_per_second", Labels: map[string]string{"instance": "{{switch}}", "port": "{{port}}"}, Value: 1.8e9, Add: true},
		),
		Clues: []Clue{
			lostBeforeArray("Many milliseconds are lost before the array. The array is not the problem: look at the fabric and the host."),
			{Page: whyPage, Do: "Find the step \"Switch ports, host side\" and its red port.",
				Look:  "\"TxWait (time at zero B2B credits)\" is well above 1%, while \"Utilisation\" is not near 100%.",
				Means: "The link is not full: the host side returns credits too slowly. That is slow drain toward the host. Ask what on the host takes in so much data.", Hop: "host-port", Check: "TxWait"},
			{Page: "/fabric/{{switch}}?port={{port_q}}", Do: "Click the port name to open it on its switch page. Read \"What it means\" and \"Who drives the load\" under it.",
				Look:  "Slow drain: the hosts behind the port (through the UCS fabric interconnect) and their busiest VMs. One VM reads far more than all the others.",
				Means: "Slow drain is caused by what the host side asks for, not by the link. The VM at the top of \"Busiest VMs\" is the one to check."},
			{Page: pageMBps, Do: "Open the Hosts and VMs list, filter on the host {{host}} and sort by throughput (MB/s), busiest first.",
				Look:  "One VM on the host reads more than a gigabyte per second, far above every other VM.",
				Means: "That VM asks for more than the host's links can drain.", API: apiMBps, Want: "{{root}}"},
			{Do: "Check the other-fabric port that is busy too.", Look: "It is busy but has no TxWait: busy is not stuck.",
				Means: "Answer: slow drain toward the host, caused on the host, root = the VM that reads at full speed. Fix: move it off the host or cap its throughput."},
		},
	},
	{
		ID: "burst-at-the-door", Title: "Bursts at the door", Level: "hard", Platforms: []string{"fc"}, Minutes: 25,
		Story: "\"{{vm}} stalls for a few seconds now and then. On average every graph looks normal.\"",
		Cause: "host-queue-full", Accept: []string{"host-queue", "host-kavg"}, Where: "array-port",
		Root: &Root{Kind: "host-vm", Ask: "Which VM on the same ESXi host sets it off?"},
		Fix:  "Put an IOPS limit on the bursting VM's disks in vCenter (or move it to its own LUN and array ports), so its bursts stop filling the array port's queue.",
		Explain: "A VM on the same host sends short, huge bursts of I/O. Each burst fills the array port's command queue: the array answers QUEUE FULL (D:0x28), ESXi halves the device's queue and every VM on the device waits until it grows back. " +
			"The 15-minute averages hide the bursts; the ESXi log shows the QUEUE FULL lines and only the peaks show who bursts. The VM's queued I/O is a side effect, not the cause.",
		Hints: []string{
			"Averages look fine: read what the host logged.",
			"Who answers QUEUE FULL, and to whom?",
			"Averages hide bursts. Look at the peaks of the VMs next to it.",
		},
		Herrings: []string{"The VM's outstanding I/O is above 32: real, but it is the queue backing up after each QUEUE FULL, not a cause."},
		Sim: append(vmSlow(12, 9),
			Rule{Metric: "sanset_vm_outstanding_io", Labels: map[string]string{"vm": "{{vm}}", "vc": "{{vc}}"}, Value: 40},
			rootLoad("sanset_vm_write_iops_peak", 52000),
			rootLoad("sanset_vm_read_iops_peak", 18000),
		),
		Logs: []LogLine{{App: "vmkernel", Msg: "NMP: nmp_ThrottleLogForDevice:3893: Cmd 0x2a (0x45d8c, 20998#N) to dev \"{{naa}}\" on path \"vmhba2:C0:T0:L3\" Failed: H:0x0 D:0x28 P:0x0 Invalid sense data: 0x0 0x0 0x0. Act:NONE",
			Every: 20 * time.Second, Before: 20 * time.Minute}},
		Clues: []Clue{
			whyTab("Find the step \"ESXi log (syslog)\" and read \"QUEUE FULL from the array (last hour)\".",
				"Dozens of commands were refused with QUEUE FULL: the array port's queue fills up, again and again.", "log", "QUEUE FULL"),
			{Page: "/events?host={{host_q}}", Do: "Click the device in that step to open the Events page for the host.",
				Look:  "The lines come in bursts, all for the same device and host.",
				Means: "Something fills the array port in short bursts. On a 15-minute average it is invisible, so look at the peaks of the VMs on this host."},
			{Page: pageIOPSMax, Do: "Open the Hosts and VMs list, filter on the host {{host}} and sort by \"IOPS max, busiest first\" (the worst 20 seconds, not the average).",
				Look:  "One VM's peak is tens of thousands of IOPS, though its average is ordinary.",
				Means: "That VM bursts and fills the array port's queue.", API: apiIOPSMax, Want: "{{root}}"},
			{Do: "Sort the same list by plain IOPS.", Look: "The bursting VM does not stand out there at all.",
				Means: "Answer: QUEUE FULL from the array port, root = the VM on the same host that bursts. Fix: limit its disk IOPS in vCenter or give it its own LUN and ports."},
		},
	},
	{
		ID: "one-eye-shut", Title: "One eye shut", Level: "medium", Platforms: []string{"fc"}, Minutes: 20,
		Story: "\"Part of the I/O of {{vm}} is slow and the rest is fine. The network team checked the switch: no errors on our ports.\"",
		Cause: "host-hba-one", Accept: []string{"host-kavg", "host-davg"}, Where: "host",
		Fix: "Replace the SFP and the cable at the HBA end of that link (and update the HBA's firmware and driver if it is behind); the switch's own end is clean.",
		Explain: "One HBA of the host is many times slower than the others, and its switch port is clean. Frames toward the HBA arrive damaged at the HBA's own receiver, which only the HBA counts: " +
			"the switch never sees an error. With Round Robin about half of the VM's I/O takes that path and waits for retries. The few CRC errors in the other fabric are on the healthy HBA's side and far too few to matter.",
		Hints: []string{
			"Some I/O fast, some slow: think paths.",
			"Compare the host's HBAs with each other.",
			"Which end of a link counts errors on frames toward the host?",
		},
		Herrings: []string{"A few CRC errors on the port in the other fabric (the healthy HBA's side): real, but too few to slow anything."},
		Sim: append(vmSlow(10, 12),
			esx("sanset_esx_hba_read_latency_ms", map[string]string{"wwpn": "{{hba_wwpn}}"}, 24),
			esx("sanset_esx_hba_write_latency_ms", map[string]string{"wwpn": "{{hba_wwpn}}"}, 19),
			port("sanset_mds_port_crc_errors_total", "{{other_switch}}", "{{other_port}}", 7),
		),
		Clues: []Clue{
			whyTab("Find the step \"ESXi HBAs\" and read \"Latency through this HBA\" for each HBA.",
				"One HBA is many times slower than the others, though all carry I/O.", "host-hba", "Latency through this HBA"),
			{Page: whyPage, Do: "Find the step \"Switch ports, host side\" and read both ports, the slow HBA's fabric and the other.",
				Look:  "The slow HBA's port is clean: no CRC errors, no TxWait. The other fabric's port has a few CRC errors.",
				Means: "The switch sees nothing wrong on the slow path, and the few errors are on the fast path."},
			{Page: "/fabric/{{switch}}?port={{port_q}}", Do: "Open the slow HBA's switch port and read its counters and optics.",
				Look:  "Transmit side clean; the trouble is on frames going toward the host, which only the HBA can count.",
				Means: "Answer: one HBA slow, on the host (its own end of the link). Fix: replace the SFP and cable at the HBA end, check its firmware."},
		},
	},
	{
		ID: "lost-credits", Title: "Lost credits", Level: "medium", Platforms: []string{"fc"}, Minutes: 20,
		Story: "\"{{vm}} has been sluggish for about an hour, with short freezes now and then.\"",
		Cause: "fab-credit-loss", Accept: []string{"fab-slow-drain-host", "fab-crc", "fab-rxwait-host"}, Where: "switch",
		Fix: "Replace the SFP (and clean or replace the cable) on that switch port and its far end; then watch the credit-loss counter stay at zero.",
		Explain: "The link between the host-side switch port and the host (or its FI) loses buffer credits: the R_RDY signals that return credits get corrupted on a weak optic, so the port slowly runs out of credits until the switch resets the link's credits (credit-loss recovery), " +
			"a stall of about a second each time. TxWait on the same port and the handful of CRC errors are what the same bad optic leaves behind; the credit-loss recoveries are what freezes the VM.",
		Hints: []string{
			"Freezes of about a second, not steady slowness.",
			"Read every counter of the switch port on the host side, not just the busiest one.",
			"What does a switch do when a link runs out of credits for too long?",
		},
		Herrings: []string{"TxWait on the same port is a few percent: real, but it is the credits running out, not a slow host.", "A few dozen CRC errors on the same port: too few to slow I/O by themselves, but a sign of the weak optic."},
		Sim: append(vmSlow(9, 8),
			port("sanset_mds_port_credit_loss_total", "{{switch}}", "{{port}}", 6),
			port("sanset_mds_port_txwait_total", "{{switch}}", "{{port}}", txwaitTicks(3)),
			port("sanset_mds_port_crc_errors_total", "{{switch}}", "{{port}}", 35),
		),
		Clues: []Clue{
			lostBeforeArray("Time is lost before the array. Look at the path through the fabric."),
			{Page: whyPage, Do: "Find the step \"Switch ports, host side\" and read every check of the port in fabric {{fabric}}.",
				Look:  "\"Credit loss recoveries, 24 h\" is above zero. TxWait is a few percent and there are some CRC errors.",
				Means: "Each credit-loss recovery is a stall of about a second: that matches the freezes. TxWait and CRC point at the same link.", Hop: "host-port", Check: "Credit loss"},
			{Page: "/fabric/{{switch}}?port={{port_q}}", Do: "Open the port on the switch page and read its optics and error counters.",
				Look:  "The CRC errors are too few to slow I/O alone, but they come from the same link that loses credits.",
				Means: "Answer: buffer credits lost on the switch port (a weak optic corrupts the credit returns). Fix: replace the SFP and cable on that link."},
		},
	},
	{
		ID: "narrow-door", Title: "The narrow door", Level: "medium", Platforms: []string{"fc"}, Minutes: 20,
		Story: "\"{{vm}} is slow on its current host only. After a vMotion to another host it was fine, and it slowed again when DRS moved it back.\"",
		Cause: "host-lun-qdepth", Accept: []string{"host-kavg", "host-queue"}, Where: "host",
		Fix: "Set the HBA driver's LUN queue depth on that host back to the cluster's value (the other hosts run 64) and reboot it in a maintenance window; check the host profile so it stays.",
		Explain: "On this one host the HBA driver's LUN queue depth was lowered (DQLEN 16, the other hosts 64). ESXi sends only 16 commands at once to the LUN; the rest wait in ESXi's device queue (QAVG). " +
			"The device itself answers fast (DAVG low), and on any other host the same VM is fine. The VM's outstanding I/O is high, but that is the queue backing up, not a cause.",
		Hints: []string{
			"It follows the host, not the VM or the LUN.",
			"Where does the I/O wait: in the host, or in the device?",
			"How many commands may the host send to the LUN at once?",
		},
		Herrings: []string{"The VM's outstanding I/O is above 32: real, but it is what the small queue leaves behind."},
		Sim: append(vmSlow(13, 10),
			esx("sanset_esx_lun_queue_depth", map[string]string{"naa": "{{naa}}"}, 16),
			esx("sanset_esx_lun_queue_latency_ms", map[string]string{"naa": "{{naa}}"}, 7),
			esx("sanset_esx_lun_kernel_latency_ms", map[string]string{"naa": "{{naa}}"}, 7.5),
			Rule{Metric: "sanset_vm_outstanding_io", Labels: map[string]string{"vm": "{{vm}}", "vc": "{{vc}}"}, Value: 38},
		),
		Clues: []Clue{
			whyTab("In the step \"VM and ESXi host\", read \"Outstanding I/O (queued in ESXi)\".",
				"Many I/Os are in flight. But a queue is a symptom: find out where it waits.", "vm", "Outstanding"),
			{Page: whyPage, Do: "Find the step \"ESXi latency\" and read QAVG and DAVG for the LUN.",
				Look:  "QAVG (queued) is several milliseconds, DAVG (device) is low.",
				Means: "The I/O waits in ESXi's device queue, before the HBA. The device answers fast.", Hop: "host-esx", Check: "QAVG"},
			{Page: whyPage, Do: "Stay on that LUN and read \"Device queue depth (DQLEN)\".",
				Look:  "It is 16. The other hosts run 64.",
				Means: "Answer: the LUN's queue depth on this host is too small, on the host. Fix: put the HBA driver's queue depth back to the cluster's value.", Hop: "host-esx", Check: "Device queue depth"},
		},
	},
	{
		ID: "dropped-at-the-door", Title: "Dropped at the door", Level: "medium", Platforms: []string{"fc", "ucs"}, Minutes: 20,
		Story: "\"{{vm}} freezes for a few seconds now and then, for about an hour. On average it is only a little slower; the array team sees nothing.\"",
		Cause: "fab-timeout-drops", Accept: []string{"fab-slow-drain-host", "fab-credit-loss", "fab-path-aborts"}, Where: "switch", AcceptWhere: []string{"host"},
		Fix: "Find what behind that FI uplink takes its frames too slowly (the slow-drain host or VM) and fix it; then consider a lower edge congestion-drop timeout, no-credit-drop or DIRL on the switch.",
		Explain: "The switch port toward the host's fabric interconnect could not send some frames within the drop timeout (500 ms by default) and threw them away. " +
			"Each dropped frame is a SCSI command or data that never arrives: the host waits out its timeout and retries, so a few I/Os take seconds while the 5-minute averages rise only a little. " +
			"The host logs the commands it gave up on (H:0x5, aborted after the timeout); TxWait on the port stays low because the stalls are short, and the timeout discards counter is what shows them.",
		Hints: []string{
			"Freezes of seconds, averages almost normal: think of I/Os that are lost and retried, not slow ones.",
			"Read every counter of the switch port toward the host, not only TxWait.",
			"What does a switch do with a frame it cannot send for half a second?",
		},
		Herrings: []string{herringCRC},
		Sim: append(vmSlow(9, 7),
			port("sanset_mds_port_timeout_discards_total", "{{switch}}", "{{port}}", 60),
			port("sanset_mds_port_crc_errors_total", "{{other_switch}}", "{{other_port}}", 4),
		),
		// The host aborts the commands whose frames were dropped (H:0x5 after the SCSI timeout).
		Logs: []LogLine{{App: "vmkernel", Msg: "NMP: nmp_ThrottleLogForDevice:3893: Cmd 0x2a (0x45d8c, 20998#N) to dev \"{{naa}}\" on path \"vmhba2:C0:T0:L3\" Failed: H:0x5 D:0x0 P:0x0 Invalid sense data: 0x0 0x0 0x0. Act:EVAL",
			Every: 40 * time.Second, Before: 50 * time.Minute}},
		Clues: []Clue{
			lostBeforeArray("Time is lost before the array. Look at the path through the fabric."),
			whyTab("Find the step \"Switch ports, host side\" and read \"Timeout discards, last hour\" on the port in fabric {{fabric}}.",
				"Dozens of frames were dropped after waiting too long: each one is an I/O that times out and is retried on the host.", "host-port", "Timeout discards"),
			{Page: "/fabric/{{switch}}?port={{port_q}}", Do: "Open the port on its switch page and read its congestion counters.",
				Look:  "Timeout discards rise while TxWait stays low and there are no CRC errors on it.",
				Means: "Answer: the switch drops frames toward the FI after the timeout. Fix: find the slow drain behind that FI uplink; tune the drop timeout or DIRL."},
		},
	},
}
