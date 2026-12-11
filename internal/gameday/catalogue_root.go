package gameday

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
		Root: &Root{Kind: "volume-lun", Ask: "Which LUN in the volume uses up the limit?"},
		Fix:  "Give the busy LUN its own QoS policy (or move it to its own volume), so it stops eating the limit the volume's LUNs share.",
		Explain: "The QoS policy sits on the volume, so all its LUNs share one limit. One LUN in the volume (another datastore) started pushing far more I/O than usual " +
			"and used up the shared limit: ONTAP now throttles every LUN in the volume, {{vm}}'s too. Naming the QoS policy is half the answer; the root is the LUN that uses it up.",
		Herrings: []string{herringCRC},
		Sim: append(vmSlow(19, 13),
			naLUN("lun_avg_write_latency", 18), naLUN("lun_avg_read_latency", 12),
			Rule{Metric: "qos_detail", Labels: map[string]string{"cluster": "{{na_cluster}}", "svm": "{{na_svm}}", "volume": "{{na_volume}}", "resource": "throttle"}, Value: 16, Add: true},
			Rule{Metric: "lun_total_ops", Labels: map[string]string{"cluster": "{{na_cluster}}", "volume": "{{na_volume}}", "lun": "{{root}}"}, Value: 9200},
			Rule{Metric: "lun_write_ops", Labels: map[string]string{"cluster": "{{na_cluster}}", "volume": "{{na_volume}}", "lun": "{{root}}"}, Value: 6100},
			Rule{Metric: "lun_read_ops", Labels: map[string]string{"cluster": "{{na_cluster}}", "volume": "{{na_volume}}", "lun": "{{root}}"}, Value: 3100},
			Rule{Metric: "sanset_vm_write_iops", Labels: map[string]string{"vm": "{{root_vm}}", "vc": "{{root_vc}}"}, Value: 6000},
			Rule{Metric: "sanset_vm_read_iops", Labels: map[string]string{"vm": "{{root_vm}}", "vc": "{{root_vc}}"}, Value: 3000},
			port("sanset_mds_port_crc_errors_total", "{{other_switch}}", "{{other_port}}", 5),
		),
		Clues: []Clue{
			whyTab("In the step \"Where ONTAP spends the time\", find the delay center with the most milliseconds.",
				"It is \"QoS limit (throttle)\": ONTAP holds the I/O back on purpose. But this VM's own load did not change, so ask who else is under the same limit.",
				"na-where", "Time spent here"),
			{Page: "/luns?q={{na_volume}}&sort=-iops", Do: "Open the LUN list, search for the volume {{na_volume}} and sort by IOPS (the LUNs in the same volume share its QoS limit).",
				Look:  "One LUN of the volume does many times the IOPS of the others.",
				Means: "That LUN uses up the limit the volume's LUNs share, so ONTAP throttles them all.", API: "/api/luns?q={{na_volume}}&sort=-iops", Want: "{{root}}"},
			{Do: "Check who uses that LUN and since when.", Look: "Its VM's IOPS jumped at the time {{vm}} slowed down.",
				Means: "Answer: QoS throttle in the array, root = the busy LUN in the same volume. Fix: give it its own policy or volume."},
		},
	},
}
