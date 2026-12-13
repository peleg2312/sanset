package gameday

import (
	"slices"
	"strings"
	"time"
)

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
	{"pmax-hot-device", "One PowerMax device far slower than the rest of its group (its latency, not its load)"},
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

func pmArray(metric string, v float64) Rule {
	return Rule{Metric: "sanset_powermax_" + metric, Labels: map[string]string{"array": "{{pmax_array}}"}, Value: v}
}

// pmDir: a front-end director on the VM's paths (dir is pmax_dir_1 or pmax_dir_2).
func pmDir(metric, dir string, v float64, plus bool) Rule {
	return Rule{Metric: "sanset_powermax_fe_director_" + metric, Labels: map[string]string{"array": "{{pmax_array}}", "id": "{{" + dir + "}}"}, Value: v, Plus: plus}
}

// pmRootGroup: a rule on the root storage group (root kind array-sg), added to its usual number.
func pmRootGroup(metric string, v float64) Rule {
	return plusRule("sanset_powermax_storage_group_"+metric, map[string]string{"array": "{{pmax_array}}", "id": "{{root}}"}, v)
}

// PowerFlex rules on the pool and on one volume.
func pfPool(metric string, v float64) Rule {
	return Rule{Metric: "sanset_powerflex_pool_" + metric, Labels: map[string]string{"system": "{{pf_system}}", "pool": "{{pf_pool}}"}, Value: v}
}

func pfVol(metric, vol string, v float64) Rule {
	return Rule{Metric: "sanset_powerflex_volume_" + metric, Labels: map[string]string{"system": "{{pf_system}}", "volume": vol}, Value: v}
}

// vmFlatIOPS holds the game VM's IOPS flat (a ceiling): r reads and w
// writes a second of kb KB each, by label and query.
func vmFlatIOPS(r, w, kb float64) []Rule {
	l := map[string]string{"vm": "{{vm}}", "vc": "{{vc}}"}
	q := []string{`vm="{{vm}}"`}
	return []Rule{
		{Metric: "sanset_vm_read_iops", Query: q, Labels: l, Value: r},
		{Metric: "sanset_vm_write_iops", Query: q, Labels: l, Value: w},
		{Metric: "sanset_vm_read_kbps", Query: q, Labels: l, Value: r * kb},
		{Metric: "sanset_vm_write_kbps", Query: q, Labels: l, Value: w * kb},
	}
}

// of sizes rules to a usual number read at the start (Rule.Of): their
// values become multiples of the var. of("pmax_sg_iops", rootLoad(0.2, 0.3, 16))
// is a load of half the group's usual IOPS, 16 KB each.
func of(v string, rules []Rule) []Rule {
	out := slices.Clone(rules)
	for i := range out {
		if out[i].Factor == 0 {
			out[i].Of = v
		}
	}
	return out
}

// sgOf is a storage group rule sized to the group's usual IOPS.
func sgOf(metric string, x float64) Rule {
	r := pmGroup(metric, x)
	r.Of = "pmax_sg_iops"
	return r
}

// pmCeiling: a host I/O limit at x times the group's usual IOPS, set at the
// start, and the group held flat just under it (reads + writes = total, MB/s
// down in step), over the limit most of the time; the game VM's IOPS flat at
// the same share of its usual (16 KB each).
func pmCeiling(x float64) []Rule {
	g := map[string]string{"array": "{{pmax_array}}", "id": "{{pmax_sg}}"}
	return slices.Concat([]Rule{
		{Metric: "sanset_powermax_sg_host_io_limit_iops", Labels: map[string]string{"array": "{{pmax_array}}", "sg": "{{pmax_sg}}"}, Value: x, Of: "pmax_sg_iops", Add: true},
		sgOf("host_ios", x*0.995), sgOf("host_reads", x*0.6), sgOf("host_writes", x*0.395),
		{Metric: "sanset_powermax_storage_group_host_mbs", Labels: g, Factor: x},
		{Metric: "sanset_powermax_storage_group_mb_read", Labels: g, Factor: x},
		{Metric: "sanset_powermax_storage_group_mb_written", Labels: g, Factor: x},
		added(pmGroup("host_io_limit_percent_time_exceeded", 88)), // Unisphere sends no series for a group without a limit
		pmGroup("write_response_time", 9),
		pmGroup("read_response_time", 6),
	}, of("vm_iops", vmFlatIOPS(x*0.6, x*0.4, 16)))
}

// from gives a rule its own start (a herring that began before the cause).
func from(r Rule, d time.Duration) Rule {
	r.From = d
	return r
}

// withoutGroup drops the storage group rules of a load (rootLoad), for a
// game that sets the group's numbers itself (a group held at its limit).
func withoutGroup(rules []Rule) []Rule {
	return slices.DeleteFunc(rules, func(r Rule) bool { return strings.HasPrefix(r.Metric, "sanset_powermax_storage_group_") })
}

const (
	groupDevs = "/luns?group={{pmax_array}}/{{pmax_sg}}"
	groupVMs  = "/vms?group={{pmax_array}}/{{pmax_sg}}"
)

var pmaxPflexGames = []Scenario{
	{
		ID: "pm-greedy-device", Title: "The greedy device", Level: "medium", Platforms: []string{"pmax", "fc"}, Minutes: 20,
		Story: "\"{{vm}} has been stuck at the same low speed for about an hour. The app team swears they changed nothing.\"",
		Cause: "pmax-io-limit", AcceptFull: []string{"pmax-group-load"}, Where: "array",
		Root: &Root{Kind: "sg-device", Ask: "Which device in the storage group uses up its host I/O limit, and which VM on it?"},
		Fix:  "Move that device to a storage group of its own, with a host I/O limit of its own.",
		Explain: "The host I/O limit sits on the storage group, so every device in it shares one budget. One device of the group (another datastore) started a heavy job: " +
			"its VM sends about half the group's usual IOPS on top, which takes the group up to the limit set long ago, and PowerMax now holds back the I/O of every device in the group, {{vm}}'s too. " +
			"The limit is the mechanism; the device and the VM on it that use it up are the root.",
		Herrings: []string{herringCRC},
		Spread:   []Spread{{Scope: SpreadSG, Factor: 0.8}},
		Sim: slices.Concat(vmSlow(12, 9), []Rule{davg(11)},
			withoutGroup(of("pmax_sg_iops", rootLoad(0.2, 0.3, 16))),
			[]Rule{
				// the limit, set long ago a quarter over the group's usual load, and the group held just under it
				{Metric: "sanset_powermax_sg_host_io_limit_iops", Labels: map[string]string{"array": "{{pmax_array}}", "sg": "{{pmax_sg}}"}, Value: 1.25, Of: "pmax_sg_iops", Add: true, From: -8 * 24 * time.Hour},
				sgOf("host_ios", 1.245), sgOf("host_reads", 0.62), sgOf("host_writes", 0.625),
				// MB/s up by the device's (16 KB a write or read)
				{Metric: "sanset_powermax_storage_group_host_mbs", Labels: map[string]string{"array": "{{pmax_array}}", "id": "{{pmax_sg}}"}, Value: 0.5 * 16 / 1024, Of: "pmax_sg_iops", Plus: true},
				added(pmGroup("host_io_limit_percent_time_exceeded", 62)), // no series for a group without a limit
				pmGroup("write_response_time", 10),
				pmGroup("read_response_time", 7),
				from(port("sanset_mds_port_crc_errors_total", "{{other_switch}}", "{{other_port}}", 5), -2*time.Hour),
			}),
		Clues: []Clue{
			whyTab("Find the step \"PowerMax storage group\" and read \"Load against its host I/O limit\" (in Detective: \"Host I/O limit\" next to the group's \"IOPS\").",
				"The group runs right at its limit (the note gives both numbers): PowerMax holds its I/O back on purpose. But {{vm}} itself does what it always did, so something else in the group spends the budget.",
				"group", "Load against its host I/O limit"),
			{Page: groupDevs + "&sort=-iops", Do: "Click the storage group {{pmax_sg}} to open its devices, and sort them by IOPS (or read \"IOPS vs normal\").",
				Look:  "One device of the group does many times its normal IOPS, far more than any other.",
				Means: "The limit is shared by the whole group, and that one device takes most of it.", API: "/api/luns?group={{pmax_array}}/{{pmax_sg}}&sort=-iops", Want: "{{root}}"},
			{Page: groupVMs + "&sort=-iops", Do: "Open the VM list of the storage group (the VMs on its devices) and sort by IOPS.",
				Look:  "One VM, on that device, sends thousands of IOPS more than an hour ago.",
				Means: "Answer: PowerMax host I/O limit on the storage group, in the array; root = the busy device and the VM on it. Fix: give the device a group (and a limit) of its own.",
				API:   "/api/vms?group={{pmax_array}}/{{pmax_sg}}&sort=-iops", Want: "{{root_vm}}"},
		},
	},
	{
		ID: "pm-loud-front", Title: "Loud at the front", Level: "hard", Platforms: []string{"pmax"}, Minutes: 25,
		Story: "\"{{vm}} and the VMs next to it have crawled for about an hour. Someone already opened a ticket to buy more array ports.\"",
		Cause: "pmax-group-load", AcceptFull: []string{"pmax-fe-director"}, Accept: []string{"pmax-hot-device"}, Where: "array", AcceptWhere: []string{"array-port"}, // one device drives the load: "hot device" reads close
		Root: &Root{Kind: "sg-device", Ask: "Which device's workload fills the directors, and which VM sends it?"},
		Fix:  "Find the job on the busy device (its VM) and stop it, move it off-hours, or move the device to its own group and directors.",
		Explain: "The front-end directors on {{vm}}'s paths are red, and that is what everyone sees first. But they are busy because the storage group's own I/O grew many times over, " +
			"and almost all of the extra I/O is one device of the group: more than twice the group's usual IOPS in small (about 3 KB) I/Os from one VM. More ports would only move the queue: the root is the workload on that device.",
		Herrings: []string{"The front-end directors are red: real, but a symptom. They are busy because the group's own I/O grew, so more ports would not help."},
		Spread:   []Spread{{Scope: SpreadSG, Factor: 0.7}},
		Sim: slices.Concat(vmSlow(11, 8), []Rule{davg(10)},
			of("pmax_sg_iops", rootLoad(1.0, 1.4, 3)),
			[]Rule{
				pmGroup("write_response_time", 9),
				pmGroup("read_response_time", 6),
				// the directors on the VM's paths carry the extra I/O, half each
				pmDir("percent_busy", "pmax_dir_1", 91, false), pmDir("percent_busy", "pmax_dir_2", 88, false),
			},
			of("pmax_sg_iops", []Rule{
				pmDir("host_ios", "pmax_dir_1", 1.2, true), pmDir("host_ios", "pmax_dir_2", 1.2, true),
				pmDir("host_mbs", "pmax_dir_1", 1.2*3/1024, true), pmDir("host_mbs", "pmax_dir_2", 1.2*3/1024, true),
			})),
		Clues: []Clue{
			whyTab("Find the step \"PowerMax front end\" and read the directors' \"Busy\".",
				"A director is past its limit. That explains the wait, not why: ask what fills it.", "fe", "Busy"),
			{Page: whyPage, Do: "Go down to the step \"PowerMax storage group\" and compare its \"IOPS\" with its normal.",
				Look:  "The group does many times its normal IOPS.",
				Means: "The group's own workload grew. The directors are busy because of it, not the other way round.", Hop: "group", Check: "IOPS"},
			{Page: groupDevs + "&sort=-iops", Do: "Click the storage group {{pmax_sg}} to open its devices, and sort them by IOPS.",
				Look:  "One device does most of the group's I/O, at a few KB per I/O (IOPS against MB/s).",
				Means: "That device's workload fills the directors.", API: "/api/luns?group={{pmax_array}}/{{pmax_sg}}&sort=-iops", Want: "{{root}}"},
			{Page: groupVMs + "&sort=-iops", Do: "Open the VM list of the storage group and sort by IOPS.",
				Look:  "One VM on that device sends far more IOPS than any other, in small I/Os.",
				Means: "Answer: the storage group's own workload grew, in the array; root = that device and its VM. Fix: deal with the job on it, not with more ports.",
				API:   "/api/vms?group={{pmax_array}}/{{pmax_sg}}&sort=-iops", Want: "{{root_vm}}"},
		},
	},
	{
		ID: "pm-cold-reads", Title: "Cold reads", Level: "hard", Platforms: []string{"pmax"}, Minutes: 25,
		Story: "\"Reports on {{vm}} have taken three times longer for about an hour. Saving is as fast as ever.\"",
		Cause: "pmax-read-miss", Accept: []string{"pmax-group"}, Where: "backend", AcceptWhere: []string{"array"},
		Root: &Root{Kind: "sg-device", Ask: "Which device's reads push the group out of cache, and which VM runs them?"},
		Fix:  "Find the job reading cold data on that device (a scan, a backup, a big export) and run it off-hours or move it to its own group.",
		Explain: "Reads of the storage group now mostly miss the cache and wait for the drives, so the back end works harder (busier back-end directors). " +
			"The group's IOPS grew only a little, but one device of the group started reading about 500 MB/s of cold data in big blocks (a full scan or backup): " +
			"it pushes everyone's hot data out of cache, so {{vm}}'s reads miss too. Write pending is a little high on the array, but it was so before and is under its limit: writes are fine.",
		Herrings: []string{"Cache write pending on the array is above its warning line: real, but it was so before the reports slowed, it is under the limit, and the VM's writes are as fast as ever."},
		Sim: slices.Concat(vmSlowR(14), []Rule{davg(9)},
			rootLoad(2000, 0, 256),
			[]Rule{
				pmGroup("read_response_time", 9),
				pmGroup("read_hit_percent", 24),
				pmGroup("read_miss_response_time", 7),
				// the misses go to the drives: the back end works harder
				pmArray("be_director_percent_busy", 68),
				from(pmArray("array_percent_cache_wp", 58), -2*time.Hour),
			}),
		Clues: []Clue{
			whyTab("Read the VM's \"Read latency\" and \"Write latency\" in the first step.",
				"Only reads are slow. Writes land in the array's cache, reads may not: look at the cache.", "vm", "Read latency"),
			{Page: whyPage, Do: "Find the step \"PowerMax storage group\" and read \"Read cache hits\".",
				Look:  "The share of reads served from cache fell far under its normal.",
				Means: "Reads miss the cache and wait for the drives. Something pushes the group's data out of cache.", Hop: "group", Check: "Read cache hits"},
			{Page: groupDevs + "&sort=-mbps", Do: "Click the storage group {{pmax_sg}} to open its devices, and sort them by throughput (MB/s), not IOPS.",
				Look:  "One device reads hundreds of MB/s, many times its normal, in big I/Os (MB/s against IOPS).",
				Means: "That device's big reads fill the cache with cold data.", API: "/api/luns?group={{pmax_array}}/{{pmax_sg}}&sort=-mbps", Want: "{{root}}"},
			{Page: groupVMs + "&sort=-mbps", Do: "Open the VM list of the storage group and sort by throughput.",
				Look:  "One VM on that device reads hundreds of MB/s since about an hour ago.",
				Means: "Answer: reads miss the cache, in the array's back end; root = the device with the big scan and its VM. Fix: move that job off-hours or off the group.",
				API:   "/api/vms?group={{pmax_array}}/{{pmax_sg}}&sort=-mbps", Want: "{{root_vm}}"},
		},
	},
	{
		ID: "pm-full-cache", Title: "Nowhere to write", Level: "medium", Platforms: []string{"pmax"}, Minutes: 15,
		Story: "\"Saving anything on {{vm}} hangs for a second or two. Opening files is fine.\"",
		Cause: "pmax-write-pending", Accept: []string{"pmax-wp-limit", "pmax-group"}, Where: "backend", AcceptWhere: []string{"array"},
		Root: &Root{Kind: "array-sg", Ask: "Which storage group fills the array's cache with writes?"},
		Fix:  "Slow or move the job of the storage group writing the most on the array now (a restore or a load job), and check the back end destages normally.",
		Explain: "The array's cache is almost full of writes not yet destaged: another storage group on the array started writing tens of thousands of large writes per second " +
			"(a restore or a bulk load), many times its normal. Near the write-pending limit PowerMax holds every new write back until it can destage, so writes of every group slow down " +
			"while reads, served as usual, are fine. The front-end director is busier than usual but under its limit, and it was so before: it is not where the time goes.",
		Herrings: []string{"A front-end director at about 70% busy: above its warning line, under its limit, busy before the slowdown, and reads through it are fast."},
		Spread:   []Spread{{Scope: SpreadArray, Factor: 0.5}},
		Sim: slices.Concat(vmSlowW(16), []Rule{davg(15)},
			[]Rule{
				pmGroup("write_response_time", 14),
				pmArray("array_percent_cache_wp", 86),
				{Metric: "sanset_powermax_array_system_wp_events", Labels: map[string]string{"array": "{{pmax_array}}"}, Value: 6, Add: true},
				// the writer: 30k writes of 64 KB on top of its usual load, at every level
				pmRootGroup("host_writes", 30000), pmRootGroup("host_ios", 30000),
				pmRootGroup("host_mbs", 1875), pmRootGroup("mb_written", 1875),
				plusRule("sanset_powermax_srp_host_ios", map[string]string{"array": "{{pmax_array}}"}, 30000),
				plusRule("sanset_powermax_srp_host_mbs", map[string]string{"array": "{{pmax_array}}"}, 1875),
				{Metric: "sanset_powermax_storage_group_write_response_time", Labels: map[string]string{"array": "{{pmax_array}}", "id": "{{root}}"}, Value: 9},
				from(pmDir("percent_busy", "pmax_dir_1", 70, false), -90*time.Minute),
			}),
		Clues: []Clue{
			whyTab("Compare the VM's \"Write latency\" with the step \"PowerMax storage group\".",
				"Writes are slow inside the array, reads are not. The time is spent in the array, only for writes.", "group", "Write response"),
			{Page: whyPage, Do: "Find the step \"PowerMax pool (back end)\" and read its rows.",
				Look:  "\"Cache write pending\" is past its limit line, and the array hit its write-pending limit several times.",
				Means: "The cache is full of writes waiting to go to the drives, so new writes wait for room. Who writes so much?", Hop: "pool", Check: "Cache write pending"},
			{Page: "/o/pmax-srp?array={{pmax_array}}", Do: "Open the array's pool (SRP) page from that step and read the table \"Storage groups, busiest first\": \"Writes vs normal\" and \"Write MB/s vs normal\".",
				Look:  "One group, not this VM's, writes many times its normal, close to 2 GB/s.",
				Means: "Answer: cache write pending near its limit, in the array's back end; root = the group that floods it. Fix: slow or move that group's job, and check the back end destages."},
		},
	},
	{
		ID: "pf-one-loud-volume", Title: "One loud volume", Level: "medium", Platforms: []string{"pflex"}, Minutes: 20,
		Story: "\"{{vm}} slowed down about an hour ago. A few other servers say the same.\"",
		Cause: "pf-pool-load", Accept: []string{"pf-volume"}, Where: "backend",
		Root: &Root{Kind: "pool-volume", Ask: "Which volume in the pool drives the extra load, and which VM on it?"},
		Fix:  "Find the job on the busy volume (its VM) and slow it, move it off-hours, or move the volume to another pool (or give it a bandwidth/IOPS limit).",
		Explain: "PowerFlex spreads every volume over every disk of the pool, so they share the pool's disks and SDSs. One volume of the pool started a heavy write job " +
			"(16 KB writes, twice what the whole pool usually writes): the pool's writes went to about three times their normal, and every volume in it, {{vm}}'s too, waits behind it. " +
			"No rebuild, no slow disk: just load. The VM's CPU ready is a little high, but it was so before and it is not where the time goes.",
		Herrings: []string{"The VM's CPU ready is a bit high (6%), since before the slowdown: it waits a little for CPU, but the volume itself answers slowly."},
		Spread:   []Spread{{Scope: SpreadPool, Factor: 0.6}},
		Sim: slices.Concat(vmSlow(13, 9), []Rule{davg(12)},
			of("pf_pool_wiops", rootLoad(0.25, 2.0, 16)),
			[]Rule{
				pfVol("write_latency_ms", "{{pf_volume}}", 12),
				pfVol("read_latency_ms", "{{pf_volume}}", 8),
				// the pool's disks are where the time goes: every SDS's slowest disk waits
				{Metric: "sanset_powerflex_sds_disk_write_latency_ms", Labels: map[string]string{"system": "{{pf_system}}", "pool": "{{pf_pool}}"}, Value: 6.5, Jitter: 0.15},
				{Metric: "sanset_powerflex_sds_disk_read_latency_ms", Labels: map[string]string{"system": "{{pf_system}}", "pool": "{{pf_pool}}"}, Value: 4.5, Jitter: 0.15},
				from(Rule{Metric: "sanset_vm_cpu_ready_pct", Labels: map[string]string{"vm": "{{vm}}", "vc": "{{vc}}"}, Value: 6}, -2*time.Hour),
			}),
		Clues: []Clue{
			whyTab("Read \"Write latency\" in the step \"PowerFlex volume\".",
				"The volume itself answers slowly: the time is spent inside PowerFlex, not in the VM.", "pf-volume", "Write latency"),
			{Page: whyPage, Do: "Find the step \"PowerFlex pool\" and read every row.",
				Look:  "No rebuild, no rebalance, but the pool's \"IOPS\" is about three times its normal.",
				Means: "The pool is serving much more than usual, and every volume in it shares the same disks.", Hop: "pf-pool", Check: "IOPS"},
			{Page: "/luns?array={{pf_system}}&platform=powerflex&sort=-iops", Do: "Open the LUN list for PowerFlex system {{pf_system}} and sort by IOPS.",
				Look:  "One volume of the pool does far more IOPS than any other, at 16 KB per write.",
				Means: "That volume carries the extra load.", API: "/api/luns?array={{pf_system}}&platform=powerflex&sort=-iops", Want: "{{root}}"},
			{Do: "Open that volume's page and read its VMs (the VMs tab), or the VM list sorted by IOPS.",
				Look:  "One VM on it writes far more than before, since about an hour ago.",
				Means: "Answer: the PowerFlex pool's load grew, in the back end; root = that volume and its VM. Fix: deal with its job or move it."},
		},
	},
	{
		ID: "pf-moving-day", Title: "Moving day", Level: "easy", Platforms: []string{"pflex"}, Minutes: 10,
		Story: "\"{{vm}} has been slow since the hardware team finished their work, about an hour ago.\"",
		Cause: "pf-rebalance", Where: "backend",
		Root: &Root{Kind: "sds", Ask: "Which SDS joined the protection domain, the one the data moves to?"},
		Fix:  "Let the rebalance finish, or lower the pool's rebalance I/O priority until a quiet hour.",
		Explain: "A node (SDS) was added to the protection domain, so PowerFlex moves data onto it to spread the pool evenly. That rebalance traffic, most of it into the new SDS, " +
			"shares the disks and network with the VMs. The VMs' own load is as usual: the moving data is what slows them.",
		Herrings: []string{herringCRC},
		Spread:   []Spread{{Scope: SpreadPool, Factor: 0.6}},
		Changes: []ChangeRow{{At: 0, Kind: "powerflex", Action: "added", Object: "SDS {{root}}",
			Detail: "SDS {{root}} added to the protection domain of pool {{pf_pool}} on {{pf_system}}; rebalance started", Refs: []string{"pflex:{{pf_system}}/{{pf_volume}}", "lun:{{naa}}"}}},
		Sim: slices.Concat(vmSlow(10, 8), []Rule{davg(9)},
			[]Rule{
				pfVol("write_latency_ms", "{{pf_volume}}", 9),
				pfVol("read_latency_ms", "{{pf_volume}}", 7),
				pfPool("rebalance_bytes_per_second", 280<<20),
				from(port("sanset_mds_port_crc_errors_total", "{{other_switch}}", "{{other_port}}", 4), -3*time.Hour),
			},
			// most of the moving data goes to the new SDS, a little from each of the others (5 peers: 280 MB/s)
			rootAndPeers("sanset_powerflex_sds_rebalance_bytes_per_second", "sds", map[string]string{"system": "{{pf_system}}", "pool": "{{pf_pool}}"}, 200<<20, 16<<20)),
		Clues: []Clue{
			whyTab("Read \"Write latency\" in the step \"PowerFlex volume\".",
				"The volume itself is slow, so look inside PowerFlex.", "pf-volume", "Write latency"),
			{Page: whyPage, Do: "Find the step \"PowerFlex pool\" and read every row, not only the first amber one.",
				Look:  "\"Rebalance traffic\" is hundreds of MB/s; no rebuild, all data protected.",
				Means: "PowerFlex is moving data between SDSs, and that traffic competes with the VMs. Nothing failed: something was added.", Hop: "pf-pool", Check: "Rebalance"},
			{Page: whyPage, Do: "Go down to the step \"PowerFlex disks\" (one row per SDS) and read \"Rebalance traffic on this SDS\"; then the VM's \"Changes, 24 h\".",
				Look:  "One SDS takes most of the moving data, and a change row says when it joined.",
				Means: "Answer: PowerFlex rebalancing after an SDS was added, in the back end; root = the new SDS. Fix: let it finish or lower its priority.", Hop: "pf-disk", Check: "Rebalance traffic on this SDS"},
		},
	},
	{
		ID: "pf-mirror", Title: "Mirror, mirror", Level: "hard", Platforms: []string{"pflex"}, Minutes: 20,
		Story: "\"Since the network maintenance window that ended about an hour ago, saving files on {{vm}} is slow. Reading is fine.\"",
		Cause: "pf-sds-network", Accept: []string{"pf-volume"}, Where: "ipnet", AcceptWhere: []string{"backend"},
		NoRoot: "The PowerFlex gateway reports no per-SDS network numbers (SDS-to-SDS traffic, NIC speed, MTU, drops), so the link cannot be named from SANset: " +
			"the case is solved by elimination, as the diagnosis's \"Not collected\" says.",
		Fix: "Check the data links between the SDS nodes (drops, MTU mismatch, a port at the wrong speed) and correct the one that is off.",
		Explain: "Every PowerFlex write goes to the primary SDS, which copies it to the secondary before it answers. Reads come from the primary alone. " +
			"Slow writes with normal reads on every volume of the pool, no rebuild, no rebalance and quiet disks leave one place: the SDS-to-SDS network. A small rebuild trickle is in the pool, " +
			"but it began earlier and is far too small to matter.",
		Herrings: []string{"A small rebuild trickle (a few MB/s) in the pool: real, began before the slowdown, and under the line where it competes with users."},
		Spread:   []Spread{{Scope: SpreadPool, Factor: 0.7}},
		Sim: slices.Concat(vmSlowW(15), []Rule{davg(14)},
			[]Rule{
				pfVol("write_latency_ms", "{{pf_volume}}", 14),
				from(pfPool("rebuild_bytes_per_second", 6<<20), -2*time.Hour),
			}),
		Clues: []Clue{
			whyTab("Read \"Write latency\" and \"Read latency\" in the step \"PowerFlex volume\".",
				"Writes are slow, reads are normal: the volume is slow only for writes.", "pf-volume", "Write latency"),
			{Page: whyPage, Do: "Find the steps \"PowerFlex pool\" and \"PowerFlex disks\".",
				Look:  "Rebuild traffic is a few MB/s (under its line), no rebalance, all data protected, every SDS up and no disk slow.",
				Means: "The pool and its disks are not the limit. What does a write do that a read does not?"},
			{Do: "Think about the PowerFlex write path, and read \"Not collected\" at the bottom of the tab.", Look: "A write is copied from the primary SDS to the secondary before it is acknowledged; a read is not. SANset cannot see that link.",
				Means: "Answer: the SDS-to-SDS (mirror) network, on the IP storage network. Fix: check the data links between the SDS nodes."},
		},
	},
}
