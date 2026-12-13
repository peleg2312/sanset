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

// naRootPort is a rule on the root FC target port (root kind node-port).
func naRootPort(metric string, v float64) Rule {
	return Rule{Metric: metric, Labels: map[string]string{"cluster": "{{na_cluster}}", "node": "{{root_node}}", "port": "{{root_port}}"}, Value: v}
}

// herring starts a red herring at its own time (From, from the overlay's
// start): a herring that rises at the cause's minute is a strong false
// pointer; one that began hours earlier is background.
func herring(r Rule, from time.Duration) Rule {
	r.From = from
	return r
}

// vmFactor scales one of the game VM's numbers (by label and query).
func vmFactor(metric string, f float64) Rule {
	l, q := vmLabels("{{vm}}", "{{vc}}")
	return Rule{Metric: metric, Labels: l, Query: q, Factor: f}
}

// volumeLUNs: the LUN, volume and aggregate around the VM's LUN wait too
// (a shared resource): the VM's volume and every volume on its aggregate.
func volumeLUNs(volAvg, volW, volR, aggrAvg, aggrW, aggrR float64) []Rule {
	return slices.Concat(aggrVolLatency(aggrAvg, aggrW, aggrR), vmVolLatency(volAvg, volW, volR))
}

// ownerLIFsIdle: a down LIF carries nothing (wrong-side): the owner LIFs'
// ops and data read 0 from when each went down (the root first, at from).
func ownerLIFsIdle(from time.Duration) []Rule {
	var out []Rule
	for _, lif := range []string{"{{lif_owner_a}}", "{{lif_owner_b}}", "{{root}}"} {
		for _, m := range []string{"fcp_lif_total_ops", "fcp_lif_read_ops", "fcp_lif_write_ops", "fcp_lif_read_data", "fcp_lif_write_data", "fcp_lif_total_data"} {
			r := Rule{Metric: m, Labels: map[string]string{"cluster": "{{na_cluster}}", "lif": lif}, Value: 0}
			if lif == "{{root}}" {
				r.From = from
			}
			out = append(out, r)
		}
	}
	return out
}

// rootLUNList is the Root clue: the LUNs of the VM's volume, busiest first.
func rootLUNList(sort, what, look, means string) Clue {
	return Clue{Page: "/luns?q={{na_volume}}&sort=-" + sort,
		Do:   "Open the LUN list, search for the volume {{na_volume}} and sort by " + what + ". The LUNs of one volume share its node, aggregate and disks.",
		Look: look, Means: means, API: "/api/luns?q={{na_volume}}&sort=-" + sort, Want: "{{root}}"}
}

// rootVMClue is the VM step of a volume-lun root: who uses that LUN.
func rootVMClue(look, means string) Clue {
	return Clue{Do: "Click that LUN to open its page and read \"IOPS of each VM\" and \"Throughput of each VM\" (an RDM: the one VM; a datastore: the VMs on it, busiest first).",
		Look: look, Means: means}
}

var netappVastGames = []Scenario{
	{
		ID: "dinner-rush", Title: "The loud sibling", Level: "medium", Platforms: []string{"netapp"}, Minutes: 20,
		Story: "\"{{vm}} has crawled for about an hour. We did not deploy anything and its traffic looks the same as usual.\"",
		Cause: "na-disks-busy", Accept: []string{"na-disk"}, AcceptFull: []string{"na-neighbour", "na-lun-load", "na-aggr"}, Where: "backend", // na-aggr: its headroom is past the optimal point too, from the same load
		Root: &Root{Kind: "volume-lun", Ask: "Which LUN in the volume runs the read storm, and which VM on it?"},
		Fix:  "Move the busy LUN (or its VM) to a volume on a quieter aggregate, or cap it with its own QoS policy, so its reads stop filling the aggregate's disks.",
		Explain: "{{root_vm}}, on another LUN in the same volume ({{root}} in {{na_volume}}), started a random-read storm: about 12.6k reads of 8 KB a second on top of its usual load. " +
			"The LUNs of one volume sit on the same aggregate ({{na_aggr}}), so its disks are now busy most of the time, the aggregate is past its optimal point, and every LUN there waits in the disk queue, " +
			"{{vm}}'s too, while its own load never changed. \"The disks are busy\" is the surface; the root is the LUN, and the VM, that keep them busy.",
		Herrings: []string{"The node's CPU headroom is up to about 88%, and has been for hours: high, but under its optimal point, and the CPU is not where the time goes."},
		Spread:   []Spread{{Scope: SpreadLUNSiblings, Factor: 0.8}, {Scope: SpreadAggr, Factor: 0.5}},
		Sim: slices.Concat(vmSlow(17, 21), []Rule{
			naLUN("lun_avg_write_latency", 15), naLUN("lun_avg_read_latency", 19),
			naDelay("Disk", 14), davg(16),
			naAggr("aggr_disk_busy", 84), naAggr("aggr_disk_max_busy", 92),
			naAggr("headroom_aggr_current_utilization", 112), naAggr("headroom_aggr_current_latency", 1.3), // past the point: latency bent up
			herring(naNode("headroom_cpu_current_utilization", 88), -3*time.Hour),
		},
			rootLoad(12600, 1600, 8),
			volumeLUNs(16, 15, 18, 6, 5.5, 7),
		),
		Clues: []Clue{
			whyTab("In the step \"Where ONTAP spends the time\", find the delay center with the most milliseconds.",
				"It is \"Disks of the aggregate\": the I/O waits for the disks under the volume. Yet the VM's own IOPS (step \"NetApp LUN\") is normal, so it is not the one loading them.",
				"na-where", "Time spent here"),
			{Page: whyPage, Do: "Go to the step \"Inside the NetApp node\" and read the aggregate {{na_aggr}}.",
				Look:  "\"Aggregate disk busy (average)\" is above 80%, and the busiest disk is close to the average (no single slow disk).",
				Means: "Every disk of the aggregate is busy together: something asks the aggregate for far more than usual. The node's CPU headroom is high but not past its point, and was so before: not the CPU.",
				Hop:   "na-inside", Check: "Aggregate disk busy"},
			rootLUNList("iops", "IOPS",
				"One LUN of the volume does many times the IOPS of the others, almost all reads, and its \"Rose at\" matches when the VM slowed.",
				"That LUN's read storm fills the aggregate's disks."),
			rootVMClue("One VM on that LUN jumped to over 12k read IOPS (about 100 MB/s) when {{vm}} slowed down; the others did not move.",
				"Answer: aggregate disks busy, in the array's back end; root = the LUN with the read storm and the VM behind it. Fix: move it to a quieter aggregate or give it its own QoS limit."),
		},
	},
	{
		ID: "flush-hour", Title: "Flush hour", Level: "hard", Platforms: []string{"netapp"}, Minutes: 25,
		Story: "\"Writes on {{vm}} have stalled for seconds at a time for about an hour. Reads are a bit slow too.\"",
		Cause: "na-back-to-back-cp", Accept: []string{"na-suspend", "na-disks-busy"}, Where: "backend",
		Root: &Root{Kind: "volume-lun", Ask: "Which LUN in the volume fills the node's write log, and which VM writes to it?"},
		Fix:  "Find what streams writes to that LUN (a restore, a copy, a backup landing on it) and move it out of business hours or to a volume on another node and aggregate.",
		Explain: "ONTAP acknowledges writes once they are in NVRAM and writes NVRAM to disk in consistency points (CPs). {{root_vm}}, on another LUN in {{na_volume}} ({{root}}), started streaming " +
			"about 650 MB/s of 256 KB writes. Node {{na_node}}'s NVRAM half filled before the last CP was on disk (back-to-back CPs), so every write on the node waits for the CP, {{vm}}'s too. " +
			"Counting IOPS does not find it: the root writes few, very large I/Os; sort by MB/s.",
		Herrings: []string{"One of the node's FC ports shows a couple of link errors in the last hours: real (worth a look at the optic), but too few to slow anything."},
		Spread:   []Spread{{Scope: SpreadLUNSiblings, Factor: 0.8}, {Scope: SpreadAggr, Factor: 0.6}},
		Sim: slices.Concat(vmSlow(26, 9), []Rule{
			naLUN("lun_avg_write_latency", 24), naLUN("lun_avg_read_latency", 8),
			{Metric: "qos_detail", Labels: map[string]string{"cluster": "{{na_cluster}}", "svm": "{{na_svm}}", "volume": "{{na_volume}}", "resource": "WAFL Suspend"}, Value: 19, Add: true},
			davg(24),
			naNode("wafl_cp_count", 7, "metric", "back_to_back_CP"),
			naNode("wafl_total_cp_util", 97),
			herring(naNode("fcp_invalid_crc", 2, "port", "0f"), -4*time.Hour),
		},
			rootLoad(0, 2600, 256),
			volumeLUNs(22, 24, 8, 9, 11, 4),
		),
		Clues: []Clue{
			whyTab("In the step \"Where ONTAP spends the time\", find the delay center with the most milliseconds.",
				"It is \"WAFL suspends (consistency points)\": writes wait for ONTAP to finish writing earlier data to disk.",
				"na-where", "Time spent here"),
			{Page: whyPage, Do: "Go to the step \"Inside the NetApp node\" and read the node {{na_node}}.",
				Look:  "\"Back-to-back consistency points\" is tens of percent of all CPs, and \"Time in consistency points\" is near 100%.",
				Means: "NVRAM fills faster than the node can flush it: someone writes far more data than usual. The VM's own IOPS is normal, and the port errors on the node are only a couple, and older: not it.",
				Hop:   "na-inside", Check: "Back-to-back"},
			rootLUNList("mbps", "MB/s (not IOPS: a few huge writes fill NVRAM as fast as many small ones)",
				"One LUN of the volume writes hundreds of MB/s while the others write a few.",
				"That LUN's write stream is what fills NVRAM."),
			rootVMClue("One VM on that LUN writes about 650 MB/s since {{vm}}'s writes began to stall, with only a few thousand IOPS (large writes).",
				"Answer: back-to-back consistency points, in the array's back end (node {{na_node}}); root = the LUN with the write stream and the VM that sends it. Fix: move that job out of hours or to another node and aggregate."),
		},
	},
	{
		ID: "chatterbox", Title: "The chatterbox", Level: "hard", Platforms: []string{"netapp"}, Minutes: 25,
		Story: "\"{{vm}} has been sluggish for about an hour. Nothing changed on it and the SAN team says the disks are fine.\"",
		Cause: "na-cpu-protocol", Accept: []string{"na-frontend", "na-node"}, Where: "backend", AcceptWhere: []string{"array-port"}, // protocol work is the front end's, on the node's CPU
		Root: &Root{Kind: "volume-lun", Ask: "Which LUN in the volume keeps the node busy, and which VM on it?"},
		Fix:  "Find the app behind the busy LUN sending tens of thousands of tiny I/Os (or SCSI commands), make it batch them, or move that LUN to the HA partner node.",
		Explain: "{{root_vm}}, on another LUN in {{na_volume}} ({{root}}), began sending about 41k tiny I/Os a second (half a kilobyte each). The node's protocol domain (the CPU that takes every FC command in) " +
			"grew far above normal, so node {{na_node}}'s CPU is past its optimal point and every command waits to be taken in, {{vm}}'s and the other LUNs' too. The disks are idle: it is the number " +
			"of commands, not their size. The aggregate's headroom is high but not past its point, and was so before.",
		Herrings: []string{"Aggregate headroom used is about 88%, for hours already: high, but under the optimal point; the disks are not where the time goes."},
		Spread:   []Spread{{Scope: SpreadLUNSiblings, Factor: 0.8}, {Scope: SpreadAggr, Factor: 0.6}},
		Sim: slices.Concat(vmSlow(12, 11), []Rule{
			naLUN("lun_avg_write_latency", 11), naLUN("lun_avg_read_latency", 10),
			naDelay("Frontend", 9), davg(11),
			naNode("node_cpu_busy", 93),
			naNode("headroom_cpu_current_utilization", 114), naNode("headroom_cpu_current_latency", 0.9),
			naNode("node_cpu_domain_busy", 270, "metric", "nwk_exempt"),
			herring(naAggr("headroom_aggr_current_utilization", 88), -3*time.Hour),
		},
			rootLoad(30000, 11000, 0.5),
			volumeLUNs(11, 11, 10, 7, 7, 6),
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
				"One LUN of the volume does tens of thousands of IOPS; the others do a few hundred to a few thousand.",
				"That LUN floods the node with commands."),
			rootVMClue("One VM on that LUN jumped to about 41k IOPS at about 20 MB/s (half a kilobyte each) when {{vm}} slowed down.",
				"Answer: node CPU busy with protocol work, in the array's back end (node {{na_node}}); root = the LUN flooding it with tiny I/Os and the VM that sends them. Fix: make its app batch I/O, or move the LUN to the partner node."),
		},
	},
	{
		ID: "waiting-room", Title: "No seats left", Level: "medium", Platforms: []string{"netapp", "fc"}, Minutes: 20,
		Story: "\"{{vm}} freezes for a moment every few minutes since the new hosts went into the cluster about an hour ago.\"",
		Cause: "na-fcp-port", Accept: []string{"host-queue-full"}, Where: "array-port",
		Root: &Root{Kind: "node-port", Ask: "Which FC target port refuses commands?"},
		Fix:  "Spread the hosts' zoning and portsets over all of the node's FC ports and keep HBA queue depths sane, so no single target port takes more commands than it can hold.",
		Explain: "The new hosts were all zoned to the same ONTAP target port ({{root_port}} on {{root_node}}). It has a fixed number of command slots; with too many initiators queueing deep, " +
			"it runs out and answers QUEUE FULL, so ESXi backs off and the VM freezes. The port is not busy in MB/s at all: it is full of commands. The node's other ports are busier but have room.",
		Herrings: []string{"The node's other FC ports run at about 78% utilisation: busy, but they never refuse a command."},
		Sim: slices.Concat(vmSlow(14, 12), []Rule{
			naLUN("lun_avg_write_latency", 9), naLUN("lun_avg_read_latency", 8),
			naLUN("lun_queue_full", 30), davg(12),
			// the node's ports are busy (the herring); the root port carries little but is out of slots
			herring(naNode("fcp_util_percent", 78), -2*time.Hour),
			naRootPort("fcp_util_percent", 22),
			naRootPort("fcp_threshold_full", 38),
		}),
		Changes: []ChangeRow{
			{At: -5 * time.Minute, Kind: "zone", Action: "changed", Object: "zones to {{na_cluster}} {{root_node}} port {{root_port}}",
				Detail: "4 new host initiators zoned to one target port only", Refs: []string{"lun:{{naa}}"}},
		},
		Logs: []LogLine{{App: "vmkernel", Msg: "NMP: nmp_ThrottleLogForDevice:3893: Cmd 0x28 (0x45d8c, 21771#N) to dev \"{{naa}}\" on path \"vmhba2:C0:T0:L4\" Failed: H:0x0 D:0x28 P:0x0 Invalid sense data: 0x0 0x0 0x0. Act:NONE",
			Every: 30 * time.Second, Before: 20 * time.Minute}},
		Clues: []Clue{
			{Page: "/events?host={{host_q}}", Do: "Open {{vm}}'s tab \"Why it is slow\", find the step \"ESXi log (syslog)\" and click the device to open the Events page for {{host}}.",
				Look:  "\"QUEUE FULL from the array (last hour)\" has many lines (SCSI status D:0x28).",
				Means: "Something on the array side refuses commands: ESXi is told to wait, then halves its queue. It is not the host and not the switch.", Hop: "log", Check: "QUEUE FULL"},
			{Page: whyPage, Do: "Go to the step \"Array target ports, per path\" and read each LIF's \"Queue full answers (port …)\".",
				Look:  "One port answers queue full tens of times a second; the node's busiest port by utilisation is a different one, with no queue full at all.",
				Means: "The busy port is not the one refusing commands. The full one carries few MB/s but more outstanding commands than it has slots.", Hop: "tport", Check: "Queue full answers"},
			{Page: "/history", Do: "Ask why one port collects so many commands: open History (the change log) for the last hours.",
				Look:  "New host initiators were zoned to that one target port about an hour ago; the node's other ports have room.",
				Means: "Answer: FC target port out of command slots, at the array front end; root = that port. Fix: spread the hosts over more ports and keep queue depths sane."},
		},
	},
	{
		ID: "weak-link", Title: "The weakest link", Level: "medium", Platforms: []string{"netapp"}, Minutes: 15,
		Story: "\"{{vm}} has been slow for about an hour. Our app writes the same way it always did.\"",
		Cause: "na-slow-disk", Accept: []string{"na-disk", "na-disks-busy"}, Where: "backend",
		Root: &Root{Kind: "aggr-disk", Ask: "Which disk in the aggregate is slow?"},
		Fix:  "Check that disk for media errors (statit, disk show -broken), fail it so ONTAP rebuilds on a spare, and replace it.",
		Explain: "Disk {{root}} in aggregate {{na_aggr}} is failing: it retries reads and is busy almost all the time while its peers idle at about a third. RAID waits for the slowest disk of the stripe, " +
			"so every volume on the aggregate slows down, this VM's most. The misaligned writes on the LUN are real but few, and were there before: they cost a little, not this much.",
		Herrings: []string{"About 14% of the LUN's writes are misaligned, for days: worth fixing one day, but far too few to explain the latency."},
		Spread:   []Spread{{Scope: SpreadAggr, Factor: 0.7}},
		Sim: slices.Concat(vmSlow(16, 18), []Rule{
			naLUN("lun_avg_write_latency", 14), naLUN("lun_avg_read_latency", 17),
			naDelay("Disk", 13), davg(15),
			naAggr("aggr_disk_busy", 33), naAggr("aggr_disk_max_busy", 93),
			herring(naLUN("lun_write_partial_blocks", 14), -6*time.Hour),
		},
			rootAndPeers("disk_busy", "disk", map[string]string{"cluster": "{{na_cluster}}", "aggr": "{{na_aggr}}"}, 93, 30),
			volumeLUNs(15, 14, 17, 9, 8, 10),
		),
		Clues: []Clue{
			whyTab("In the step \"Where ONTAP spends the time\", find the delay center with the most milliseconds.",
				"It is \"Disks of the aggregate\": the time goes to the disks under the volume.",
				"na-where", "Time spent here"),
			{Page: whyPage, Do: "In the step \"NetApp LUN\", read \"Misaligned writes\".",
				Look:  "It is above normal but under a third of the writes, and it did not change when the VM slowed.",
				Means: "Real, but too small to explain this much time. Keep going down to the disks.", Hop: "na-lun", Check: "Misaligned"},
			{Page: whyPage, Do: "Go to the step \"Inside the NetApp node\" and read the aggregate {{na_aggr}}.",
				Look:  "\"Busiest disk in the aggregate\" is above 90% while \"Aggregate disk busy (average)\" is around a third.",
				Means: "One disk works three times harder than its peers: it lags them, and every RAID stripe waits for it.", Hop: "na-inside", Check: "Busiest disk"},
			{Page: "/o/netapp-aggr?cluster={{na_cluster}}&aggr={{na_aggr}}", Do: "Open the aggregate {{na_aggr}} and read \"Disks of this aggregate, busiest first\".",
				Look:  "One disk is above 90% busy, about three times its normal, while its peers sit near 30%.",
				Means: "Answer: one slow (failing) disk, in the array's back end; root = that disk. Fix: check it for media errors, fail it to a spare.",
				API:   "/api/obj/netapp-aggr?cluster={{na_cluster}}&aggr={{na_aggr}}", Want: "{{root}}"},
		},
	},
	{
		ID: "night-shift-overtime", Title: "The night shift that ran late", Level: "easy", Platforms: []string{"netapp"}, Minutes: 15,
		Story: "\"{{vm}} slowed down about an hour ago. Nobody deployed anything and its own load looks normal.\"",
		Cause: "na-cpu-wafl", Accept: []string{"na-data", "na-node"}, Where: "backend",
		NoRoot: "Which volumes' efficiency jobs run is not collected (no volume efficiency state or schedule is read from ONTAP or Harvest): " +
			"the node's WAFL exempt domain is the deepest the pages go, and the cause names it.",
		Fix: "Move the storage efficiency jobs (dedupe, compression, compaction) back to night hours, or run them at background QoS priority.",
		Explain: "The efficiency jobs on node {{na_node}} were moved from night to morning. They run in WAFL's exempt domain, which grew to several times its normal and filled the node's CPU " +
			"(past its optimal point), so every LUN's data processing on the node waits. Kahuna (serialized work) rose a bit too, a side effect, but stays under its warning level.",
		Herrings: []string{"The kahuna domain (serialized work) is up to about 44%: higher than usual, but under its warning level and not where the CPU went."},
		Spread:   []Spread{{Scope: SpreadAggr, Factor: 0.6}},
		Sim: slices.Concat(vmSlow(13, 10), []Rule{
			naLUN("lun_avg_write_latency", 12), naLUN("lun_avg_read_latency", 9),
			naDelay("Backend", 10), davg(12),
			naNode("node_cpu_busy", 95),
			naNode("headroom_cpu_current_utilization", 118), naNode("headroom_cpu_current_latency", 1.0),
			naNode("node_cpu_domain_busy", 300, "metric", "wafl_exempt"),
			naNode("node_cpu_domain_busy", 44, "metric", "kahuna"),
		},
			volumeLUNs(12, 12, 9, 7, 7, 5),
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
		Root: &Root{Kind: "node-port", Ask: "Which FC target port has the bad optic or cable?"},
		Fix:  "Replace or reseat the optic and cable on that NetApp FC port, and read the Rx power on the MDS port at its other end.",
		Explain: "The optic on {{root_node}}'s FC port {{root_port}} is failing: frames arrive with bad CRCs and the link loses sync. ONTAP waits for data that never arrives intact (its network delay center), " +
			"and the host aborts a command after its timeout and retries it: most I/Os are only a little slow, a few take seconds. " +
			"The switch port in the other fabric with a few CRC errors is real but minor, older, and carries none of this VM's I/O.",
		Herrings: []string{herringCRC},
		Sim: slices.Concat(vmSlow(21, 15), []Rule{
			// the worst 20 s: the I/Os that were aborted and retried
			gameVM("sanset_vm_write_latency_peak_ms", 900), gameVM("sanset_vm_read_latency_peak_ms", 650), gameVM("sanset_vm_latency_peak_ms", 900),
			naLUN("lun_avg_write_latency", 19), naLUN("lun_avg_read_latency", 13),
			naDelay("Network", 16), davg(19),
			naRootPort("fcp_invalid_crc", 18),
			herring(port("sanset_mds_port_crc_errors_total", "{{other_switch}}", "{{other_port}}", 5), -5*time.Hour),
		}),
		Logs: []LogLine{{App: "vmkernel", Msg: "ScsiDeviceIO: 4325: Cmd(0x45ba8e1c3a48) 0x2a, CmdSN 0x8f1 from world 2099 to dev \"{{naa}}\" failed H:0x5 D:0x0 P:0x0 Aborted by host",
			Every: 4 * time.Minute, Before: 50 * time.Minute}},
		Clues: []Clue{
			whyTab("In the step \"Where ONTAP spends the time\", find the delay center with the most milliseconds.",
				"It is \"Network (waiting on the host or fabric)\": ONTAP waits for data to arrive. That points out of the array... or at its front door.",
				"na-where", "Time spent here"),
			{Page: whyPage, Do: "Read the steps \"Switch ports, host side\" and \"Switch ports, array side\".",
				Look:  "The ports on this VM's path are clean. One port in the other fabric, on another host, has a handful of CRC errors, for hours already.",
				Means: "A handful of errors on a port that carries none of this VM's I/O cannot slow it. The fabric on this path is clean."},
			{Page: whyPage, Do: "Go to the step \"Array target ports, per path\" and read each LIF's \"Link errors (port …)\".",
				Look:  "One NetApp port, under one of the LIFs this VM uses, has link errors well above zero; the others have none.",
				Means: "The array's own FC port corrupts frames or loses sync: the bad part is at the array's end of the cable.", Hop: "tport", Check: "Link errors"},
			{Do: "Ask what part is on that port.", Look: "An optic (SFP) and a cable, between the node and its switch port.",
				Means: "Answer: link errors on the NetApp node's FC port, at the array front end; root = that port. Fix: replace or reseat its optic and cable."},
		},
	},
}

// gameVM is a set value on the game VM (by label and query): one number vmSlow does not cover.
func gameVM(metric string, v float64) Rule {
	l, q := vmLabels("{{vm}}", "{{vc}}")
	return Rule{Metric: metric, Labels: l, Query: q, Value: v}
}
