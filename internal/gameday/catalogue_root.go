package gameday

import (
	"slices"
	"time"
)

// Games whose answer is an exact root: which LUN, VM or device among the
// ones that share the test VM's volume, host, storage group or pool. The
// player must name it, not only the kind of problem (Root, docs/gamedays.md).

func init() {
	catalogue = append(catalogue, rootGames...)
}

var rootGames = []Scenario{
	{
		ID: "shared-limit", Title: "The shared limit", Level: "hard", Platforms: []string{"netapp"}, Minutes: 25,
		Story: "\"{{vm}} has been slow for about an hour. Its own load did not change at all.\"",
		Cause: "na-throttle", Accept: []string{"na-neighbour", "na-lun-load"}, Where: "array",
		Root: &Root{Kind: "volume-lun", Ask: "Which LUN in the volume uses up the shared limit, and which VM on it?"},
		Fix:  "Give the busy LUN its own QoS policy (or move it to its own volume), so it stops eating the limit the volume's LUNs share.",
		Explain: "The QoS policy pg_vol_shared sits on the volume {{na_volume}} (max 20,000 IOPS), so all its LUNs share one limit. {{root_vm}}, on another LUN in the volume ({{root}}), " +
			"started pushing about 9k IOPS more than usual and used up the shared limit: ONTAP now throttles every LUN in the volume, {{vm}}'s too. " +
			"Naming the QoS policy is half the answer; the root is the LUN, and the VM, that use it up.",
		Herrings: []string{herringCRC},
		Spread:   []Spread{{Scope: SpreadLUNSiblings, Factor: 0.9}},
		Sim: slices.Concat(vmSlow(19, 13), []Rule{
			naLUN("lun_avg_write_latency", 18), naLUN("lun_avg_read_latency", 12),
			{Metric: "qos_detail", Labels: map[string]string{"cluster": "{{na_cluster}}", "svm": "{{na_svm}}", "volume": "{{na_volume}}", "resource": "throttle"}, Value: 16, Add: true},
			davg(18),
			herring(port("sanset_mds_port_crc_errors_total", "{{other_switch}}", "{{other_port}}", 5), -3*time.Hour),
			// the policy on the volume (no lun label: a volume workload), as Harvest's QoS templates show it;
			// it was there for days (From): the load rose into it, nobody set it now. Its max (20k) is about what the
			// volume serves with the root's load added, so the volume reads at its limit (not over it) and stays the sum of its LUNs.
			{Metric: "qos_workload_labels", Labels: map[string]string{"cluster": "{{na_cluster}}", "svm": "{{na_svm}}", "volume": "{{na_volume}}", "policy_group": "pg_vol_shared"}, Value: 1, Add: true, From: -7 * 24 * time.Hour},
			{Metric: "qos_policy_fixed_labels", Labels: map[string]string{"cluster": "{{na_cluster}}", "policy_group": "pg_vol_shared", "max_throughput": "20000IOPS"}, Value: 1, Add: true, From: -7 * 24 * time.Hour},
			{Metric: "qos_policy_fixed_max_throughput_iops", Labels: map[string]string{"cluster": "{{na_cluster}}", "policy_group": "pg_vol_shared"}, Value: 20000, Add: true, From: -7 * 24 * time.Hour},
		},
			rootLoad(3100, 6100, 8),
			vmVolLatency(17, 18, 12),
		),
		Clues: []Clue{
			whyTab("In the step \"Where ONTAP spends the time\", find the delay center with the most milliseconds.",
				"It is \"QoS limit (throttle)\": ONTAP holds the I/O back on purpose. But this VM's own load did not change, so ask who else is under the same limit.",
				"na-where", "Time spent here"),
			{Page: "/luns?q={{na_volume}}&sort=-iops", Do: "Open the LUN list, search for the volume {{na_volume}} and sort by IOPS (the LUNs in the same volume share its QoS limit).",
				Look:  "One LUN of the volume does many times the IOPS of the others.",
				Means: "That LUN uses up the limit the volume's LUNs share, so ONTAP throttles them all.", API: "/api/luns?q={{na_volume}}&sort=-iops", Want: "{{root}}"},
			rootVMClue("One VM on that LUN jumped by about 9k IOPS when {{vm}} slowed down; the volume page's \"QoS use\" reads at its max.",
				"Answer: QoS throttle in the array (the volume's shared policy); root = the busy LUN in the same volume and the VM behind it. Fix: give it its own policy or volume."),
		},
	},
}
