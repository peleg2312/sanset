package gameday

import (
	"slices"
	"time"
)

// NetApp ONTAP games read from Harvest's numbers: what inside the node,
// its aggregate or its FC ports holds the LUN back, and for the Root games
// which LUN in the VM's own volume causes it. Simulated only: the lab
// versions would load whole aggregates or nodes, which a test lab cannot
// do safely. (VAST: the demo estate has no VM on VAST, so no game yet.)

func init() {
	catalogue = append(catalogue, netappVastGames...)
	for _, c := range netappVastCauses {
		if !slices.ContainsFunc(Causes, func(x Choice) bool { return x.Value == c.Value }) {
			Causes = append(Causes, c)
		}
	}
}

// Causes these games add to the answers a player picks from (some are
// only there to choose wrong).
var netappVastCauses = []Choice{
	{"na-disks-busy", "NetApp aggregate's disks are all busy"},
	{"na-slow-disk", "One disk in the NetApp aggregate is slow"},
	{"na-back-to-back-cp", "NetApp writes wait on back-to-back consistency points"},
	{"na-cpu-protocol", "NetApp node CPU busy taking commands in (protocol)"},
	{"na-cpu-wafl", "NetApp node CPU busy in WAFL background work"},
	{"na-cpu-kahuna", "NetApp node held up by serialized work (kahuna)"},
	{"na-fcp-port", "NetApp FC target port out of command slots"},
	{"na-fcp-link-errors", "Link errors on a NetApp FC port (optic or cable)"},
	{"na-neighbour", "Another volume on the aggregate is noisy"},
	{"na-snapmirror-transfer", "A SnapMirror transfer loads the array"},
}

// naRoot is a rule on the root LUN (another LUN in the VM's volume).
func naRoot(metric string, v float64) Rule {
	return Rule{Metric: metric, Labels: map[string]string{"cluster": "{{na_cluster}}", "volume": "{{na_volume}}", "lun": "{{root}}"}, Value: v}
}

// naDelay sets one ONTAP delay center of the VM's volume (ms). Resource
// names are Harvest's: Network, Frontend, Backend, Disk, NVLog Mirroring, Cluster.
func naDelay(resource string, ms float64) Rule {
	return Rule{Metric: "qos_detail", Labels: map[string]string{"cluster": "{{na_cluster}}", "svm": "{{na_svm}}", "volume": "{{na_volume}}", "resource": resource}, Value: ms, Add: true}
}

// naNode is a rule on the node that owns the VM's LUN.
func naNode(metric string, v float64, kv ...string) Rule {
	l := map[string]string{"cluster": "{{na_cluster}}", "node": "{{na_node}}"}
	for i := 0; i+1 < len(kv); i += 2 {
		l[kv[i]] = kv[i+1]
	}
	return Rule{Metric: metric, Labels: l, Value: v}
}

func naAggr(metric string, v float64) Rule {
	return Rule{Metric: metric, Labels: map[string]string{"cluster": "{{na_cluster}}", "aggr": "{{na_aggr}}"}, Value: v}
}

// rootLUNList is the Root clue: the LUNs of the VM's volume, busiest first.
func rootLUNList(sort, what, look, means string) Clue {
	return Clue{Page: "/luns?q={{na_volume}}&sort=-" + sort,
		Do:   "Open the LUN list, search for the volume {{na_volume}} and sort by " + what + ". The LUNs of one volume share its node, aggregate and disks.",
		Look: look, Means: means, API: "/api/luns?q={{na_volume}}&sort=-" + sort, Want: "{{root}}"}
}

var netappVastGames = []Scenario{
	{
		ID: "dinner-rush", Title: "The loud sibling", Level: "medium", Platforms: []string{"netapp"}, Minutes: 20,
		Story: "\"{{vm}} has crawled for about an hour. We did not deploy anything and its traffic looks the same as usual.\"",
		Cause: "na-disks-busy", Accept: []string{"na-disk", "na-aggr"}, Where: "backend",
		Root: &Root{Kind: "volume-lun", Ask: "Which LUN in the volume is behind it?"},
		Fix:  "Move the busy LUN (or its VM) to a volume on a quieter aggregate, or cap it with its own QoS policy, so its reads stop filling the aggregate's disks.",
		Explain: "Another LUN in the same volume ({{na_volume}}) started a random-read storm, many times its usual IOPS. The LUNs of one volume sit on the same aggregate ({{na_aggr}}), so its disks are now busy most of the time and every LUN there waits in the disk queue, {{vm}}'s too, while its own load never changed. " +
			"\"The disks are busy\" is the surface; the root is the LUN that keeps them busy.",
		Herrings: []string{"The node's CPU headroom is up to about 88%: high, but under its optimal point, and the CPU is not where the time goes."},
		Sim: append(vmSlow(17, 21),
			naLUN("lun_avg_write_latency", 15), naLUN("lun_avg_read_latency", 19),
			naDelay("Disk", 14),
			naAggr("aggr_disk_busy", 84), naAggr("aggr_disk_max_busy", 92),
			// total last: the IOPS sort reads total or read + write, and the last matching rule wins
			naRoot("lun_read_ops", 12600), naRoot("lun_write_ops", 1600), naRoot("lun_total_ops", 14200),
			Rule{Metric: "volume_total_ops", Labels: map[string]string{"cluster": "{{na_cluster}}", "volume": "{{na_volume}}"}, Value: 16500},
			Rule{Metric: "sanset_vm_read_iops", Labels: map[string]string{"vm": "{{root_vm}}", "vc": "{{root_vc}}"}, Value: 12500},
			naNode("headroom_cpu_current_utilization", 88),
		),
		Clues: []Clue{
			whyTab("In the step \"Where ONTAP spends the time\", find the delay center with the most milliseconds.",
				"It is \"Disks of the aggregate\": the I/O waits for the disks under the volume. Yet the VM's own IOPS (step \"NetApp LUN\") is normal, so it is not the one loading them.",
				"na-where", "Time spent here"),
			{Page: whyPage, Do: "Go to the step \"Inside the NetApp node\" and read the aggregate {{na_aggr}}.",
				Look:  "\"Aggregate disk busy (average)\" is above 80%, and the busiest disk is close to the average (no single slow disk).",
				Means: "Every disk of the aggregate is busy together: something asks the aggregate for far more than usual. The node's CPU headroom is high but not past its point, so it is not the CPU.",
				Hop:   "na-inside", Check: "Aggregate disk busy"},
			rootLUNList("iops", "IOPS",
				"One LUN of the volume does many times the IOPS of the others, almost all reads.",
				"That LUN's read storm fills the aggregate's disks."),
			{Do: "Check which VM uses that LUN and when it started.", Look: "Its VM's read IOPS jumped at the time {{vm}} slowed down.",
				Means: "Answer: aggregate disks busy, in the array's back end; root = the LUN with the read storm in the same volume. Fix: move it to a quieter aggregate or give it its own QoS limit."},
		},
	},
	{
		ID: "flush-hour", Title: "Flush hour", Level: "hard", Platforms: []string{"netapp"}, Minutes: 25,
		Story: "\"Writes on {{vm}} have stalled for seconds at a time for about an hour. Reads are a bit slow too.\"",
		Cause: "na-back-to-back-cp", Accept: []string{"na-suspend", "na-disks-busy"}, Where: "backend",
		Root: &Root{Kind: "volume-lun", Ask: "Which LUN in the volume fills the node's write log?"},
		Fix:  "Find what streams writes to that LUN (a restore, a copy, a backup landing on it) and move it out of business hours or to a volume on another node and aggregate.",
		Explain: "ONTAP acknowledges writes once they are in NVRAM and writes NVRAM to disk in consistency points (CPs). Another LUN in {{na_volume}} took a stream of hundreds of MB/s of large writes; " +
			"node {{na_node}}'s NVRAM half filled before the last CP was on disk (back-to-back CPs), so every write on the node waits for the CP, {{vm}}'s too. Counting IOPS does not find it: the root writes few, very large I/Os.",
		Herrings: []string{"The NetApp node's FC port 0f shows a couple of link errors in the last hour: real (worth a look at the optic), but too few to slow anything."},
		Sim: append(vmSlow(26, 9),
			naLUN("lun_avg_write_latency", 24), naLUN("lun_avg_read_latency", 8),
			Rule{Metric: "qos_detail", Labels: map[string]string{"cluster": "{{na_cluster}}", "svm": "{{na_svm}}", "volume": "{{na_volume}}", "resource": "WAFL Suspend"}, Value: 19, Add: true},
			naNode("wafl_cp_count", 7, "metric", "back_to_back_CP"),
			naNode("wafl_total_cp_util", 97),
			naRoot("lun_write_ops", 2700), naRoot("lun_total_ops", 3100), naRoot("lun_write_data", 680e6),
			Rule{Metric: "sanset_vm_write_kbps", Labels: map[string]string{"vm": "{{root_vm}}", "vc": "{{root_vc}}"}, Value: 660000},
			naNode("fcp_invalid_crc", 2, "port", "0f"),
		),
		Clues: []Clue{
			whyTab("In the step \"Where ONTAP spends the time\", find the delay center with the most milliseconds.",
				"It is \"WAFL suspends (consistency points)\": writes wait for ONTAP to finish writing earlier data to disk.",
				"na-where", "Time spent here"),
			{Page: whyPage, Do: "Go to the step \"Inside the NetApp node\" and read the node {{na_node}}.",
				Look:  "\"Back-to-back consistency points\" is tens of percent of all CPs, and \"Time in consistency points\" is near 100%.",
				Means: "NVRAM fills faster than the node can flush it: someone writes far more data than usual. The VM's own IOPS is normal, and the port errors on the node are only a couple: not it.",
				Hop:   "na-inside", Check: "Back-to-back"},
			rootLUNList("mbps", "MB/s (not IOPS: a few huge writes fill NVRAM as fast as many small ones)",
				"One LUN of the volume writes hundreds of MB/s while the others write a few.",
				"That LUN's write stream is what fills NVRAM."),
			{Do: "Check which VM uses that LUN.", Look: "Its VM's write throughput jumped when {{vm}}'s writes began to stall.",
				Means: "Answer: back-to-back consistency points, in the array's back end (node {{na_node}}); root = the LUN with the write stream. Fix: move that job out of hours or to another node and aggregate."},
		},
	},
	{
		ID: "chatterbox", Title: "The chatterbox", Level: "hard", Platforms: []string{"netapp"}, Minutes: 25,
		Story: "\"{{vm}} has been sluggish for about an hour. Nothing changed on it and the SAN team says the disks are fine.\"",
		Cause: "na-cpu-protocol", Accept: []string{"na-frontend", "na-node"}, Where: "backend",
		Root: &Root{Kind: "volume-lun", Ask: "Which LUN in the volume keeps the node busy?"},
		Fix:  "Find the app behind the busy LUN sending tens of thousands of tiny I/Os (or SCSI commands), make it batch them, or move that LUN to the HA partner node.",
		Explain: "Another LUN in {{na_volume}} began sending tens of thousands of tiny I/Os a second. The node's protocol domain (the CPU that takes every FC command in) grew far above normal, so node {{na_node}}'s CPU is near full " +
			"and every command waits to be taken in, {{vm}}'s too. The disks are idle: it is the number of commands, not their size. The aggregate's headroom is high but not past its point.",
		Herrings: []string{"Aggregate headroom used is about 88%: high, but under the optimal point; the disks are not where the time goes."},
		Sim: append(vmSlow(12, 11),
			naLUN("lun_avg_write_latency", 11), naLUN("lun_avg_read_latency", 10),
			naDelay("Frontend", 9),
			naNode("node_cpu_busy", 93),
			naNode("node_cpu_domain_busy", 270, "metric", "nwk_exempt"),
			naRoot("lun_read_ops", 30000), naRoot("lun_write_ops", 11000), naRoot("lun_total_ops", 41000),
			Rule{Metric: "sanset_vm_read_iops", Labels: map[string]string{"vm": "{{root_vm}}", "vc": "{{root_vc}}"}, Value: 30000},
			Rule{Metric: "sanset_vm_write_iops", Labels: map[string]string{"vm": "{{root_vm}}", "vc": "{{root_vc}}"}, Value: 11000},
			Rule{Metric: "headroom_aggr_current_utilization", Labels: map[string]string{"cluster": "{{na_cluster}}", "aggr": "{{na_aggr}}"}, Value: 88},
		),
		Clues: []Clue{
			whyTab("In the step \"Where ONTAP spends the time\", find the delay center with the most milliseconds.",
				"It is \"Protocol processing (node CPU)\": the node is slow to take the commands in, before any disk is touched.",
				"na-where", "Time spent here"),
			{Page: whyPage, Do: "Go to the step \"Inside the NetApp node\" and read the node {{na_node}}.",
				Look:  "\"Node CPU busy\" is over 90%, and \"Busiest CPU domain\" is a network/protocol domain far above its normal.",
				Means: "The CPU is full of protocol work: it grows with the number of commands, not their size. Somebody sends far more commands than usual.",
				Hop:   "na-inside", Check: "Busiest CPU domain"},
			rootLUNList("iops", "IOPS",
				"One LUN of the volume does tens of thousands of IOPS; the others do a few thousand.",
				"That LUN floods the node with commands."),
			{Do: "Check which VM uses that LUN and the size of its I/Os.", Look: "Its VM's IOPS jumped, with tiny I/Os, when {{vm}} slowed down.",
				Means: "Answer: node CPU busy with protocol work, in the array's back end (node {{na_node}}); root = the LUN flooding it with tiny I/Os. Fix: make its app batch I/O, or move the LUN to the partner node."},
		},
	},
	{
		ID: "waiting-room", Title: "No seats left", Level: "medium", Platforms: []string{"netapp", "fc"}, Minutes: 20,
		Story: "\"{{vm}} freezes for a moment every few minutes since the new hosts went into the cluster about an hour ago.\"",
		Cause: "na-fcp-port", Accept: []string{"host-queue-full"}, Where: "array-port",
		Fix: "Spread the hosts over more of the node's FC ports (zoning and portsets) and keep the HBA queue depth sane, so no single target port takes more commands than it can hold.",
		Explain: "The new hosts were all zoned to the same ONTAP target port (0e on {{na_node}}). It has a fixed number of command slots; with too many initiators queueing deep, it runs out and answers QUEUE FULL, " +
			"so ESXi backs off and the VM freezes. The port is not busy in MB/s at all: it is full of commands. The other port, 0f, is busier but has room.",
		Herrings: []string{"FC port 0f on the same node runs at about 78% utilisation: busy, but it never refuses a command."},
		Sim: append(vmSlow(14, 12),
			naLUN("lun_avg_write_latency", 9), naLUN("lun_avg_read_latency", 8),
			naNode("fcp_threshold_full", 38, "port", "0e"),
			naNode("fcp_util_percent", 78, "port", "0f"),
		),
		Logs: []LogLine{{App: "vmkernel", Msg: "NMP: nmp_ThrottleLogForDevice:3893: Cmd 0x28 (0x45d8c, 21771#N) to dev \"{{naa}}\" on path \"vmhba2:C0:T0:L4\" Failed: H:0x0 D:0x28 P:0x0 Invalid sense data: 0x0 0x0 0x0. Act:NONE",
			Every: 30 * time.Second, Before: 20 * time.Minute}},
		Clues: []Clue{
			{Page: "/events?host={{host_q}}", Do: "Open {{vm}}'s tab \"Why it is slow\", find the step \"ESXi log (syslog)\" and click the device to open the Events page for {{host}}.",
				Look:  "\"QUEUE FULL from the array (last hour)\" has many lines (SCSI status D:0x28).",
				Means: "Something on the array side refuses commands: ESXi is told to wait, then halves its queue. It is not the host and not the switch.", Hop: "log", Check: "QUEUE FULL"},
			{Page: whyPage, Do: "Go to the step \"NetApp node and aggregate\" and read the node {{na_node}}.",
				Look:  "\"FC target port queue full\" is tens per second on one port, while \"FC target port utilisation\" names a different, busier port that is still under its limit.",
				Means: "The busy port is not the one refusing commands. The full one carries few MB/s but more outstanding commands than it has slots.", Hop: "na-node", Check: "queue full"},
			{Do: "Ask why one port collects so many commands.", Look: "The node's other ports have room; the new hosts' zones all point at the same target port.",
				Means: "Answer: FC target port out of command slots, at the array front end (port 0e of {{na_node}}). Fix: spread the hosts over more ports and keep queue depths sane."},
		},
	},
	{
		ID: "weak-link", Title: "The weakest link", Level: "medium", Platforms: []string{"netapp"}, Minutes: 15,
		Story: "\"{{vm}} has been slow for about an hour. Our app writes the same way it always did.\"",
		Cause: "na-slow-disk", Accept: []string{"na-disk", "na-disks-busy"}, Where: "backend",
		Fix: "Find the disk with statit, check it for media errors, and fail it so ONTAP rebuilds on a spare.",
		Explain: "One disk in aggregate {{na_aggr}} is failing: it retries reads and is busy almost all the time while its peers idle. RAID waits for the slowest disk of the stripe, so every LUN on the aggregate slows down. " +
			"The misaligned writes on the LUN are real but few (under a third): they cost a little, not this much.",
		Herrings: []string{"About 14% of the LUN's writes are misaligned: worth fixing one day, but far too few to explain the latency."},
		Sim: append(vmSlow(16, 18),
			naLUN("lun_avg_write_latency", 14), naLUN("lun_avg_read_latency", 17),
			naDelay("Disk", 13),
			naAggr("aggr_disk_busy", 33), naAggr("aggr_disk_max_busy", 93),
			naLUN("lun_write_partial_blocks", 14),
		),
		Clues: []Clue{
			whyTab("In the step \"Where ONTAP spends the time\", find the delay center with the most milliseconds.",
				"It is \"Disks of the aggregate\": the time goes to the disks under the volume.",
				"na-where", "Time spent here"),
			{Page: whyPage, Do: "In the step \"NetApp LUN\", read \"Misaligned writes\".",
				Look:  "It is above normal but under a third of the writes.",
				Means: "Real, but too small to explain this much time. Keep going down to the disks.", Hop: "na-lun", Check: "Misaligned"},
			{Page: whyPage, Do: "Go to the step \"Inside the NetApp node\" and read the aggregate {{na_aggr}}.",
				Look:  "\"Busiest disk in the aggregate\" is above 90% while \"Aggregate disk busy (average)\" is around a third.",
				Means: "One disk works three times harder than its peers: it lags them, and every RAID stripe waits for it.", Hop: "na-inside", Check: "Busiest disk"},
			{Do: "Ask why one disk is so busy when the others are not.", Look: "Same data, same stripes: the others idle.",
				Means: "Answer: one slow (failing) disk, in the array's back end (aggregate {{na_aggr}}). Fix: find it with statit, check for media errors, fail it to a spare."},
		},
	},
	{
		ID: "night-shift-overtime", Title: "The night shift that ran late", Level: "easy", Platforms: []string{"netapp"}, Minutes: 15,
		Story: "\"{{vm}} slowed down about an hour ago. Nobody deployed anything and its own load looks normal.\"",
		Cause: "na-cpu-wafl", Accept: []string{"na-data", "na-node"}, Where: "backend",
		Fix: "Move the storage efficiency jobs (dedupe, compression, compaction) back to night hours, or run them at background QoS priority.",
		Explain: "The efficiency jobs on node {{na_node}} were moved from night to morning. They run in WAFL's exempt domain, which grew to several times its normal and filled the node's CPU, so the LUNs' data processing waits. " +
			"Kahuna (serialized work) rose a bit too, a side effect, but stays under its limit.",
		Herrings: []string{"The kahuna domain (serialized work) is up to about 58%: higher than usual, but under its limit and not where the CPU went."},
		Sim: append(vmSlow(13, 10),
			naLUN("lun_avg_write_latency", 12), naLUN("lun_avg_read_latency", 9),
			naDelay("Backend", 10),
			naNode("node_cpu_busy", 95),
			naNode("node_cpu_domain_busy", 300, "metric", "wafl_exempt"),
			naNode("node_cpu_domain_busy", 58, "metric", "kahuna"),
		),
		Clues: []Clue{
			whyTab("In the step \"Where ONTAP spends the time\", find the delay center with the most milliseconds.",
				"It is \"Data processing (node CPU, WAFL)\": the node's CPU, not the disks, holds the I/O.",
				"na-where", "Time spent here"),
			{Page: whyPage, Do: "Go to the step \"Inside the NetApp node\" and read the node {{na_node}}.",
				Look:  "\"Node CPU busy\" is over 90%. \"Busiest CPU domain\" is wafl_exempt, several times its normal. \"Serialized work (kahuna domain)\" is up a little but under its limit.",
				Means: "The CPU went to WAFL's exempt domain: where ONTAP runs its background scanners.", Hop: "na-inside", Check: "Busiest CPU domain"},
			{Do: "Ask which background work runs in wafl_exempt during the day.", Look: "Deduplication, compression, compaction and snapshot deletes run there; the slow hours match their schedule.",
				Means: "Answer: node CPU busy in WAFL background work, in the array's back end (node {{na_node}}). Fix: schedule the efficiency jobs at night or at background priority."},
		},
	},
	{
		ID: "static-on-the-line", Title: "Static on the line", Level: "hard", Platforms: []string{"netapp", "fc"}, Minutes: 25,
		Story: "\"Some I/Os on {{vm}} have taken seconds for about an hour. The network team checked the switches twice.\"",
		Cause: "na-fcp-link-errors", Accept: []string{"na-network"}, Where: "array-port",
		Fix: "Replace or reseat the optic and cable on the NetApp node's FC port 0e (and check its switch port's Rx power).",
		Explain: "The optic on {{na_node}}'s FC port 0e is failing: frames arrive with bad CRCs and the link loses sync. ONTAP waits for data that never arrives intact (its network delay center) and the host retries after a timeout. " +
			"The switch port in the other fabric with a few CRC errors is real but minor, and not on this VM's busy path.",
		Herrings: []string{herringCRC},
		Sim: append(vmSlow(21, 15),
			naLUN("lun_avg_write_latency", 19), naLUN("lun_avg_read_latency", 13),
			naDelay("Network", 16),
			naNode("fcp_invalid_crc", 18, "port", "0e"),
			port("sanset_mds_port_crc_errors_total", "{{other_switch}}", "{{other_port}}", 5),
		),
		Clues: []Clue{
			whyTab("In the step \"Where ONTAP spends the time\", find the delay center with the most milliseconds.",
				"It is \"Network (waiting on the host or fabric)\": ONTAP waits for data to arrive. That points out of the array... or at its front door.",
				"na-where", "Time spent here"),
			{Page: whyPage, Do: "Read the steps \"Switch ports, host side\" and \"Switch ports, array side\".",
				Look:  "The ports on this VM's path are clean. One port in the other fabric has a handful of CRC errors.",
				Means: "A handful of errors on a port in the other fabric cannot slow every I/O here. The fabric on this path is clean."},
			{Page: whyPage, Do: "Go to the step \"Inside the NetApp node\" and read the node {{na_node}}.",
				Look:  "\"FC port link errors (worst minute, last hour)\" is well above zero on one port.",
				Means: "The array's own FC port corrupts frames or loses sync: the bad part is at the array's end of the cable.", Hop: "na-inside", Check: "FC port link errors"},
			{Do: "Ask what part is on that port.", Look: "An optic (SFP) and a cable, between the node and its switch port.",
				Means: "Answer: link errors on the NetApp node's FC port, at the array front end. Fix: replace or reseat the optic and cable of port 0e."},
		},
	},
}
