package gameday

import (
	"slices"
	"strings"
	"time"
)

// Values a person reads off the gear before a lab game. Defaults are the
// usual factory settings; the Before steps say where to read the real one.
var (
	askQoS      = VarSpec{"prev_qos", "QoS policy on the LUN now", "none", "From the first Before command: the qos-policy-group column (\"-\" means none)."}
	askSpeed    = VarSpec{"prev_speed", "Port speed setting now", "auto", "From show interface … brief: the Admin Speed column (auto, 8G, 16G, 32G → 8000, 16000, 32000)."}
	askSlow     = VarSpec{"slow_speed", "Speed to force for the game", "8000", "The lowest speed the port's module takes: 8000 on 32G modules, 4000 on 16G."}
	askPSP      = VarSpec{"prev_psp", "Path policy now", "RoundRobin", "From the Before step: MultipathPolicy (RoundRobin, Fixed or MostRecentlyUsed)."}
	askIOPS     = VarSpec{"prev_iops", "Disk IOPS limit now", "-1", "From the Before step: DiskLimitIOPerSecond (-1 means no limit)."}
	askDisk     = VarSpec{"test_disk", "Test disk of the VM", "Hard disk 2", "The virtual disk on the test LUN, as vCenter names it (Hard disk 2 ...)."}
	askCPU      = VarSpec{"prev_cpu_limit", "VM CPU limit now", "$null", "From the PowerCLI Before step: CpuLimitMhz (-1 or empty means no limit: keep $null)."}
	askDir      = VarSpec{"test_dir", "Folder on the test disk (Linux)", "/mnt/sanset-gd", "A folder on a disk of the test VM that sits on the test LUN or datastore. Never the OS disk of a real VM."}
	askDirWin   = VarSpec{"test_dir_win", "Folder on the test disk (Windows)", "D:\\sanset-gd", "Same, when the test VM runs Windows (diskspd)."}
	askZoneset  = VarSpec{"zoneset", "Active zoneset name", "", "From show zoneset active vsan …: the first line, zoneset name <name>."}
	askMember   = VarSpec{"zone_member", "The HBA's member line in the zone", "member pwwn {{hba_wwpn}}", "From show zone name …: copy the exact line for this HBA, e.g. member fcalias esx-test-01_hba0 init."}
	askNeighbor = VarSpec{"neighbour_dir", "Folder on the neighbour test VM", "/mnt/sanset-gd", "A second test VM whose disk sits on another volume of the same aggregate."}
)

func linuxLoad(name, rw, bs string, depth, jobs int) Step {
	return Step{Where: "Test VM (Linux)", Say: "Put load on the test disk (fio, 30 minutes; Ctrl-C stops it)",
		Cmd: "mkdir -p {{test_dir}} && fio --name=" + name + " --directory={{test_dir}} --size=8G --direct=1 --ioengine=libaio --rw=" + rw +
			" --bs=" + bs + " --iodepth=" + itoa(depth) + " --numjobs=" + itoa(jobs) + " --time_based --runtime=1800 --group_reporting"}
}

func winLoad(rw string, bs string, depth, jobs int) Step {
	w := "-w30"
	switch rw {
	case "randwrite", "write":
		w = "-w100"
	case "read", "randread":
		w = "-w0"
	}
	rnd := " -r"
	if rw == "read" || rw == "write" {
		rnd = " -si"
	}
	return Step{Where: "Test VM (Windows)", Say: "Or, on a Windows test VM (diskspd)",
		Cmd: "mkdir {{test_dir_win}} 2>nul & diskspd.exe -c8G -b" + bs + " -d1800 -o" + itoa(depth) + " -t" + itoa(jobs) + rnd + " " + w + " -Sh -L {{test_dir_win}}\\gd.dat"}
}

var stopLoad = []Step{
	{Where: "Test VM (Linux)", Say: "Stop the load (Ctrl-C) and remove its files", Cmd: "rm -f {{test_dir}}/gd-load-*"},
	{Where: "Test VM (Windows)", Say: "Or on Windows", Cmd: "del {{test_dir_win}}\\gd.dat && rmdir {{test_dir_win}}"},
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for ; n > 0; n /= 10 {
		s = string(rune('0'+n%10)) + s
	}
	return s
}

// vmSlow makes the player's VM slow (ms, write and read).
func vmSlow(w, r float64) []Rule {
	l := map[string]string{"vm": "{{vm}}", "vc": "{{vc}}"} // by label: the VM page, the VM list and the host page all see it
	q := []string{`vm="{{vm}}"`}                           // and by query: a page that asks max(...{vm="x"}) gets one series without labels
	return []Rule{
		{Metric: "sanset_vm_write_latency_ms", Query: q, Labels: l, Value: w},
		{Metric: "sanset_vm_read_latency_ms", Query: q, Labels: l, Value: r},
		// the worst 20 s is never under the 5-minute average
		{Metric: "sanset_vm_write_latency_peak_ms", Query: q, Labels: l, Value: w * 1.6},
		{Metric: "sanset_vm_read_latency_peak_ms", Query: q, Labels: l, Value: r * 1.6},
		{Metric: "sanset_vm_latency_peak_ms", Query: q, Labels: l, Value: max(w, r) * 1.6},
	}
}

func naLUN(metric string, v float64) Rule {
	return Rule{Metric: metric, Labels: map[string]string{"cluster": "{{na_cluster}}", "volume": "{{na_volume}}", "lun": "{{na_lun}}"}, Value: v}
}

func port(metric, sw, p string, v float64) Rule {
	return Rule{Metric: metric, Labels: map[string]string{"instance": sw, "port": p}, Value: v}
}

// volLatency is a volume's average, write and read latency (ms, as the pages
// read it: volume_*_latency / 1000) for the labels and query parts given.
func volLatency(labels map[string]string, query []string, avg, w, r float64) []Rule {
	var out []Rule
	for m, v := range map[string]float64{"volume_avg_latency": avg, "volume_write_latency": w, "volume_read_latency": r} {
		out = append(out, Rule{Metric: m, Labels: labels, Query: query, Value: v})
	}
	slices.SortFunc(out, func(a, b Rule) int { return strings.Compare(a.Metric, b.Metric) })
	return out
}

// aggrVolLatency: every volume on the VM's aggregate. A rule labelled by
// aggr on a volume_ metric is spread to each volume on the aggregate when
// the game starts (api spreadGameRules): a page that reads volumes by name
// (max by volume) carries no aggr label.
func aggrVolLatency(avg, w, r float64) []Rule {
	return volLatency(map[string]string{"cluster": "{{na_cluster}}", "aggr": "{{na_aggr}}"}, nil, avg, w, r)
}

// rootVolLatency: the root volume (root kind aggr-volume); goes after aggrVolLatency.
func rootVolLatency(avg, w, r float64) []Rule {
	return volLatency(map[string]string{"cluster": "{{na_cluster}}", "volume": "{{root}}"}, []string{`volume="{{root}}"`}, avg, w, r)
}

// vmVolLatency: the VM's own volume; last, so it wins. Its own page asks
// volume="..."; a max(...) or an I/O-weighted latency over a list of volumes
// that holds it (the aggregate's "Worst volume latency", volume=~"a|b|c")
// folds it with the others (Overlay aggCovers).
func vmVolLatency(avg, w, r float64) []Rule {
	l := map[string]string{"cluster": "{{na_cluster}}", "volume": "{{na_volume}}"}
	return volLatency(l, []string{`volume="{{na_volume}}"`}, avg, w, r)
}

// daily marks a rule as a routine at this hour every day ("usual at this hour").
func daily(r Rule) Rule {
	r.Daily = true
	return r
}

// txwaitTicks is TxWait (2.5 µs ticks) for pct % of 15 minutes.
func txwaitTicks(pct float64) float64 { return pct / 100 * 900 / 2.5e-6 }

const herringCRC = "A few CRC errors on another host's port in the other fabric (Top ports, by errors): real, but too few to slow anything, and not on this VM's path."

var catalogue = []Scenario{
	{
		ID: "quiet-throttle", Title: "The quiet throttle", Level: "easy", Platforms: []string{"netapp"}, Minutes: 10,
		Story: "\"{{vm}} has been slow for about an hour. Nothing changed, we swear.\"",
		Cause: "na-throttle", Where: "array",
		NoRoot: "The policy sits on the VM's own LUN: the cause (a QoS limit) and its fix name the one object it can be on. " +
			"The specific facts (which policy, its max, since when) are on the LUN's QoS card; every VM on the datastore loses I/O with it.",
		Fix: "Take the QoS policy off the LUN (or raise its max throughput) after asking who set it and why.",
		Explain: "Someone put a QoS policy with a low max throughput (300 IOPS) on the LUN. ONTAP holds every I/O back on purpose: the LUN does no more than the max, " +
			"each VM on the datastore gets a share of it, and the LUN's latency is almost all in the QoS (throttle) delay center while disks, node and fabric are quiet.",
		Hints: []string{
			"The VM is slow and the switch ports on its path are quiet. Look at the storage.",
			"Open the LUN: where does ONTAP spend the time? (Why is it slow > NetApp LUN > Where ONTAP spends the time)",
			"One delay center is not hardware at all: it is a policy.",
		},
		Herrings: []string{herringCRC},
		Spread:   []Spread{{Scope: SpreadDevice}},
		Sim: slices.Concat(vmSlow(22, 14), []Rule{
			naLUN("lun_avg_write_latency", 21), naLUN("lun_avg_read_latency", 13),
			Rule{Metric: "qos_detail", Labels: map[string]string{"cluster": "{{na_cluster}}", "svm": "{{na_svm}}", "volume": "{{na_volume}}", "resource": "throttle"}, Value: 18, Add: true},
			davg(20),
			herring(port("sanset_mds_port_crc_errors_total", "{{other_switch}}", "{{other_port}}", 6), -2*time.Hour),
			// The policy itself, as Harvest's QoS templates show it: on the LUN, 300 IOPS max, and the LUN held at it
			// (read + write = total, 16 KB reads and 8 KB writes as the LUN's usual mix).
			naLUN("lun_read_ops", 180), naLUN("lun_write_ops", 120), naLUN("lun_total_ops", 300),
			naLUN("lun_read_data", 180*16384), naLUN("lun_write_data", 120*8192),
			// every VM on the datastore shares the 300 IOPS (Spread device copies these to them)
			vmFactor("sanset_vm_read_iops", 0.12), vmFactor("sanset_vm_write_iops", 0.12),
			vmFactor("sanset_vm_read_kbps", 0.12), vmFactor("sanset_vm_write_kbps", 0.12),
			Rule{Metric: "qos_workload_labels", Labels: map[string]string{"cluster": "{{na_cluster}}", "svm": "{{na_svm}}", "volume": "{{na_volume}}", "lun": "{{na_lun}}", "policy_group": "pg_sql_std"}, Value: 1, Add: true},
			Rule{Metric: "qos_policy_fixed_labels", Labels: map[string]string{"cluster": "{{na_cluster}}", "policy_group": "pg_sql_std", "max_throughput": "300IOPS"}, Value: 1, Add: true},
			Rule{Metric: "qos_policy_fixed_max_throughput_iops", Labels: map[string]string{"cluster": "{{na_cluster}}", "policy_group": "pg_sql_std"}, Value: 300, Add: true},
		}),
		Lab: &Lab{
			Needs: []string{"na_svm", "na_path"},
			Asks:  []VarSpec{askQoS, askDir, askDirWin},
			Before: []Step{
				{Where: "ONTAP CLI", Say: "Write down the QoS policy on the LUN now (undo puts it back)", Cmd: "lun show -vserver {{na_svm}} -path {{na_path}} -fields qos-policy-group,serial"},
				{Where: "ONTAP CLI", Say: "Check the volume has no policy (ONTAP refuses a LUN policy inside a volume policy)", Cmd: "volume show -vserver {{na_svm}} -volume {{na_volume}} -fields qos-policy-group"},
			},
			Do: []Step{
				{Where: "ONTAP CLI", Say: "Make a QoS policy that allows only 300 IOPS", Cmd: "qos policy-group create -policy-group gd_pol_1 -vserver {{na_svm}} -max-throughput 300iops"},
				{Where: "ONTAP CLI", Say: "Put it on the test LUN", Cmd: "lun modify -vserver {{na_svm}} -path {{na_path}} -qos-policy-group gd_pol_1",
					Act: &Act{Kind: "ontap-lun-qos", System: "{{na_cluster}}", Params: map[string]string{"svm": "{{na_svm}}", "path": "{{na_path}}", "iops": "300", "policy": "gd_pol_1"}}},
				linuxLoad("gd-load-10", "randrw --rwmixread=70", "8k", 32, 4),
				winLoad("randrw", "8K", 32, 4),
			},
			Undo: append([]Step{
				{Where: "ONTAP CLI", Say: "Put the LUN's policy back: the one you wrote down in Before ({{prev_qos}}; type it in the values above, \"none\" when it had none)", Cmd: "lun modify -vserver {{na_svm}} -path {{na_path}} -qos-policy-group {{prev_qos}}"},
				{Where: "ONTAP CLI", Say: "Delete the game's policy", Cmd: "qos policy-group delete -policy-group gd_pol_1"},
			}, stopLoad...),
			Safety: []string{"Only the test LUN gets the policy; nothing else on the SVM changes.", "If the volume already has a QoS policy, stop: use another test LUN."},
			Wait:   "Harvest reads NetApp every minute: SANset sees it within about 5 minutes of the load starting.",
		},
	},
	{
		ID: "crooked-writes", Title: "Crooked writes", Level: "medium", Platforms: []string{"netapp"}, Minutes: 15,
		Story: "\"Writes on {{vm}} got slower about an hour ago. Its own load and its app did not change.\"",
		Cause: "na-misaligned", Where: "guest", AcceptWhere: []string{"array"},
		Root: &Root{Kind: "device-vm", Ask: "Which VM on the datastore sends the misaligned writes?"},
		Fix:  "Align that VM's I/O to 4 KB: right LUN OS type, partitions starting on a 4 KB boundary, the app writing whole 4 KB blocks.",
		Explain: "A VM that shares {{vm}}'s datastore started a new app about an hour ago. Its writes start half a kilobyte off ONTAP's 4 KB blocks, so every one touches two blocks and ONTAP must read before it writes. " +
			"The LUN's share of partial (misaligned) writes jumped, and the read-modify-write work slows every write on the LUN, {{vm}}'s too, while its own I/O never changed. " +
			"The root is the VM whose write IOPS rose at that minute: it is also the slowest writer on the datastore.",
		Hints: []string{
			"Latency is in the array, but the array is not busy: node, aggregate and ports are fine.",
			"Look at the NetApp LUN's own numbers, not its neighbours.",
			"How do the writes fit ONTAP's 4 KB blocks, and who sends them?",
		},
		Herrings: []string{"A switch port in the other fabric runs at about 75% busy: busy, not full, and busy for hours already."},
		Spread:   []Spread{{Scope: SpreadDevice}},
		Sim: slices.Concat(vmSlow(9, 1.3), []Rule{
			naLUN("lun_avg_write_latency", 9), naLUN("lun_write_partial_blocks", 46),
			davg(8),
			herring(port("sanset_mds_port_utilization_ratio", "{{other_switch}}", "{{other_port}}", 0.75), -3*time.Hour),
		},
			rootLoad(0, 2400, 4), // the new app: 2.4k writes of 4 KB, each half a KB off the grid
			[]Rule{rootVM("sanset_vm_write_latency_ms", 14), rootVM("sanset_vm_write_latency_peak_ms", 22.4), rootVM("sanset_vm_latency_peak_ms", 22.4)},
		),
		Lab: &Lab{
			Needs: []string{"na_svm", "na_path"},
			Asks:  []VarSpec{askDir},
			Before: []Step{
				{Where: "ONTAP CLI", Say: "Note the LUN's OS type (nothing is changed on the array)", Cmd: "lun show -vserver {{na_svm}} -path {{na_path}} -fields ostype"},
			},
			Do: []Step{
				{Where: "Test VM (Linux)", Say: "On a SECOND test VM on the same datastore (the neighbour the player must find): write 4 KB blocks that start 512 bytes off the 4 KB grid (fio, 30 minutes)",
					Cmd: "mkdir -p {{test_dir}} && fio --name=gd-load-2 --filename={{test_dir}}/gd-load-2.fio --size=8G --offset=512 --blockalign=512 --direct=1 --ioengine=libaio --rw=randwrite --bs=4k --iodepth=32 --numjobs=2 --time_based --runtime=1800 --group_reporting"},
			},
			Undo:   stopLoad[:1],
			Safety: []string{"Nothing changes on the array or the switch: only the test VM writes oddly to its own test file."},
			Wait:   "Harvest's lun_write_partial_blocks: within about 5 minutes.",
		},
	},
	{
		ID: "wrong-side", Title: "Wrong side of the cluster", Level: "hard", Platforms: []string{"netapp", "fc"}, Minutes: 25,
		Story: "\"Since the network work about an hour ago, {{vm}} is slower. The network team says their side is fine.\"",
		Cause: "na-indirect", Accept: []string{"path-dead-events", "na-ems-port"}, Where: "array-port",
		Root: &Root{Kind: "path-lif", Ask: "Which FC LIF is down?", Also: []string{"{{lif_owner_a}}", "{{lif_owner_b}}"}},
		Fix:  "Fix the ports or cables under those LIFs and set them up again, so I/O takes the optimized paths; then rescan the hosts.",
		Explain: "The work took the FC LIFs of the node that owns the LUN ({{na_node}}) down: first {{root}}, which cost nothing yet because the owner's LIF in the other fabric still " +
			"carried the I/O, then that one too. ESXi still has paths through the partner node (ALUA non-optimized), so I/O works but crosses the cluster interconnect: " +
			"the LUN shows most of its I/O through the partner node, at its usual IOPS. Either of the owner's two LIFs is the root (both are down, and both must come back). " +
			"The dead-path log lines are a symptom, not the cause.",
		Hints: []string{
			"The host logged paths going dead, yet the VM still runs: which paths are left?",
			"Look at the NetApp LUN step: how much I/O arrives through the partner node?",
			"Which node owns the LUN, and are its LIFs up? Which one went first?",
		},
		Herrings: []string{"Dead-path lines in the ESXi log look like the cause; they are what the LIFs going down left behind."},
		Sim: slices.Concat(vmSlow(9, 7), []Rule{
			naLUN("lun_avg_write_latency", 8), naLUN("lun_avg_read_latency", 6),
			davg(8),
			// the same load as always, nearly all of it through the partner node (base about 1%)
			{Metric: "lun_remote_ops", Labels: map[string]string{"cluster": "{{na_cluster}}", "volume": "{{na_volume}}", "lun": "{{na_lun}}"}, Factor: 85},
			// the LIFs' live state (Harvest fc_lif_labels): the root first, then the owner's other LIF
			{Metric: "fc_lif_labels", Labels: map[string]string{"cluster": "{{na_cluster}}", "svm": "{{na_svm}}", "lif": "{{root}}", "state": "down"}, Value: 1, Add: true, From: -15 * time.Minute},
			{Metric: "fc_lif_labels", Labels: map[string]string{"cluster": "{{na_cluster}}", "svm": "{{na_svm}}", "lif": "{{lif_owner_a}}", "state": "down"}, Value: 1, Add: true},
			{Metric: "fc_lif_labels", Labels: map[string]string{"cluster": "{{na_cluster}}", "svm": "{{na_svm}}", "lif": "{{lif_owner_b}}", "state": "down"}, Value: 1, Add: true},
		}, ownerLIFsIdle(-15*time.Minute)),
		Inv: []InvRule{
			{Kind: InvLIFDown, Args: map[string]string{"cluster": "{{na_cluster}}", "lif": "{{lif_owner_a}}", "host": "{{host}}", "vc": "{{vc}}"}},
			{Kind: InvLIFDown, Args: map[string]string{"cluster": "{{na_cluster}}", "lif": "{{lif_owner_b}}", "host": "{{host}}", "vc": "{{vc}}"}},
		},
		Changes: []ChangeRow{
			{At: -15 * time.Minute, Kind: "ems", Action: "changed", Object: "{{na_cluster}} {{root}}", Detail: "lif.down (FC LIF) on {{na_cluster}}:{{root}}, node {{root_node}} port {{root_port}}, error", Refs: []string{"lun:{{naa}}"}},
			{At: 0, Kind: "ems", Action: "changed", Object: "{{na_cluster}} {{root_mate}}", Detail: "lif.down (FC LIF) on {{na_cluster}}:{{root_mate}}, node {{root_node}}, error", Refs: []string{"lun:{{naa}}"}},
		},
		Logs: []LogLine{{App: "vobd", Msg: "[esx.problem.storage.redundancy.degraded] Path redundancy to storage device {{naa}} degraded. Path vmhba2:C0:T2:L4 is down.", Every: 20 * time.Minute}},
		Lab: &Lab{
			Needs: []string{"na_svm", "lif_owner_a"},
			Asks:  []VarSpec{askDir, askDirWin},
			Before: []Step{
				{Where: "ONTAP CLI", Say: "See which nodes report the LUN and where the FC LIFs live", Cmd: "lun mapping show -vserver {{na_svm}} -path {{na_path}} -fields reporting-nodes"},
				{Where: "ONTAP CLI", Say: "Check the LIFs are up now", Cmd: "network interface show -vserver {{na_svm}} -data-protocol fcp -fields home-node,curr-node,status-admin,status-oper"},
				{Where: "PowerCLI (vCenter)", Say: "Note the paths the host has to the LUN now", Cmd: "Connect-VIServer {{vc_host}}\nGet-VMHost '{{host}}' | Get-ScsiLun -CanonicalName {{naa}} | Get-ScsiLunPath | Select-Object Name,SanId,State,Preferred"},
			},
			Do: []Step{
				{Where: "ONTAP CLI", Say: "Take the LUN owner's LIF in fabric A down", Cmd: "network interface modify -vserver {{na_svm}} -lif {{lif_owner_a}} -status-admin down",
					Act: &Act{Kind: "ontap-lif-admin", System: "{{na_cluster}}", Params: map[string]string{"svm": "{{na_svm}}", "lif": "{{lif_owner_a}}", "state": "down"}}},
				{Where: "ONTAP CLI", Say: "Take the LUN owner's LIF in fabric B down", Cmd: "network interface modify -vserver {{na_svm}} -lif {{lif_owner_b}} -status-admin down",
					Act: &Act{Kind: "ontap-lif-admin", System: "{{na_cluster}}", Params: map[string]string{"svm": "{{na_svm}}", "lif": "{{lif_owner_b}}", "state": "down"}}},
				linuxLoad("gd-load-4", "randrw --rwmixread=70", "8k", 16, 4),
				winLoad("randrw", "8K", 16, 4),
			},
			Undo: append([]Step{
				{Where: "ONTAP CLI", Say: "Bring the fabric A LIF back up", Cmd: "network interface modify -vserver {{na_svm}} -lif {{lif_owner_a}} -status-admin up"},
				{Where: "ONTAP CLI", Say: "Bring the fabric B LIF back up", Cmd: "network interface modify -vserver {{na_svm}} -lif {{lif_owner_b}} -status-admin up"},
				{Where: "PowerCLI (vCenter)", Say: "Rescan and check every path is active again (vSphere Client: host > Configure > Storage Devices > Paths)", Cmd: "Get-VMHost '{{host}}' | Get-VMHostStorage -RescanAllHba | Out-Null\nGet-VMHost '{{host}}' | Get-ScsiLun -CanonicalName {{naa}} | Get-ScsiLunPath | Select-Object Name,SanId,State"},
			}, stopLoad...),
			Safety: []string{
				"Every LUN of SVM {{na_svm}} on node {{na_node}} loses its direct paths while the LIFs are down. Use a test SVM only.",
				"Hosts keep the partner node's paths: check in Before that every host on the SVM has them, or it loses the LUN.",
			},
			Wait: "Harvest every minute, ESXi log lines at once: within about 5 minutes.",
		},
	},
	{
		ID: "busy-neighbour", Title: "The busy neighbour", Level: "hard", Platforms: []string{"netapp"}, Minutes: 25,
		Story: "\"{{vm}} got slow about an hour ago. The app team swears its own load is the same as every day.\"",
		Cause: "na-neighbour", Accept: []string{"na-aggr", "na-disk", "na-disks-busy"}, Where: "backend",
		Root: &Root{Kind: "aggr-volume", Ask: "Which volume on the aggregate makes the load?"},
		Fix:  "Find the volume that rose first on the same aggregate and limit it (QoS max) or move one of them to another aggregate.",
		Explain: "Another volume on the same aggregate ({{root}}) started a heavy write job: {{root_vm}} writes about 650 MB/s of 32 KB writes to its LUN. " +
			"The aggregate went past its optimal point, so every volume on it slowed down a little and this LUN a lot, whose own I/O never changed. The writer itself stays fast: NVRAM acknowledges its writes.",
		Hints: []string{
			"Compare the LUN's IOPS with its normal: did its own load grow?",
			"Go one level down from the LUN: the aggregate it lives on.",
			"Who else is on that aggregate, and who rose first? (Who is hurting)",
		},
		Herrings: []string{"A switch port in the other fabric flapped a few times in the last hours: unrelated, it is another host's port and carries none of this VM's I/O."},
		Sim: slices.Concat(vmSlow(16, 12), []Rule{
			naLUN("lun_avg_write_latency", 15), naLUN("lun_avg_read_latency", 11),
			davg(15),
			naAggr("headroom_aggr_current_utilization", 138), naAggr("headroom_aggr_current_latency", 1.6),
			naAggr("aggr_disk_busy", 78), naAggr("aggr_disk_max_busy", 83),
			herring(Rule{Metric: "sanset_mds_port_up", Query: []string{"changes("}, Labels: map[string]string{"instance": "{{other_switch}}", "port": "{{other_port}}"}, Value: 6}, -2*time.Hour),
		},
			// The neighbour: a LUN of another volume on the aggregate (and its VM) writes 21k IOPS of 32 KB
			// (about 650 MB/s) on top of its usual load, at every level: LUN, volume, node, VM, HBAs.
			rootLoad(1500, 21000, 32),
			aggrVolLatency(4, 4.5, 3.2),   // every volume on the busy aggregate waits a little more
			rootVolLatency(1.2, 1.4, 0.8), // the writer itself: its writes are acknowledged from NVRAM, its latency stays low
			vmVolLatency(13, 15, 11),      // the VM's own volume: as slow as its LUN
		),
		Lab: &Lab{
			Needs: []string{"na_aggr"},
			Asks:  []VarSpec{askDir, askNeighbor},
			Before: []Step{
				{Where: "ONTAP CLI", Say: "List the volumes on the test LUN's aggregate: pick a test volume of a second test VM as the neighbour", Cmd: "volume show -aggregate {{na_aggr}} -fields vserver,volume,used"},
				{Where: "ONTAP CLI", Say: "Note how busy the volumes are now", Cmd: "qos statistics volume performance show -iterations 3"},
			},
			Do: []Step{
				{Where: "Test VM (Linux)", Say: "On the NEIGHBOUR test VM: heavy random writes for 30 minutes",
					Cmd: "mkdir -p {{neighbour_dir}} && fio --name=gd-load-7 --directory={{neighbour_dir}} --size=16G --direct=1 --ioengine=libaio --rw=randwrite --bs=32k --iodepth=64 --numjobs=8 --time_based --runtime=1800 --group_reporting"},
				linuxLoad("gd-load-11", "randrw --rwmixread=70", "8k", 8, 2),
			},
			Undo: []Step{
				{Where: "Test VM (Linux)", Say: "Stop fio on the neighbour (Ctrl-C) and remove its files", Cmd: "rm -f {{neighbour_dir}}/gd-load-*"},
				stopLoad[0],
			},
			Safety: []string{"Every volume on aggregate {{na_aggr}} slows down: the aggregate must hold test volumes only.", "A small test aggregate may never pass its optimal point; then SANset names the LUN or the disks instead."},
			Wait:   "Harvest headroom every minute: within about 5-10 minutes.",
		},
	},
	{
		ID: "narrow-pipe", Title: "Narrow pipe", Level: "medium", Platforms: []string{"fc", "ucs"}, Minutes: 20,
		Story: "\"For about an hour backups on {{vm}} crawl, and other VMs on {{host}} and its neighbours complain while they run.\"",
		Cause: "fi-pc-imbalance", AcceptFull: []string{"fab-overload", "fi-uplink-busy"}, Accept: []string{"fab-slow-drain-host"}, Where: "fi", AcceptWhere: []string{"switch"},
		Root:    &Root{Kind: "pc-member", Ask: "Which link between the fabric interconnect and the switch runs full?"},
		Fix:     "Even out that member of the FI's SAN port-channel: check it runs at the others' speed and that the channel's load balancing spreads exchanges (src-dst-ox-id), and give the backup a quieter window or cap it.",
		Explain: "The FI's vHBAs reach the switch over one SAN port-channel (NPV). One of its member links runs near line rate and waits for credits (TxWait) while the other members are under a third busy: it carries more than its share (it came up at a lower speed, or the balancing pins the big reader's exchanges to it). The backup on {{vm}} reads in big blocks; every vHBA whose frames land on that member waits behind it, on this blade and the ones next to it. The port-channel as a whole looks fine, and the array answers fast.",
		Hints: []string{
			"The array answers in about a millisecond. The time is lost before it.",
			"The blades behind one fabric interconnect share its uplinks to the switch.",
			"Compare the members of that port-channel with each other.",
		},
		Herrings: []string{"The VM's CPU ready is a bit high (4.5%): it waits a little for CPU every day at this hour, but that is not where the milliseconds go."},
		Spread:   []Spread{{Scope: SpreadFIPC, Factor: 0.45}},
		Sim: slices.Concat(vmSlow(19, 24), []Rule{davg(17)},
			// the backup: 9,600 reads/s of 256 KB, over both HBAs
			[]Rule{
				{Metric: "sanset_vm_read_iops", Labels: map[string]string{"vm": "{{vm}}", "vc": "{{vc}}"}, Query: []string{`vm="{{vm}}"`}, Value: 9600, Plus: true},
				{Metric: "sanset_vm_read_kbps", Labels: map[string]string{"vm": "{{vm}}", "vc": "{{vc}}"}, Query: []string{`vm="{{vm}}"`}, Value: 9600 * 256, Plus: true},
				plusRule("sanset_esx_hba_read_iops", map[string]string{"vc": "{{vc}}", "host": "{{host}}"}, 4800),
				plusRule("sanset_esx_hba_read_kbps", map[string]string{"vc": "{{vc}}", "host": "{{host}}"}, 4800*256),
			},
			// the members under a third busy, the root member full and waiting for credits; the channel their average
			pcEach("sanset_mds_port_utilization_ratio", 0.28),
			[]Rule{
				pcRoot("sanset_mds_port_utilization_ratio", 0.97),
				pcRoot("sanset_mds_port_txwait_total", txwaitTicks(7)),
				{Metric: "sanset_mds_port_tx_bytes_per_second", Labels: map[string]string{"instance": "{{root_switch}}", "port": "{{root_member}}"}, Value: 3.05e9, Add: true},
				port("sanset_mds_port_utilization_ratio", "{{switch}}", "{{port}}", (0.28*7+0.97)/8),
				port("sanset_mds_port_txwait_total", "{{switch}}", "{{port}}", txwaitTicks(7.0/8)),
				daily(Rule{Metric: "sanset_vm_cpu_ready_pct", Labels: map[string]string{"vm": "{{vm}}", "vc": "{{vc}}"}, Value: 4.5}), // a busy hour every day
			}),
		Lab: &Lab{
			Needs: []string{"pc_switch", "pc_member"},
			Asks:  []VarSpec{askSpeed, askSlow, askDir, askDirWin},
			Before: []Step{
				{Where: "MDS CLI", Say: "Write down the port's speed setting now", Cmd: "show interface {{pc_member}} brief"},
				{Where: "MDS CLI", Say: "Check it is a member of the test FI's port-channel ({{pc_channel}})", Cmd: "show port-channel database interface {{pc_channel}}"},
			},
			Do: []Step{
				{Where: "MDS CLI", Say: "Force the port to a low speed (it flaps once)", Cmd: "configure terminal\ninterface {{pc_member}}\nswitchport speed {{slow_speed}}\nend",
					Act: &Act{Kind: "mds-port-speed", System: "{{pc_switch}}", Params: map[string]string{"port": "{{pc_member}}", "speed": "{{slow_speed}}"}}},
				{Where: "Test VM (Linux)", Say: "Big sequential reads for 30 minutes",
					Cmd: "mkdir -p {{test_dir}} && fio --name=gd-load-8 --directory={{test_dir}} --size=16G --direct=1 --ioengine=libaio --rw=read --bs=1m --iodepth=32 --numjobs=4 --time_based --runtime=1800 --group_reporting"},
				winLoad("read", "1M", 32, 4),
			},
			Undo: append([]Step{
				{Where: "MDS CLI", Say: "Put the speed back (it flaps once)", Cmd: "configure terminal\ninterface {{pc_member}}\nswitchport speed {{prev_speed}}\nend"},
				{Where: "MDS CLI", Say: "Check it came back at full speed", Cmd: "show interface {{pc_member}} brief"},
			}, stopLoad...),
			Safety: []string{"{{pc_member}} on {{pc_switch}} is one link of the FI's port-channel: every blade behind that FI shares it. Use a test FI or a quiet window.", "The other fabric keeps the host connected while the port flaps."},
			Wait:   "MDS counters every 5 minutes: SANset sees TxWait at the next pull, within 5-10 minutes.",
		},
	},
	{
		ID: "one-leg-short", Title: "One leg short", Level: "medium", Platforms: []string{"fc", "ucs"}, Minutes: 20,
		Story: "\"For about an hour VMs on {{host}} and on the blades next to it feel sluggish.\"",
		Cause: "fi-uplink-down", AcceptFull: []string{"fi-uplink-busy"}, Accept: []string{"fab-overload", "fi-pc-imbalance"}, Where: "fi", AcceptWhere: []string{"switch"},
		Root:    &Root{Kind: "pc-member", Ask: "Which link between the fabric interconnect and the switch is missing?"},
		Fix:     "Bring the missing port-channel member back up (its SFP and cable at both ends, then no shutdown), so the FI's uplinks carry the load on every member again.",
		Explain: "One member of the SAN port-channel between the fabric interconnect and the MDS is down (the switch logged the port going down about an hour ago, and UCS shows the FI uplink at its other end down). Every vHBA behind the FI now shares fewer links, which run near line rate at the busy hour: frames wait in the FI for room on the members that are left, so every blade behind the FI slows, not one VM.",
		Hints: []string{
			"Many VMs on several blades slow together: look above the host.",
			"The fabric interconnect step: how many uplinks does the lane have, and how many work?",
			"Port-channel members on the MDS side: which one is not up?",
		},
		Spread: []Spread{{Scope: SpreadFIPC, Factor: 0.6}},
		Inv:    []InvRule{{Kind: InvPCMemberDown, Args: map[string]string{"switch": "{{root_switch}}", "member": "{{root_member}}"}}},
		Changes: []ChangeRow{{At: 0, Kind: "port", Action: "changed", Object: "{{root_switch}} {{root_member}}", Detail: "state up → down",
			Refs: []string{"port:{{root_switch}}/{{root_member}}", "port:{{switch}}/{{port}}"}}},
		Sim: slices.Concat(vmSlow(11, 9), []Rule{davg(9)},
			// the members left carry the FI's load; the one down carries nothing; the channel their average
			pcEach("sanset_mds_port_utilization_ratio", 0.88),
			pcEach("sanset_mds_port_txwait_total", txwaitTicks(3)),
			[]Rule{
				pcRoot("sanset_mds_port_utilization_ratio", 0),
				pcRoot("sanset_mds_port_txwait_total", 0),
				{Metric: "sanset_mds_port_up", Labels: map[string]string{"instance": "{{root_switch}}", "port": "{{root_member}}"}, Value: 0, Add: true},
				port("sanset_mds_port_utilization_ratio", "{{switch}}", "{{port}}", 0.88),
				port("sanset_mds_port_txwait_total", "{{switch}}", "{{port}}", txwaitTicks(3)),
			}),
		Lab: &Lab{
			Needs: []string{"pc_switch", "pc_member"},
			Asks:  []VarSpec{askDir},
			Before: []Step{
				{Where: "MDS CLI", Say: "On {{pc_switch}} (where the FI's uplinks land): write down the member's state now", Cmd: "show interface {{pc_member}} brief"},
				{Where: "MDS CLI", Say: "On {{pc_switch}}: see the port-channels and their members", Cmd: "show port-channel summary"},
			},
			Do: []Step{
				{Where: "MDS CLI", Say: "On {{pc_switch}}: shut one member of the FI port-channel", Cmd: "configure terminal\ninterface {{pc_member}}\nshutdown\nend",
					Act: &Act{Kind: "mds-port-shut", System: "{{pc_switch}}", Params: map[string]string{"port": "{{pc_member}}"}}},
				linuxLoad("gd-load-6", "read", "1m", 32, 4),
			},
			Undo: append([]Step{
				{Where: "MDS CLI", Say: "On {{pc_switch}}: bring the member back", Cmd: "configure terminal\ninterface {{pc_member}}\nno shutdown\nend"},
				{Where: "MDS CLI", Say: "On {{pc_switch}}: check every member is up again", Cmd: "show port-channel summary"},
			}, stopLoad[0]),
			Safety: []string{"Every blade behind this FI shares the port-channel: use a test FI or a quiet window.", "The other fabric keeps hosts connected."},
			Wait:   "UCS Central inventory: when the next UCS read lands (up to the UCS interval), then the next topology build.",
		},
	},
	{
		ID: "ghost-path", Title: "Ghost path", Level: "medium", Platforms: []string{"fc"}, Minutes: 15,
		Story: "\"{{vm}} had a hiccup about an hour ago and still feels slower. The app team wants to know if it will happen again.\"",
		Cause: "path-dead-events", Accept: []string{"na-ems-port"}, Where: "switch",
		Root:    &Root{Kind: "zone-member", Ask: "Which zone lost a member, and so took the paths away?"},
		Fix:     "Put the HBA's WWPN back in that zone, activate the zoneset and rescan the host; until then the host has no second fabric to fall back on.",
		Explain: "Someone took the host's HBA out of its zone about an hour ago. The switch told the host its targets were gone (an RSCN), ESXi marked those paths dead in one burst, and the device now runs on the other fabric only: half the paths, and no redundancy left. The link and the port are healthy; only the zoning changed.",
		Hints: []string{
			"Read what the host logged about an hour ago.",
			"Paths died in one fabric only, with no errors on the port. What decides which targets an HBA may reach?",
			"Compare the zones of the host's HBAs.",
		},
		Herrings: []string{herringCRC},
		Inv: []InvRule{
			{Kind: InvZoneMemberRemoved, Args: map[string]string{"zone": "{{root}}", "wwpn": "{{root_member}}"}},
			{Kind: InvPathDead, Args: map[string]string{"host": "{{host}}", "vc": "{{vc}}", "wwpn": "{{root_member}}"}},
		},
		Changes: []ChangeRow{{At: 10 * time.Minute, Kind: "zone", Action: "changed", Object: "{{root}}", Detail: "member {{root_member}} removed (VSAN {{root_vsan}})",
			Refs: []string{"host:{{vc}}/{{host}}"}}},
		// the zone change, the burst of dead paths and the slowdown at the same minute, 50 minutes before the game
		// (the ESXi log counts the last hour); the herring has its own time
		Sim: append(startAt(10*time.Minute, append(vmSlow(8, 6), davg(6.5))...), port("sanset_mds_port_crc_errors_total", "{{other_switch}}", "{{other_port}}", 4)),
		// one burst, 10 minutes after the overlay's start (Before is counted from it; negative: after)
		Logs: []LogLine{
			{App: "vobd", Msg: "[vob.scsi.scsipath.pathstate.dead] scsiPath vmhba2:C0:T0:L4 changed state from on to dead", Once: true, Before: -10 * time.Minute},
			{App: "vobd", Msg: "[vob.scsi.scsipath.pathstate.dead] scsiPath vmhba2:C0:T1:L4 changed state from on to dead", Once: true, Before: -10 * time.Minute},
			{App: "vobd", Msg: "[esx.problem.storage.redundancy.degraded] Path redundancy to storage device {{naa}} degraded. Path vmhba2:C0:T1:L4 is down. Affected datastores: {{datastore}}.", Once: true, Before: -10 * time.Minute},
		},
		Lab: &Lab{
			Needs: []string{"switch", "zone", "vsan"},
			Asks:  []VarSpec{askZoneset, askMember},
			Before: []Step{
				{Where: "MDS CLI", Say: "Copy the exact member line of the test HBA ({{hba_wwpn}})", Cmd: "show zone name {{zone}} vsan {{vsan}}"},
				{Where: "MDS CLI", Say: "Note the active zoneset name", Cmd: "show zoneset active vsan {{vsan}} | include zoneset"},
				{Where: "MDS CLI", Say: "Basic or enhanced zoning? (enhanced needs zone commit)", Cmd: "show zone status vsan {{vsan}}"},
			},
			Do: []Step{
				{Where: "MDS CLI", Say: "Take the HBA out of the zone and activate", Cmd: "configure terminal\nzone name {{zone}} vsan {{vsan}}\nno {{zone_member}}\nexit\nzoneset activate name {{zoneset}} vsan {{vsan}}\nzone commit vsan {{vsan}}\nend",
					Act: &Act{Kind: "mds-zone-member", System: "{{switch}}", Params: map[string]string{"zone": "{{zone}}", "vsan": "{{vsan}}", "member": "{{zone_member}}", "zoneset": "{{zoneset}}"}}},
			},
			Undo: []Step{
				{Where: "MDS CLI", Say: "Put the HBA back and activate", Cmd: "configure terminal\nzone name {{zone}} vsan {{vsan}}\n{{zone_member}}\nexit\nzoneset activate name {{zoneset}} vsan {{vsan}}\nzone commit vsan {{vsan}}\nend"},
				{Where: "PowerCLI (vCenter)", Say: "Rescan and check every path is active (vSphere Client: host > Configure > Storage Adapters > Rescan Storage)", Cmd: "Connect-VIServer {{vc_host}}\nGet-VMHost '{{host}}' | Get-VMHostStorage -RescanAllHba | Out-Null\nGet-VMHost '{{host}}' | Get-ScsiLun -CanonicalName {{naa}} | Get-ScsiLunPath | Select-Object Name,SanId,State"},
			},
			Safety: []string{"Zone {{zone}} must hold only the test HBA and its targets.", "Skip zone commit with basic zoning (show zone status says the mode).", "Activating a zoneset pushes the whole zoneset: make sure nobody has other pending zoning changes in VSAN {{vsan}}."},
			Wait:   "ESXi log lines arrive at once (syslog); the zoning change shows at the next MDS read and topology build.",
		},
	},
	{
		ID: "one-lane-road", Title: "One lane road", Level: "medium", Platforms: []string{"fc"}, Minutes: 20,
		Story: "\"For about an hour {{vm}} hits a ceiling at about the same throughput every time, no matter what we do.\"",
		Cause: "host-psp-not-rr", Accept: []string{"host-hba-one", "host-kavg"}, Where: "host",
		NoRoot:  "one device of the game VM on its own host, the one the multipathing step names; most VMs have one or two devices, too few to pick from.",
		Fix:     "Set that device's path selection back to Round Robin on the host (vSphere Client: Edit Multipathing), and fix the claim rule's default for the array type so new devices get it too.",
		Explain: "One of the VM's devices on this host was switched to Most Recently Used (MRU), so ESXi sends all of its I/O down one path while the other paths sit idle: one HBA and one array port carry everything, and its queue there fills. The array and the fabric answer normally; the other devices of the VM are on Round Robin and fine.",
		Hints: []string{
			"Array and fabric are fine. Look at how the host uses its paths.",
			"How many of each device's paths carry I/O?",
			"Read the path policy of every device of the VM.",
		},
		Inv: []InvRule{{Kind: InvPSP, Args: map[string]string{"host": "{{host}}", "vc": "{{vc}}", "naa": "{{naa}}", "value": "VMW_PSP_MRU"}}},
		Changes: []ChangeRow{{At: 0, Kind: "config", Action: "changed", Object: "{{host}} {{naa}}", Detail: "path selection policy VMW_PSP_RR → VMW_PSP_MRU",
			Refs: []string{"host:{{vc}}/{{host}}", "lun:{{naa}}"}}},
		Sim: slices.Concat(vmSlow(9, 11),
			[]Rule{
				davg(9),
				// one HBA takes the device's whole load
				{Metric: "sanset_esx_hba_read_kbps", Labels: map[string]string{"vc": "{{vc}}", "host": "{{host}}", "wwpn": "{{hba_wwpn}}"}, Value: 380000, Plus: true},
				{Metric: "sanset_esx_hba_read_iops", Labels: map[string]string{"vc": "{{vc}}", "host": "{{host}}", "wwpn": "{{hba_wwpn}}"}, Value: 1500, Plus: true},
			}),
		Lab: &Lab{
			Needs: []string{"naa"},
			Asks:  []VarSpec{askPSP, askDir, askDirWin},
			Before: []Step{
				{Where: "PowerCLI (vCenter)", Say: "Write down the device's path policy now (vSphere Client: host > Configure > Storage Devices > the device > Properties > Multipathing Policies)", Cmd: "Connect-VIServer {{vc_host}}\nGet-VMHost '{{host}}' | Get-ScsiLun -CanonicalName {{naa}} | Select-Object CanonicalName,MultipathPolicy,CommandsToSwitchPath"},
			},
			Do: []Step{
				{Where: "PowerCLI (vCenter)", Say: "Send all I/O down one path (Most Recently Used). vSphere Client: Edit Multipathing > Most Recently Used (VMware)", Cmd: "Get-VMHost '{{host}}' | Get-ScsiLun -CanonicalName {{naa}} | Set-ScsiLun -MultipathPolicy MostRecentlyUsed",
					Act: &Act{Kind: "vc-lun-psp", System: "{{vc}}", Params: map[string]string{"host": "{{host}}", "naa": "{{naa}}", "policy": "VMW_PSP_MRU"}}},
				linuxLoad("gd-load-5", "read", "256k", 32, 4),
				winLoad("read", "256K", 32, 4),
			},
			Undo: append([]Step{
				{Where: "PowerCLI (vCenter)", Say: "Put the policy back (RoundRobin, Fixed or MostRecentlyUsed, as written down)", Cmd: "Get-VMHost '{{host}}' | Get-ScsiLun -CanonicalName {{naa}} | Set-ScsiLun -MultipathPolicy {{prev_psp}}"},
				{Where: "PowerCLI (vCenter)", Say: "If it was Round Robin switching every I/O (CommandsToSwitchPath 1), set that again", Cmd: "Get-VMHost '{{host}}' | Get-ScsiLun -CanonicalName {{naa}} | Set-ScsiLun -MultipathPolicy RoundRobin -CommandsToSwitchPath 1"},
			}, stopLoad...),
			Safety: []string{"Only this device on host {{host}} changes; other hosts keep their policy."},
			Wait:   "SANset reads path policies from the kuparashit export: it shows after the next export and topology build (up to an hour).",
		},
	},
	{
		ID: "queue-jam", Title: "Queue jam", Level: "medium", Platforms: []string{"fc"}, Minutes: 15,
		Story: "\"{{vm}} has been slow for about an hour, but the storage team says the array is idle.\"",
		Cause: "vm-iops-limit", AcceptFull: []string{"host-queue"}, Accept: []string{"host-guest", "host-kavg"}, Where: "host",
		Root:    &Root{Kind: "vmdk-limit", Ask: "Which of the VM's virtual disks is capped?"},
		Fix:     "Take the IOPS limit off that virtual disk in vCenter (Edit Settings > the disk > Limit - IOPs: Unlimited), or raise it to what the application needs.",
		Explain: "One virtual disk of the VM has an IOPS limit of 150. ESXi's scheduler holds every I/O over the limit back, so the VM never does more than 150 IOPS however much it asks, and each I/O waits its turn: the latency the VM sees is that wait, while the array answers in about a millisecond and sits nearly idle. The VM's IOPS fell to a flat line at the minute it was set; few I/Os are in flight (150 IOPS at 14 ms is about 2), so it is not a full queue but a cap.",
		Hints: []string{
			"The array answers fast and the switch ports are quiet.",
			"The VM does far less I/O than usual, and the line is flat.",
			"Look at the VM's own settings, disk by disk.",
		},
		Herrings: []string{herringCRC},
		// vCenter's own event (a vcenter source reads VmReconfiguredEvent): who set the limit, and when.
		Changes: []ChangeRow{{At: 0, Kind: "vcevent", Action: "reconfigured", Object: "{{vm}}", Detail: "Reconfigure VM by CORP\\app-admin: disk {{root}} IOPS limit unlimited → 150",
			Refs: []string{"vm:{{vc}}/{{vm}}", "host:{{vc}}/{{host}}"}}},
		Sim: append(vmSlow(14, 12),
			Rule{Metric: "sanset_vm_outstanding_io", Labels: map[string]string{"vm": "{{vm}}", "vc": "{{vc}}"}, Value: 2},
			// a flat ceiling: 150 IOPS in all, never more, peaks included
			Rule{Metric: "sanset_vm_read_iops", Labels: map[string]string{"vm": "{{vm}}", "vc": "{{vc}}"}, Query: []string{`vm="{{vm}}"`}, Value: 62},
			Rule{Metric: "sanset_vm_write_iops", Labels: map[string]string{"vm": "{{vm}}", "vc": "{{vc}}"}, Query: []string{`vm="{{vm}}"`}, Value: 88},
			Rule{Metric: "sanset_vm_read_iops_peak", Labels: map[string]string{"vm": "{{vm}}", "vc": "{{vc}}"}, Query: []string{`vm="{{vm}}"`}, Value: 62},
			Rule{Metric: "sanset_vm_write_iops_peak", Labels: map[string]string{"vm": "{{vm}}", "vc": "{{vc}}"}, Query: []string{`vm="{{vm}}"`}, Value: 88},
			Rule{Metric: "sanset_vm_read_kbps", Labels: map[string]string{"vm": "{{vm}}", "vc": "{{vc}}"}, Query: []string{`vm="{{vm}}"`}, Value: 62 * 8},
			Rule{Metric: "sanset_vm_write_kbps", Labels: map[string]string{"vm": "{{vm}}", "vc": "{{vc}}"}, Query: []string{`vm="{{vm}}"`}, Value: 88 * 8},
			// the setting itself, from vCenter's inventory
			Rule{Metric: "sanset_vm_disk_iops_limit", Labels: map[string]string{"vc": "{{vc}}", "vm": "{{vm}}", "disk": "{{root}}"}, Value: 150, Add: true},
			esx("sanset_esx_lun_device_latency_ms", map[string]string{"naa": "{{root_disk_naa}}"}, 0.9),
			port("sanset_mds_port_crc_errors_total", "{{other_switch}}", "{{other_port}}", 3),
		),
		Lab: &Lab{
			Asks: []VarSpec{askDisk, askIOPS, askDir, askDirWin},
			Before: []Step{
				{Where: "PowerCLI (vCenter)", Say: "Write down the disk's IOPS limit now (vSphere Client: VM > Edit Settings > the disk > Limit - IOPs)", Cmd: "Connect-VIServer {{vc_host}}\nGet-VM -Name '{{vm}}' | Get-VMResourceConfiguration | Select-Object -ExpandProperty DiskResourceConfiguration | Select-Object Key,DiskLimitIOPerSecond,DiskSharesLevel"},
			},
			Do: []Step{
				{Where: "PowerCLI (vCenter)", Say: "Limit the test disk to 150 IOPS (vSphere Client: Limit - IOPs = 150)", Cmd: "$vm = Get-VM -Name '{{vm}}'\n$vm | Get-VMResourceConfiguration | Set-VMResourceConfiguration -Disk (Get-HardDisk -VM $vm -Name '{{test_disk}}') -DiskLimitIOPerSecond 150",
					Act: &Act{Kind: "vc-disk-iops", System: "{{vc}}", Params: map[string]string{"vm": "{{vm}}", "disk": "{{test_disk}}", "iops": "150"}}},
				linuxLoad("gd-load-9", "randrw --rwmixread=70", "8k", 64, 4),
				winLoad("randrw", "8K", 64, 4),
			},
			Undo: append([]Step{
				{Where: "PowerCLI (vCenter)", Say: "Put the limit back (-1 = unlimited)", Cmd: "$vm = Get-VM -Name '{{vm}}'\n$vm | Get-VMResourceConfiguration | Set-VMResourceConfiguration -Disk (Get-HardDisk -VM $vm -Name '{{test_disk}}') -DiskLimitIOPerSecond {{prev_iops}}"},
			}, stopLoad...),
			Safety: []string{"Only the test disk of VM {{vm}} changes."},
			Wait:   "Aria every 5 minutes: SANset sees the queued I/O within 5-10 minutes.",
		},
	},
	{
		ID: "starved-cpu", Title: "Starved", Level: "easy", Platforms: []string{}, Minutes: 10,
		Story: "\"{{vm}} has felt slow for about an hour. Disk latency in the guest looks high too.\"",
		Cause: "host-cpu", Accept: []string{"host-guest"}, Where: "host",
		NoRoot:  "the cause is a setting on the game VM itself (its CPU limit): the VM step shows it next to CPU ready, and the fix names it; there is no other object to pick.",
		Fix:     "Remove the CPU limit on the VM in vCenter (Edit Settings > CPU > Limit: Unlimited), or raise it to what the guest needs.",
		Explain: "The VM has a CPU limit far below what it uses. It waits for CPU (CPU ready about 17%) while the host itself has CPU to spare and its other VMs do not wait: not an overcommitted host, not too many vCPUs, but a cap on this VM. The guest also handles its I/O completions late, so disk latency inside the guest looks high, while ESXi's own disk latency for the VM (vSCSI) rose only a little and the SAN is clean.",
		Hints: []string{
			"The SAN is clean all the way down.",
			"Look at the VM and host step, beyond latency.",
			"Is the host short of CPU, or only this VM?",
		},
		// vCenter's own event (a vcenter source reads VmReconfiguredEvent): who set the limit, and when.
		Changes: []ChangeRow{{At: 0, Kind: "vcevent", Action: "reconfigured", Object: "{{vm}}", Detail: "Reconfigure VM by CORP\\app-admin: CPU limit unlimited → 600 MHz",
			Refs: []string{"vm:{{vc}}/{{vm}}", "host:{{vc}}/{{host}}"}}},
		Sim: append(vmSlow(7, 6),
			Rule{Metric: "sanset_vm_cpu_ready_pct", Labels: map[string]string{"vm": "{{vm}}", "vc": "{{vc}}"}, Value: 17},
			Rule{Metric: "sanset_vm_cpu_limit_mhz", Labels: map[string]string{"vc": "{{vc}}", "vm": "{{vm}}"}, Value: 600, Add: true},
		),
		Lab: &Lab{
			Asks: []VarSpec{askCPU, askDir},
			Before: []Step{
				{Where: "PowerCLI (vCenter)", Say: "Write down the VM's CPU limit now", Cmd: "Connect-VIServer {{vc_host}}\nGet-VM -Name '{{vm}}' | Get-VMResourceConfiguration | Select-Object VM,CpuLimitMhz"},
			},
			Do: []Step{
				{Where: "PowerCLI (vCenter)", Say: "Limit the VM to 300 MHz", Cmd: "Get-VM -Name '{{vm}}' | Get-VMResourceConfiguration | Set-VMResourceConfiguration -CpuLimitMhz 300",
					Act: &Act{Kind: "vc-cpu-limit", System: "{{vc}}", Params: map[string]string{"vm": "{{vm}}", "mhz": "300"}}},
				{Where: "Test VM (Linux)", Say: "Keep the CPUs busy and do some I/O", Cmd: "stress-ng --cpu 0 --timeout 30m &\nmkdir -p {{test_dir}} && fio --name=gd-load-1 --directory={{test_dir}} --size=4G --direct=1 --ioengine=libaio --rw=randrw --bs=8k --iodepth=8 --numjobs=2 --time_based --runtime=1800"},
			},
			Undo: []Step{
				{Where: "PowerCLI (vCenter)", Say: "Put the limit back", Cmd: "Get-VM -Name '{{vm}}' | Get-VMResourceConfiguration | Set-VMResourceConfiguration -CpuLimitMhz {{prev_cpu_limit}}"},
				{Where: "Test VM (Linux)", Say: "Stop the load", Cmd: "pkill stress-ng; pkill fio; rm -f {{test_dir}}/gd-load-*"},
			},
			Safety: []string{"Only VM {{vm}} changes."},
			Wait:   "Aria every 5 minutes: within 5-10 minutes.",
		},
	},
	{
		ID: "dirty-fibre", Title: "Dirty fibre", Level: "hard", Platforms: []string{"fc", "ucs"}, Minutes: 20,
		Story: "\"{{vm}} has been slower for about an hour, with short freezes now and then.\"",
		Cause: "fi-port-errors", AcceptFull: []string{"fab-crc"}, Accept: []string{"path-dead-events", "fab-credit-loss"}, Where: "fi", AcceptWhere: []string{"switch"},
		Root:    &Root{Kind: "pc-member", Ask: "Which link between the fabric interconnect and the switch corrupts frames?"},
		Fix:     "Clean or replace the fibre and the optics of that port-channel member at both ends (the MDS port and the FI uplink); the light level tells which end. Until then, shut that member so the others carry its share.",
		Explain: "One member link of the SAN port-channel between the fabric interconnect and the switch corrupts frames: its receive light is far below the others' (a dirty connector or a failing optic), and every bad frame is a CRC error. The port-channel counts the errors of its members, so it shows them too; only one member has them. Each damaged frame fails an I/O that ESXi retries after a timeout, which shows as short freezes rather than steady slowness, for every vHBA whose exchanges ride that member.",
		Hints: []string{
			"Freezes, not steady slowness: something fails and is retried.",
			"Look at the error counters of the links on the path, member by member.",
			"Which link, and what do its optics say?",
		},
		Herrings: []string{"A port in the other fabric runs about 72% busy: high, but it never waits for credits, and it is that busy at this hour every day.",
			"The VM's own backup reads about 600 MB/s: it runs at this hour every day (\"usual at this hour\" in What changed). The load is usual; the pain is new."},
		Spread: []Spread{{Scope: SpreadFIPC, Factor: 0.4}},
		Sim: append(vmSlow(12, 9), davg(10),
			pcRoot("sanset_mds_port_crc_errors_total", 640),
			Rule{Metric: "sanset_mds_sfp_rx_power_dbm", Labels: map[string]string{"instance": "{{root_switch}}", "port": "{{root_member}}"}, Value: -11.6},
			port("sanset_mds_port_crc_errors_total", "{{switch}}", "{{port}}", 640), // the channel sums its members
			daily(port("sanset_mds_port_utilization_ratio", "{{other_switch}}", "{{other_port}}", 0.72)),
			// the VM's nightly backup: usual at this hour, every day
			daily(Rule{Metric: "sanset_vm_read_kbps", Labels: map[string]string{"vm": "{{vm}}", "vc": "{{vc}}"}, Value: 600 * 1024}),
			daily(Rule{Metric: "sanset_vm_read_iops", Labels: map[string]string{"vm": "{{vm}}", "vc": "{{vc}}"}, Value: 2400}),
		),
		Lab: &Lab{
			Needs: []string{"pc_switch", "pc_member"},
			Asks:  []VarSpec{askDir},
			Before: []Step{
				{Where: "MDS CLI", Say: "Note the port's error counters and light levels now", Cmd: "show interface {{pc_member}} counters detailed | include CRC\nshow interface {{pc_member}} transceiver details"},
			},
			Do: []Step{
				{Where: "By hand", Say: "Swap the patch cable on {{pc_switch}} port {{pc_member}} for a known-bad test cable (or a dirty connector), so frames get corrupted. Do not bend or damage production fibre."},
				linuxLoad("gd-load-3", "randrw --rwmixread=50", "64k", 16, 4),
			},
			Undo: append([]Step{
				{Where: "By hand", Say: "Put the good cable back (clean both connectors)."},
				{Where: "MDS CLI", Say: "Check the errors stopped growing", Cmd: "show interface {{pc_member}} counters detailed | include CRC"},
			}, stopLoad[0]),
			Safety: []string{"Only on a member of a test FI's port-channel: the other members and the other fabric keep the blades connected."},
			Wait:   "MDS counters every 5 minutes.",
		},
	},
	{
		ID: "queue-full", Title: "The array says wait", Level: "hard", Platforms: []string{"fc", "pmax"}, Minutes: 20,
		Story: "\"For about an hour {{vm}} gets slow in bursts. The array graphs look fine on average.\"",
		Cause: "host-queue-full", Accept: []string{"host-queue", "host-kavg"}, Where: "array-port", AcceptWhere: []string{"host"},
		Root:    &Root{Kind: "arrayport-vm", Ask: "Which VM, on any host using the same array port, floods it?"},
		Fix:     "Cap the flooding VM's I/O (a disk IOPS limit) or move its devices to other array ports, and turn on adaptive queue depth on the hosts that use the port so they back off together.",
		Explain: "A VM on one of the hosts zoned to the same array port keeps more commands in flight than the port has slots for (bursts of more than a hundred outstanding I/Os). The port answers QUEUE FULL (D:0x28) to every host that sends it more, and ESXi's adaptive queue depth halves the device's queue each time and grows it back slowly, so every VM behind the port, {{vm}} too, waits in bursts. Averages hide it; the host logs and the VMs' peaks show it.",
		Hints: []string{
			"Averages look fine. Read the host's log.",
			"What does SCSI status D:0x28 mean, and who sends it?",
			"Who else uses that array port, and whose peaks are huge?",
		},
		Sim: slices.Concat(vmSlow(13, 10), []Rule{davg(11)},
			rootLoad(5200, 3800, 8),
			[]Rule{rootVM("sanset_vm_write_iops_peak", 61000), rootVM("sanset_vm_read_iops_peak", 24000), rootVM("sanset_vm_outstanding_io", 96)}),
		Logs: []LogLine{{App: "vmkernel", Msg: "NMP: nmp_ThrottleLogForDevice:3893: Cmd 0x2a (0x45d8c, 20998#N) to dev \"{{naa}}\" on path \"vmhba2:C0:T1:L4\" Failed: H:0x0 D:0x28 P:0x0 Invalid sense data: 0x0 0x0 0x0. Act:NONE",
			Every: 20 * time.Second, Hosts: "{{host}},{{root_host}}"}},
	},
	{
		ID: "the-ceiling", Title: "The ceiling", Level: "easy", Platforms: []string{"pmax"}, Minutes: 10,
		Story: "\"For about an hour {{vm}} has not got past a fixed number of IOPS, however hard the app pushes.\"",
		Cause: "pmax-io-limit", Where: "array",
		NoRoot: "The cause names the setting (the host I/O limit on the VM's own storage group); the root question is its value and when it was set, " +
			"read on the storage group step (\"Load against its host I/O limit\") and in What changed.",
		Fix: "Raise the storage group's host I/O limit above what its devices need at their busiest (their usual peak plus a margin), or remove it.",
		Explain: "Someone set a host I/O limit on the storage group about an hour ago, well under what the group usually does. The group's devices together want more than that, so PowerMax holds every I/O " +
			"over the limit back on purpose: the group's IOPS sit flat at the limit, and each VM in it, {{vm}} too, gets only its share. No port, director or disk is busy.",
		Hints:  []string{"The array is where the time goes.", "Look at the storage group step.", "Its load against its limit."},
		Spread: []Spread{{Scope: SpreadSG, Factor: 0.8}},
		Sim: slices.Concat(vmSlow(10, 7), []Rule{davg(9)},
			// the setting itself: a host I/O limit someone put on the storage group, 40% under its usual load
			pmCeiling(0.6)),
	},
	{
		ID: "rebuild", Title: "After the failure", Level: "medium", Platforms: []string{"pflex"}, Minutes: 15,
		Story: "\"{{vm}} and a few others got slower an hour ago. Nobody touched anything.\"",
		Cause: "pf-rebuild", Accept: []string{"pf-degraded"}, Where: "backend",
		Root: &Root{Kind: "sds", Ask: "Which SDS failed?"},
		Fix:  "Let the rebuild finish (or lower its I/O priority), and bring the failed node back or replace it.",
		Explain: "One SDS of the protection domain dropped out about an hour ago. PowerFlex rebuilds the copies it held on the other SDSs: the data with one copy only shrinks " +
			"as the rebuild runs, and the rebuild traffic competes with application I/O on every volume of the pool, {{vm}}'s too.",
		Hints:  []string{"Many volumes slow at once, in one pool.", "Look at the PowerFlex pool step.", "Then the SDS rows: which one is not up?"},
		Spread: []Spread{{Scope: SpreadPool, Factor: 0.7}},
		Inv:    []InvRule{{Kind: InvSDSDown, Args: map[string]string{"system": "{{pf_system}}", "sds": "{{root}}"}}},
		Sim: slices.Concat(vmSlow(9, 8), []Rule{
			davg(8),
			{Metric: "sanset_powerflex_pool_rebuild_bytes_per_second", Labels: map[string]string{"system": "{{pf_system}}", "pool": "{{pf_pool}}"}, Value: 420e6},
			// the data with one copy only shrinks as the rebuild runs
			{Metric: "sanset_powerflex_pool_degraded_bytes", Labels: map[string]string{"system": "{{pf_system}}", "pool": "{{pf_pool}}"}, Value: 1400 << 30, Add: true, Until: 20 * time.Minute},
			{Metric: "sanset_powerflex_pool_degraded_bytes", Labels: map[string]string{"system": "{{pf_system}}", "pool": "{{pf_pool}}"}, Value: 900 << 30, Add: true, From: 20 * time.Minute, Until: 40 * time.Minute},
			{Metric: "sanset_powerflex_pool_degraded_bytes", Labels: map[string]string{"system": "{{pf_system}}", "pool": "{{pf_pool}}"}, Value: 450 << 30, Add: true, From: 40 * time.Minute},
			// the failed SDS stops reporting its disks
			{Metric: "sanset_powerflex_sds_disk_write_latency_ms", Labels: map[string]string{"system": "{{pf_system}}", "sds": "{{root}}"}, Drop: true},
			// the collector's live SDS state (sdsStates, powerflex/collector.go): it appears as Disconnected
			{Metric: "sanset_powerflex_sds_state", Labels: map[string]string{"system": "{{pf_system}}", "sds": "{{root}}", "state": "Disconnected"}, Value: 1, Add: true},
			{Metric: "sanset_powerflex_volume_write_latency_ms", Labels: map[string]string{"system": "{{pf_system}}", "volume": "{{pf_volume}}"}, Value: 8},
			{Metric: "sanset_powerflex_volume_read_latency_ms", Labels: map[string]string{"system": "{{pf_system}}", "volume": "{{pf_volume}}"}, Value: 7},
		}),
	},
}
