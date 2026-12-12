package gameday

import "slices"

// Array state games (internal/api/diagnose_arrays.go): the array is not
// busier than usual, it is in a state that makes writes wait (a full
// aggregate, a full SRP). The busy-looking findings beside it are the effect.
// Simulated only: filling an aggregate or an SRP in a lab is not safe.
// (na-takeover and pf-sdc-disconnected have no game: a node's HA state and
// an SDC's MDM state are labels and topology rows, which a game's numbers
// cannot set.)
// (pf-volume-limit, pf-rebuild-unthrottled and pf-sds-maintenance have none
// either: a mapping's limit, a pool's I/O priority policy and an SDS's
// maintenance mode are topology rows too.)

func init() {
	catalogue = append(catalogue, stateGames...)
	for _, c := range stateCauses {
		if !slices.ContainsFunc(Causes, func(x Choice) bool { return x.Value == c.Value }) {
			Causes = append(Causes, c)
		}
	}
}

var stateCauses = []Choice{
	{"na-aggr-full", "NetApp aggregate nearly full: writes wait for free space"},
	{"na-cp-time", "NetApp node in consistency points most of the time"},
	{"na-suspend", "NetApp writes wait on consistency points (WAFL suspend)"},
	{"pmax-srp-full", "PowerMax pool (SRP) nearly full: writes wait for space"},
	{"pmax-pool", "PowerMax back end (pool) slow"},
}

var stateGames = []Scenario{
	{
		ID: "na-full-house", Title: "Full house", Level: "medium", Platforms: []string{"netapp"}, Minutes: 20,
		NoRoot: "the full aggregate is the one under the game VM's own LUN, which the NetApp step names; the cause and fix name it.",
		Story:  "\"Saving anything on {{vm}} has been slow for about an hour. Opening files is fine. Nobody added load, we checked.\"",
		Cause:  "na-aggr-full", Accept: []string{"na-suspend", "na-cp-time"}, Where: "backend",
		Fix: "Free space on the aggregate until it is under 85% (move a volume to another aggregate, delete old snapshots, or add disks), and keep autosize from filling it again.",
		Explain: "The aggregate under {{vm}}'s volume ({{na_aggr}}) is 94% full. With so little free space WAFL has to hunt for free blocks: each consistency point reads before it writes and runs long, so writes wait in WAFL suspends. " +
			"The disks and the CPU are not busier than usual; the missing free space is what makes each write slower.",
		Herrings: []string{"The node's CPU headroom is around 70%: higher than usual, but under its optimal point, and the time is not in the CPU."},
		Sim: append(vmSlow(14, 2),
			naLUN("lun_avg_write_latency", 12), naLUN("lun_avg_read_latency", 1),
			Rule{Metric: "qos_detail", Labels: map[string]string{"cluster": "{{na_cluster}}", "svm": "{{na_svm}}", "volume": "{{na_volume}}", "resource": "WAFL Suspend"}, Value: 9, Add: true},
			naAggr("aggr_space_used", 94e12), naAggr("aggr_space_total", 100e12),
			naNode("wafl_total_cp_util", 82),
			naNode("headroom_cpu_current_utilization", 70),
		),
		Clues: []Clue{
			whyTab("In the step \"Where ONTAP spends the time\", find the delay center with the most milliseconds.",
				"It is \"WAFL suspends (consistency points)\": writes wait for ONTAP to finish the last consistency point. Reads are normal: only writes wait.",
				"na-where", "Time spent here"),
			{Page: whyPage, Do: "Go to the step \"Inside the NetApp node\" and read the node {{na_node}}.",
				Look:  "\"Time in consistency points\" is high, but back-to-back CPs are few and the disks are not busy.",
				Means: "Consistency points take long without more writes coming in: something makes each CP slower.", Hop: "na-inside", Check: "Time in consistency points"},
			{Page: whyPage, Do: "Go to the step \"NetApp HA pair and aggregate space\" and read the aggregate {{na_aggr}}.",
				Look:  "\"Aggregate space used\" is past 90%.",
				Means: "Answer: the aggregate is nearly full, in the array's back end: WAFL hunts for free blocks and every CP runs long. Fix: free space until it is under 85%.", Hop: "na-ha", Check: "Aggregate space used"},
		},
	},
	{
		ID: "pm-last-track", Title: "The last free track", Level: "medium", Platforms: []string{"pmax"}, Minutes: 20,
		NoRoot: "the full SRP is the one under the game VM's own storage group, which the PowerMax step names; the cause and fix name it.",
		Story:  "\"Writes on {{vm}} have been slow for about an hour; reads are fine. The storage team says nothing is busy.\"",
		Cause:  "pmax-srp-full", Accept: []string{"pmax-write-pending"}, Where: "backend",
		Fix: "Free space in the SRP until it is under 90%: expire old snapshots, delete devices no host uses, run UNMAP on the datastores; stop new clones and migrations until then.",
		Explain: "The array's storage resource pool (SRP) is 96% full. Past 95% PowerMax stops allocating space ahead of the writes: each write to a track that is not allocated yet waits while the array finds space. " +
			"Nothing is busier than usual, and reads of data already written need no new space, so only writes slow down.",
		Herrings: []string{"Write pending in the array cache is up a little: it follows the slower writes, it is not near its limit."},
		Sim: append(vmSlow(9, 1.2), davg(8.5),
			pmGroup("write_response_time", 8),
			pmArray("srp_used_bytes", 96e13), pmArray("srp_capacity_bytes", 100e13),
			pmArray("array_percent_cache_wp", 28),
		),
		Clues: []Clue{
			whyTab("Find the step \"PowerMax storage group\" and compare its write and read response.",
				"Writes are slow, reads are normal: whatever it is, only writes wait.",
				"group", "Write response"),
			{Page: whyPage, Do: "Go down to the step \"PowerMax pool (back end)\" and read the SRP's checks.",
				Look:  "The pool's response time and the back-end directors are normal, but \"SRP space used\" is past 95%.",
				Means: "The pool is not slow, it is full.", Hop: "pool", Check: "SRP space used"},
			{Do: "Open the array's capacity (Capacity page, PowerMax) and look at the SRP.", Look: "It is nearly full, with little left before the reserved capacity.",
				Means: "Answer: the SRP is nearly full, in the array's back end: writes wait for space allocation. Fix: free space or add capacity."},
		},
	},
}
