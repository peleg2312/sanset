package gameday

import "slices"

// Dell PowerMax (Unisphere) and PowerFlex games. Each one shows a surface
// finding first (a limit, a busy director, a busy pool); the answer is what
// is behind it: which device or volume, or which of two things off is the
// real one (docs/gamedays.md).

func init() {
	catalogue = append(catalogue, pmaxPflexGames...)
	for _, c := range pmaxPflexCauses {
		if !slices.ContainsFunc(Causes, func(x Choice) bool { return x.Value == c.Value }) {
			Causes = append(Causes, c)
		}
	}
}

// The causes these games need in the player's list (added once).
var pmaxPflexCauses = []Choice{
	{"pmax-group-load", "PowerMax storage group's own workload grew"},
	{"pmax-read-miss", "PowerMax reads miss the cache and go to the drives"},
	{"pmax-write-pending", "PowerMax cache near its write-pending limit"},
	{"pmax-hot-device", "One PowerMax device far slower than the rest of its group"},
	{"pf-pool-load", "PowerFlex pool's workload grew"},
	{"pf-rebalance", "PowerFlex rebalancing data"},
	{"pf-sds-network", "PowerFlex SDS-to-SDS (mirror) network slow"},
	{"pf-disk", "One slow disk in the PowerFlex pool"},
}

// added: the rule's series is put in when the source has none.
func added(r Rule) Rule {
	r.Add = true
	return r
}

// PowerMax rules on the player's storage group, on one device and on the array.
func pmGroup(metric string, v float64) Rule {
	return Rule{Metric: "sanset_powermax_storage_group_" + metric, Labels: map[string]string{"array": "{{pmax_array}}", "id": "{{pmax_sg}}"}, Value: v}
}

func pmRootDev(metric string, v float64) Rule {
	return Rule{Metric: "sanset_powermax_device_" + metric, Labels: map[string]string{"array": "{{pmax_array}}", "device": "{{root}}"}, Value: v}
}

func pmArray(metric string, v float64) Rule {
	return Rule{Metric: "sanset_powermax_" + metric, Labels: map[string]string{"array": "{{pmax_array}}"}, Value: v}
}

// PowerFlex rules on the pool and on one volume.
func pfPool(metric string, v float64) Rule {
	return Rule{Metric: "sanset_powerflex_pool_" + metric, Labels: map[string]string{"system": "{{pf_system}}", "pool": "{{pf_pool}}"}, Value: v}
}

func pfVol(metric, vol string, v float64) Rule {
	return Rule{Metric: "sanset_powerflex_volume_" + metric, Labels: map[string]string{"system": "{{pf_system}}", "volume": vol}, Value: v}
}

// rootVMIOPS: the root's VM pushes this many IOPS (writes, reads).
func rootVMIOPS(w, r float64) []Rule {
	q := []string{`vm="{{root_vm}}"`}
	return []Rule{{Metric: "sanset_vm_write_iops", Query: q, Value: w}, {Metric: "sanset_vm_read_iops", Query: q, Value: r}}
}

const groupDevs = "/luns?group={{pmax_array}}/{{pmax_sg}}"

var pmaxPflexGames = []Scenario{
	{
		ID: "pm-greedy-device", Title: "The greedy device", Level: "medium", Platforms: []string{"pmax", "fc"}, Minutes: 20,
		Story: "\"{{vm}} has been stuck at the same low speed for about an hour. The app team swears they changed nothing.\"",
		Cause: "pmax-io-limit", Where: "array",
		Root: &Root{Kind: "sg-device", Ask: "Which device in the storage group uses up the limit?"},
		Fix:  "Move the busy device to a storage group of its own (with its own host I/O limit), so it stops eating the limit the group's devices share.",
		Explain: "The host I/O limit sits on the storage group, so every device in it shares one budget. One device of the group (another datastore, another VM) started a heavy job " +
			"and took most of the budget: PowerMax now delays the I/O of every device in the group, {{vm}}'s too. The limit is the mechanism; the device that uses it up is the root.",
		Herrings: []string{herringCRC},
		Sim: append(vmSlow(12, 9),
			added(pmGroup("host_io_limit_percent_time_exceeded", 46)), // no series for a group without a limit
			pmGroup("write_response_time", 10),
			pmGroup("read_response_time", 7),
			pmRootDev("io_rate", 24000),
			pmRootDev("host_mbs", 190),
			port("sanset_mds_port_crc_errors_total", "{{other_switch}}", "{{other_port}}", 5),
		),
		Clues: []Clue{
			whyTab("Find the step \"PowerMax storage group\" and read \"Time over its host I/O limit\".",
				"It is high: PowerMax holds the group's I/O back on purpose. But {{vm}} itself does what it always did, so something else in the group spends the budget.",
				"group", "host I/O limit"),
			{Page: groupDevs + "&sort=-iops", Do: "Click the storage group {{pmax_sg}} to open its devices, and sort them by IOPS.",
				Look:  "One device of the group does many times the IOPS of the others.",
				Means: "The limit is shared by the whole group, and that one device takes most of it.", API: "/api/luns?group={{pmax_array}}/{{pmax_sg}}&sort=-iops", Want: "{{root}}"},
			{Do: "Open that device and look at who uses it and since when.", Look: "Its VM's IOPS jumped when {{vm}} slowed down.",
				Means: "Answer: PowerMax host I/O limit on the storage group, root = the busy device in the same group. Fix: give it a group (and a limit) of its own."},
		},
	},
	{
		ID: "pm-loud-front", Title: "Loud at the front", Level: "hard", Platforms: []string{"pmax"}, Minutes: 25,
		Story: "\"{{vm}} and the VMs next to it have crawled for about an hour. Someone already opened a ticket to buy more array ports.\"",
		Cause: "pmax-group-load", Accept: []string{"pmax-fe-director"}, Where: "array", AcceptWhere: []string{"array-port"},
		Root: &Root{Kind: "sg-device", Ask: "Which device's workload is behind it?"},
		Fix:  "Find the job on the busy device (its VM) and stop it, move it off-hours or move the device to its own group and directors.",
		Explain: "The front-end director on {{vm}}'s paths is red, and that is what everyone sees first. But the director is busy because the storage group's own I/O tripled, " +
			"and almost all of the extra I/O is one device of the group. More ports would only move the queue: the root is the workload on that device.",
		Herrings: []string{"The front-end director is red: real, but a symptom. It is busy because the group's own I/O grew, so more ports would not help."},
		Sim: append(vmSlow(11, 8),
			pmGroup("write_response_time", 9),
			pmGroup("read_response_time", 6),
			pmGroup("host_ios", 90000),
			pmRootDev("io_rate", 60000),
			pmRootDev("host_mbs", 470),
			pmArray("fe_director_percent_busy", 91),
		),
		Clues: []Clue{
			whyTab("Find the step \"PowerMax front end\" and read the directors' \"Busy\".",
				"A director is past its limit. That explains the wait, not why: ask what fills it.", "fe", "Busy"),
			{Page: whyPage, Do: "Go down to the step \"PowerMax storage group\" and compare its \"IOPS\" with its normal.",
				Look:  "The group does several times its normal IOPS.",
				Means: "The group's own workload grew. The director is busy because of it, not the other way round.", Hop: "group", Check: "IOPS"},
			{Page: groupDevs + "&sort=-iops", Do: "Click the storage group {{pmax_sg}} to open its devices, and sort them by IOPS.",
				Look:  "One device does most of the group's I/O.",
				Means: "Answer: the storage group's own workload grew, in the array; root = that device. Fix: deal with the job on it, not with more ports.", API: "/api/luns?group={{pmax_array}}/{{pmax_sg}}&sort=-iops", Want: "{{root}}"},
		},
	},
	{
		ID: "pm-cold-reads", Title: "Cold reads", Level: "hard", Platforms: []string{"pmax"}, Minutes: 25,
		Story: "\"Reports on {{vm}} have taken three times longer for about an hour. Saving is as fast as ever.\"",
		Cause: "pmax-read-miss", Accept: []string{"pmax-group"}, Where: "backend",
		Root: &Root{Kind: "sg-device", Ask: "Which device's reads push the group out of cache?"},
		Fix:  "Find the job reading cold data on that device (a scan, a backup, a report) and run it off-hours or move it to its own group.",
		Explain: "Reads of the storage group now mostly miss the cache and wait for the drives. The group's IOPS did not grow, but one device of the group started reading huge amounts " +
			"of cold data in big blocks (a full scan or backup): it pushes everyone's hot data out of cache, so {{vm}}'s reads miss too. Write pending is a little high on the array, but under its limit: writes are fine.",
		Herrings: []string{"Cache write pending on the array is above its warning line: real, but well under the limit, and the VM's writes are as fast as ever."},
		Sim: []Rule{
			{Metric: "sanset_vm_read_latency_ms", Labels: map[string]string{"vm": "{{vm}}", "vc": "{{vc}}"}, Value: 14},
			pmGroup("read_response_time", 9),
			pmGroup("read_hit_percent", 24),
			pmGroup("read_miss_response_time", 7),
			pmRootDev("host_mbs", 2400),
			pmArray("array_percent_cache_wp", 58),
		},
		Clues: []Clue{
			whyTab("Read the VM's \"Read latency\" and \"Write latency\" in the first step.",
				"Only reads are slow. Writes land in the array's cache, reads may not: look at the cache.", "vm", "Read latency"),
			{Page: whyPage, Do: "Find the step \"PowerMax storage group\" and read \"Read cache hits\".",
				Look:  "The share of reads served from cache fell far under its normal.",
				Means: "Reads miss the cache and wait for the drives. Something pushes the group's data out of cache.", Hop: "group", Check: "Read cache hits"},
			{Page: groupDevs + "&sort=-mbps", Do: "Click the storage group {{pmax_sg}} to open its devices, and sort them by throughput (MB/s), not IOPS.",
				Look:  "One device reads many times more MB/s than the others, while the group's IOPS look normal.",
				Means: "Answer: reads miss the cache, in the array's back end; root = the device with the big scan. Fix: move that job off-hours or off the group.", API: "/api/luns?group={{pmax_array}}/{{pmax_sg}}&sort=-mbps", Want: "{{root}}"},
		},
	},
	{
		ID: "pm-full-cache", Title: "Nowhere to write", Level: "easy", Platforms: []string{"pmax"}, Minutes: 12,
		Story: "\"Saving anything on {{vm}} hangs for a second or two. Opening files is fine.\"",
		Cause: "pmax-write-pending", Accept: []string{"pmax-wp-limit", "pmax-group"}, Where: "backend", AcceptWhere: []string{"array"},
		Fix: "Find the storage group writing the most on the array now (a backup restore or a load job) and slow or move it; check the back end destages normally.",
		Explain: "The array's cache is almost full of writes not yet destaged. Near the write-pending limit PowerMax holds every new write back until it can destage, so writes are slow while reads, served as usual, are fine. " +
			"The front-end director is busier than usual but under its limit: it is not where the time goes.",
		Herrings: []string{"A front-end director at about 70% busy: above its warning line, under its limit, and reads through it are fast."},
		Sim: []Rule{
			{Metric: "sanset_vm_write_latency_ms", Labels: map[string]string{"vm": "{{vm}}", "vc": "{{vc}}"}, Value: 16},
			pmGroup("write_response_time", 14),
			pmArray("array_percent_cache_wp", 86),
			pmArray("fe_director_percent_busy", 70),
		},
		Clues: []Clue{
			whyTab("Compare the VM's \"Write latency\" with the step \"PowerMax storage group\".",
				"Writes are slow inside the array, reads are not. The time is spent in the array, only for writes.", "group", "Write response"),
			{Page: whyPage, Do: "Find the step \"PowerMax pool (back end)\" and read its rows.",
				Look:  "\"Cache write pending\" is past its limit line.",
				Means: "The cache is full of writes waiting to go to the drives, so new writes wait for room.", Hop: "pool", Check: "Cache write pending"},
			{Do: "Check the amber director on the front end.", Look: "Busier than usual, but under its limit, and reads through it are fast.",
				Means: "Answer: cache write pending near its limit, in the array. Fix: find and slow the group writing the most, and check the back end destages."},
		},
	},
	{
		ID: "pf-one-loud-volume", Title: "One loud volume", Level: "medium", Platforms: []string{"pflex"}, Minutes: 20,
		Story: "\"{{vm}} slowed down about an hour ago. A few other servers say the same.\"",
		Cause: "pf-pool-load", Accept: []string{"pf-volume"}, Where: "backend",
		Root: &Root{Kind: "pool-volume", Ask: "Which volume in the pool drives the extra load?"},
		Fix:  "Find the job on the busy volume (its VM) and slow it, move it off-hours, or move the volume to another pool (or give it a bandwidth/IOPS limit).",
		Explain: "PowerFlex spreads every volume over every disk of the pool, so they share the pool's disks and SDSs. One volume of the pool started a heavy write job: the pool's IOPS more than doubled, " +
			"and every volume in it, {{vm}}'s too, waits behind it. No rebuild, no slow disk: just load. The VM's CPU ready is a little high, but that is not where the time goes.",
		Herrings: []string{"The VM's CPU ready is a bit high (6%): it waits a little for CPU, but the volume itself answers slowly."},
		Sim: append(vmSlow(13, 9),
			pfVol("write_latency_ms", "{{pf_volume}}", 12),
			pfVol("read_latency_ms", "{{pf_volume}}", 8),
			pfPool("write_iops", 900000),
			pfVol("write_iops", "{{root}}", 420000),
			pfVol("read_iops", "{{root}}", 60000),
			Rule{Metric: "sanset_vm_cpu_ready_pct", Labels: map[string]string{"vm": "{{vm}}", "vc": "{{vc}}"}, Value: 6},
		),
		Clues: []Clue{
			whyTab("Read \"Write latency\" in the step \"PowerFlex volume\".",
				"The volume itself answers slowly: the time is spent inside PowerFlex, not in the VM.", "pf-volume", "Write latency"),
			{Page: whyPage, Do: "Find the step \"PowerFlex pool\" and read every row.",
				Look:  "No rebuild, no rebalance, but the pool's \"IOPS\" is far above its normal.",
				Means: "The pool is serving much more than usual, and every volume in it shares the same disks.", Hop: "pf-pool", Check: "IOPS"},
			{Page: "/luns?array={{pf_system}}&platform=powerflex&sort=-iops", Do: "Open the LUN list for PowerFlex system {{pf_system}} and sort by IOPS.",
				Look:  "One volume of the pool does far more IOPS than any other.",
				Means: "Answer: the PowerFlex pool's load grew, in the back end; root = that volume. Fix: deal with its job or move it.", API: "/api/luns?array={{pf_system}}&platform=powerflex&sort=-iops", Want: "{{root}}"},
		},
	},
	{
		ID: "pf-moving-day", Title: "Moving day", Level: "medium", Platforms: []string{"pflex"}, Minutes: 15,
		Story: "\"{{vm}} has been slow since the hardware team finished their work, about an hour ago.\"",
		Cause: "pf-rebalance", Where: "backend",
		Fix: "Let the rebalance finish, or lower the pool's rebalance I/O priority until a quiet hour.",
		Explain: "A node was added to the PowerFlex system, so PowerFlex moves data onto it to spread the pool evenly. That rebalance traffic shares the disks and network with the VMs. " +
			"The pool's IOPS is up too, which looks like a load problem, but no rebuild or new job is behind it: the moving data is.",
		Herrings: []string{"The pool's IOPS is above its normal: it looks like a load problem, but the rebalance is what is red."},
		Sim: append(vmSlow(10, 8),
			pfVol("write_latency_ms", "{{pf_volume}}", 9),
			pfVol("read_latency_ms", "{{pf_volume}}", 7),
			pfPool("rebalance_bytes_per_second", 260<<20),
			pfPool("write_iops", 900000),
		),
		Clues: []Clue{
			whyTab("Read \"Write latency\" in the step \"PowerFlex volume\".",
				"The volume itself is slow, so look inside PowerFlex.", "pf-volume", "Write latency"),
			{Page: whyPage, Do: "Find the step \"PowerFlex pool\" and read every row, not only the first amber one.",
				Look:  "\"IOPS\" is above normal, and \"Rebalance traffic\" is hundreds of MB/s.",
				Means: "PowerFlex is moving data between SDSs, and that traffic competes with the VMs. The IOPS rise comes with it.", Hop: "pf-pool", Check: "Rebalance"},
			{Do: "Ask what makes PowerFlex move data.", Look: "Nothing failed (no rebuild, all data protected): something was added.",
				Means: "Answer: PowerFlex rebalancing after a node or disk was added, in the back end. Fix: let it finish or lower its priority."},
		},
	},
	{
		ID: "pf-mirror", Title: "Mirror, mirror", Level: "hard", Platforms: []string{"pflex"}, Minutes: 20,
		Story: "\"Since the network maintenance window that ended about an hour ago, saving files on {{vm}} is slow. Reading is fine.\"",
		Cause: "pf-sds-network", Accept: []string{"pf-volume"}, Where: "backend",
		Fix: "Check the data network between the SDS nodes (drops, MTU mismatch, a port left at the wrong speed after the maintenance) and fix it.",
		Explain: "Every PowerFlex write goes to the primary SDS, which copies it to the secondary before it answers. Reads come from the primary alone. " +
			"Slow writes with normal reads, no rebuild, no rebalance and quiet disks leave one place: the SDS-to-SDS network. A small rebuild trickle is in the pool, but far too small to matter.",
		Herrings: []string{"A small rebuild trickle (a few MB/s) in the pool: real, but under the line where it competes with users."},
		Sim: []Rule{
			{Metric: "sanset_vm_write_latency_ms", Labels: map[string]string{"vm": "{{vm}}", "vc": "{{vc}}"}, Value: 15},
			pfVol("write_latency_ms", "{{pf_volume}}", 14),
			pfPool("rebuild_bytes_per_second", 6<<20),
		},
		Clues: []Clue{
			whyTab("Read \"Write latency\" and \"Read latency\" in the step \"PowerFlex volume\".",
				"Writes are slow, reads are normal: the volume is slow only for writes.", "pf-volume", "Write latency"),
			{Page: whyPage, Do: "Find the steps \"PowerFlex pool\" and \"PowerFlex disks\".",
				Look:  "Rebuild traffic is a few MB/s (under its line), no rebalance, all data protected, and no disk is slow.",
				Means: "The pool and its disks are not the limit. What does a write do that a read does not?"},
			{Do: "Think about the PowerFlex write path.", Look: "A write is copied from the primary SDS to the secondary before it is acknowledged; a read is not.",
				Means: "Answer: the SDS-to-SDS (mirror) network, in the back end. Fix: check the network between the SDS nodes."},
		},
	},
}
