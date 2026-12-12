package gameday

import "slices"

// Games about the VM's own settings in vCenter: a snapshot left behind, an
// IOPS limit on a disk, memory swapped to disk, a datastore filling up. The
// SAN is clean in all four; only the step "VM configuration (vCenter)" shows
// the cause (api diagnose_vmconf.go). On site that step needs a vcenter
// source; the simulated game lays the numbers over any VM.

func init() {
	catalogue = append(catalogue, vmConfGames...)
	for _, c := range []Choice{
		{"host-vm-swap", "ESXi swaps the VM's memory to disk"},
		{"host-vm-snapshot", "The VM runs on snapshot delta disks"},
		{"host-ds-full", "The VM's datastore is nearly full"},
	} {
		if !slices.ContainsFunc(Causes, func(x Choice) bool { return x.Value == c.Value }) {
			Causes = append(Causes, c)
		}
	}
}

// vmConfRead: the game's vCenter counts as read directly (vcenter source), so
// the VM configuration step shows.
func vmConfRead() Rule {
	return Rule{Metric: "sanset_vcenter_vmconf_vms", Labels: map[string]string{"vc": "{{vc}}"}, Value: 2700, Add: true}
}

// vmConf is one of the VM's own settings the vcenter source exports.
func vmConf(metric string, extra map[string]string, v float64) Rule {
	l := map[string]string{"vm": "{{vm}}", "vc": "{{vc}}"}
	for k, x := range extra {
		l[k] = x
	}
	return Rule{Metric: metric, Query: []string{`vm="{{vm}}"`}, Labels: l, Value: v, Add: true}
}

// queued: I/O piles up in ESXi while the VM waits (under the host-queue limit).
func queued(n float64) Rule {
	return Rule{Metric: "sanset_vm_outstanding_io", Labels: map[string]string{"vm": "{{vm}}", "vc": "{{vc}}"}, Value: n}
}

var vmConfGames = []Scenario{
	{
		ID: "forgotten-snapshot", Title: "The forgotten snapshot", Level: "easy", Platforms: []string{}, Minutes: 10,
		NoRoot: "the snapshot chain is on the game VM itself; the cause and fix name it.",
		Story:  "\"{{vm}} has been sluggish for days and gets worse. The storage team says the array is fine.\"",
		Cause:  "host-vm-snapshot", Accept: []string{"host-guest"}, Where: "host",
		Fix:     "Ask the backup owner, then delete or consolidate the VM's snapshots at a quiet hour.",
		Explain: "A backup job took a snapshot of the VM and never removed it, and later runs added more. The VM now writes to a chain of delta files: every write lands in a growing sparse file and reads may walk the chain, so its latency rises in ESXi while the array answers fast.",
		Hints: []string{
			"The array and the switches answer fast.",
			"Look at the VM's own settings in vCenter, not its load.",
			"Which files does the VM write to?",
		},
		Herrings: []string{herringCRC},
		Sim: append(vmSlow(11, 9), vmConfRead(), vmConf("sanset_vm_snapshot_depth", nil, 4), queued(18),
			port("sanset_mds_port_crc_errors_total", "{{other_switch}}", "{{other_port}}", 3)),
		Clues: []Clue{
			lostBeforeArray("Time is lost before the array, while the array's own steps look fine."),
			whyTab("Find the step \"VM configuration (vCenter)\" and read \"Running on a snapshot (delta disks)\".",
				"The VM runs on several delta disks: it has been on a snapshot for a long time.", "vm-config", "Running on a snapshot"),
			{Do: "Ask who takes snapshots of this VM.", Look: "A backup job snapshots it and the old snapshots were never deleted.",
				Means: "Answer: the VM runs on snapshots, on the host. Fix: delete or consolidate them at a quiet hour."},
		},
	},
	{
		ID: "memory-on-disk", Title: "Memory on disk", Level: "medium", Platforms: []string{}, Minutes: 15,
		NoRoot: "the swapping is the game VM's own; the cause and fix name the host memory setting.",
		Story:  "\"{{vm}} freezes for seconds at a time and the guest shows high disk latency. Nothing changed in the application.\"",
		Cause:  "host-vm-swap", Accept: []string{"host-guest"}, Where: "host",
		Fix:     "Remove the VM's memory limit, or vMotion it to a host with free memory.",
		Explain: "Someone put a memory limit on the VM below what it uses (or its host ran short of RAM). ESXi swapped part of the VM's memory to its swap file on the datastore and now reads it back from disk: the guest stalls on its own memory, which it sees as slow disks. The array and the fabric answer fast.",
		Hints: []string{
			"The SAN answers fast all the way down.",
			"What else does ESXi write to the datastore for a VM?",
			"Memory.",
		},
		Herrings: []string{herringCRC},
		// vCenter's own event (VmReconfiguredEvent): the memory limit set below what the VM uses (What changed).
		Changes: []ChangeRow{{At: -600e9 /* 10 min */, Kind: "vcevent", Action: "reconfigured", Object: "{{vm}}", Detail: "Reconfigure VM by CORP\\app-admin: memory limit unlimited → 4096 MB",
			Refs: []string{"vm:{{vc}}/{{vm}}", "host:{{vc}}/{{host}}"}}},
		Sim: append(vmSlow(10, 9), vmConfRead(), vmConf("sanset_vm_mem_swapin_mbps", nil, 5), vmConf("sanset_vm_mem_swapped_mb", nil, 6144),
			vmConf("sanset_vm_mem_balloon_mb", nil, 2048), queued(16),
			port("sanset_mds_port_crc_errors_total", "{{other_switch}}", "{{other_port}}", 3)),
		Clues: []Clue{
			lostBeforeArray("Time is lost before the array; the fabric and the array look fine."),
			whyTab("Find the step \"VM configuration (vCenter)\" and read \"Memory swapped in from disk\".",
				"ESXi reads the VM's memory back from its swap file at several MB a second.", "vm-config", "Memory swapped in"),
			{Do: "Ask why ESXi swaps this VM.", Look: "The VM has a memory limit below what it uses, or its host is short of RAM (ballooning).",
				Means: "Answer: memory swapped to disk, on the host. Fix: remove the memory limit or move the VM to a host with free memory."},
		},
	},
	{
		ID: "no-room-ds", Title: "No room left", Level: "easy", Platforms: []string{}, Minutes: 10,
		NoRoot: "the full datastore is the game VM's own, which the VM configuration step names; the cause and fix name it.",
		Story:  "\"{{vm}} hangs now and then for a few seconds, worse every day.\"",
		Cause:  "host-ds-full", Accept: []string{"host-guest"}, Where: "host",
		Fix:     "Free space on the datastore: delete old snapshots, Storage vMotion VMs away, or grow the LUN and the VMFS.",
		Explain: "The VM's datastore is 98% full. Thin disks and snapshot deltas grow on every write to new blocks; each time there is no room, ESXi pauses the VM until the space is found. The array's pool has room: only the VMFS is full.",
		Hints: []string{
			"The array answers fast and its pool has room.",
			"Where do the VM's files live?",
			"How full is it?",
		},
		Herrings: []string{herringCRC},
		Sim: append(vmSlow(10, 8), vmConfRead(), queued(22),
			Rule{Metric: "sanset_datastore_capacity_bytes", Labels: map[string]string{"vc": "{{vc}}", "datastore": "{{datastore}}"}, Value: 4 << 40, Add: true},
			Rule{Metric: "sanset_datastore_free_bytes", Labels: map[string]string{"vc": "{{vc}}", "datastore": "{{datastore}}"}, Value: 80 << 30, Add: true},
			port("sanset_mds_port_crc_errors_total", "{{other_switch}}", "{{other_port}}", 3)),
		Clues: []Clue{
			lostBeforeArray("Time is lost before the array; the array answers fast."),
			whyTab("Find the step \"VM configuration (vCenter)\" and read \"Datastore free space\" for {{datastore}}.",
				"It has 2% free: thin disks, snapshots and swap files cannot grow.", "vm-config", "Datastore free space"),
			{Do: "Ask what fills the datastore.", Look: "Thin disks and old snapshots grew until it was nearly full.",
				Means: "Answer: the datastore is full, on the host. Fix: free space (snapshots, Storage vMotion) or grow it."},
		},
	},
}
