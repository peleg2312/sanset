package gameday

import (
	"slices"
	"time"
)

// Round 4 games (research/gameday-cases.md sections 3 and 4): a PowerFlex
// client cut off on one host, an array busy with copies no VM sends, a
// NetApp volume that filled and took its LUN offline, a NetApp node carrying
// its partner, synchronous replication slowing writes only, and a UCS
// upgrade that left a vHBA logged out before the second half. Simulated
// only. They go after every other catalogue file (clues.go's init appends
// them), so the earlier case numbers do not move.

// round4Causes: the causes these games need in the player's list.
var round4Causes = []Choice{
	{"pf-sdc-disconnected", "A host's PowerFlex client (SDC) lost its MDM connection"},
	{"pmax-xcopy", "PowerMax storage group busy copying inside the array (VAAI XCOPY)"},
	{"na-ems-space", "A NetApp volume ran out of space (ONTAP event)"},
	{"na-ems-lun", "ONTAP changed a LUN's state (offline or online)"},
	{"na-takeover", "A NetApp node runs alone: its HA partner is taken over"},
	{"pmax-rdf-director", "PowerMax SRDF directors busy: synchronous writes queue in them"},
	{"pmax-srdf-sync", "Every write waits for the remote array (SRDF/S)"},
	{"pmax-fe-queue", "PowerMax front-end director queues full"},
}

// round4Teaches: what each game teaches (teaches.go), kept here so teaches.go only grows by its own lines.
var round4Teaches = map[string]teach{
	"pf-out-of-touch":         {[]string{"PowerFlex", "ESXi", "VM"}, "Checking PowerFlex client state per host when only one host's VMs suffer, not just pool health."},
	"pm-moving-house":         {[]string{"PowerMax", "ESXi", "VM"}, "Seeing that an array can be busy with work that no VM's own I/O graph shows."},
	"na-gone-dark":            {[]string{"NetApp", "ESXi", "VM"}, "Reading what a lost device in the host log says, and where to look next."},
	"na-carrying-two":         {[]string{"NetApp", "ESXi"}, "Reading NetApp HA pair state and knowing which host-side symptoms follow from it."},
	"pm-two-arrays-one-write": {[]string{"PowerMax"}, "Following a write past the local array when only writes are slow."},
	"ucs-half-upgraded":       {[]string{"UCS", "MDS", "ESXi"}, "Checking path redundancy before the second half of a rolling change."},
}

func init() {
	InvKinds = append(InvKinds, InvSDCDown)
	for id, t := range round4Teaches {
		teaches[id] = t
	}
	for _, c := range round4Causes {
		if !slices.ContainsFunc(Causes, func(x Choice) bool { return x.Value == c.Value }) {
			Causes = append(Causes, c)
		}
	}
}

// appendRound4 puts the round 4 games at the end of the catalogue; called
// from clues.go's init, which runs after every catalogue_*.go file's.
func appendRound4() {
	for _, s := range round4Games {
		if !slices.ContainsFunc(catalogue, func(x Scenario) bool { return x.ID == s.ID }) {
			catalogue = append(catalogue, s)
		}
	}
}

// emsEvent is an ONTAP EMS event (Harvest ems_events) on the game's volume,
// raised from the rule's From on.
func emsEvent(message, severity string) Rule {
	return Rule{Metric: "ems_events", Labels: map[string]string{"cluster": "{{na_cluster}}", "node": "{{na_node}}", "svm": "{{na_svm}}",
		"volume": "{{na_volume}}", "message": message, "severity": severity}, Value: 1, Add: true}
}

// rdfGroup is an RDF group the game's storage group is put in when the
// source has none for it (an added series; a group already in SRDF/S keeps
// its own, the lowest number wins), so its number names nothing real.
const rdfGroup = "40"

var round4Games = []Scenario{
	{
		ID: "pf-out-of-touch", Title: "Out of touch", Level: "medium", Platforms: []string{"pflex"}, Minutes: 20,
		Story: "\"{{vm}} and the other VMs on its ESXi host have stalled now and then for about an hour. VMs on the cluster's other hosts, on the same volumes, are fine.\"",
		Cause: "pf-sdc-disconnected", Where: "host", AcceptWhere: []string{"ipnet"},
		NoRoot: "the disconnected client is the game host's own (one per host and PowerFlex system), which the step \"PowerFlex client (SDC) on the host\" names.",
		Fix:    "Reconnect the host's PowerFlex client to the MDM (its MDM address list, the data network from the host to the MDMs), and hold any further PowerFlex maintenance until every client is connected.",
		Explain: "The PowerFlex client (SDC) on {{host}} lost its connection to the metadata manager (MDM). It keeps sending I/O by its last map of where the data lives. " +
			"The SDS maintenance that finished a little earlier started a rebalance, so parts of that map are now wrong: those I/Os fail and are retried, and every VM on this host stalls while the hosts whose clients are connected are fine. " +
			"The rebalance traffic is real and shared by every host of the pool; only this host suffers from it, because its client cannot learn where the data moved. The next change could drop the datastore on this host.",
		Herrings: []string{"Rebalance traffic in the pool (about 70 MB/s, amber): real, it began when the maintenance ended, but every host of the pool shares it and only this one stalls."},
		Spread:   []Spread{{Scope: SpreadHost, Factor: 0.8}},
		Inv:      []InvRule{{Kind: InvSDCDown, Args: map[string]string{"host": "{{host}}", "vc": "{{vc}}", "system": "{{pf_system}}"}}},
		Changes: []ChangeRow{{At: -20 * time.Minute, Kind: "powerflex", Action: "changed", Object: "protection domain of pool {{pf_pool}}",
			Detail: "SDS maintenance mode ended on {{pf_system}}; rebalance started", Refs: []string{"pflex:{{pf_system}}/{{pf_volume}}", "lun:{{naa}}"}}},
		Sim: slices.Concat(vmSlow(16, 12), []Rule{davg(15),
			from(pfPool("rebalance_bytes_per_second", 70<<20), -20*time.Minute),
		}),
		Clues: []Clue{
			whyTab("Read the VM's \"Write latency\" in the first step, then \"Write latency\" in the step \"PowerFlex volume\".",
				"The VM waits long, but the volume answers PowerFlex's own clients in its usual time: the I/O is lost between this host and the SDSs.", "vm", "Write latency"),
			{Page: pageIOPS, Do: "Open the Hosts and VMs list for the host {{host}} (its VMs), and compare with VMs on the same PowerFlex volume on other hosts.",
				Look:  "Every VM on this host is slow; VMs on the same volumes elsewhere are not.",
				Means: "Something of this host's own, between it and PowerFlex, not the pool."},
			{Page: whyPage, Do: "Go down to the step \"PowerFlex client (SDC) on the host\".",
				Look:  "The host's SDC reads Disconnected from the MDM, with the VM's volumes behind it.",
				Means: "Answer: the host's PowerFlex client is cut off from the MDM; after the rebalance it sends I/O on a stale map. Fix: reconnect it before any more PowerFlex work.",
				Hop:   "pf-sdc", Check: "Volumes behind a disconnected SDC"},
		},
	},
	{
		ID: "pm-moving-house", Title: "Moving house", Level: "medium", Platforms: []string{"pmax"}, Minutes: 20,
		Story: "\"{{vm}} and the VMs next to it got slow about an hour ago. No application changed, and the VMs' own I/O graphs look the same as always.\"",
		Cause: "pmax-xcopy", Accept: []string{"pmax-group"}, Where: "array",
		NoRoot: "the copies run in the game VM's own storage group, which the step names; which vCenter task started them (a Storage vMotion, a clone) is not read by SANset.",
		Fix:    "Limit how many Storage vMotions and clones run at once, and move bulk migrations out of business hours.",
		Explain: "Someone started Storage vMotions or clones to or from this storage group's datastores. ESXi hands those copies to the array (VAAI XCOPY), so the array copies hundreds of MB/s " +
			"inside itself while no VM's own I/O goes up. The copy shares the devices, cache and directors with the VMs, so their reads and writes wait. " +
			"A few minutes after the copies began, the front-end director queues filled too: a side effect of the copy, not a lack of ports.",
		Herrings: []string{"A front-end director's queues are full (about 92% used): real, but they filled minutes after the copies began, because of them; more ports would not help."},
		Spread:   []Spread{{Scope: SpreadSG, Factor: 0.8}},
		Sim: slices.Concat(vmSlow(10, 8), []Rule{davg(9.5),
			pmGroup("write_response_time", 9),
			pmGroup("read_response_time", 7),
			added(pmGroup("xcopy_mb", 850)),
			from(pmDir("queue_depth_utilization", "pmax_dir_1", 92, false), 8*time.Minute),
		}),
		Clues: []Clue{
			whyTab("Compare the VM's IOPS and MB/s in the first step with an hour ago, and read the step \"PowerMax storage group\".",
				"The VM sends what it always did, yet the group answers slowly: the array is busy with something no VM's I/O shows.", "group", "Write response"),
			{Page: whyPage, Do: "In the step \"PowerMax storage group\", read every row, not only the response times.",
				Look:  "\"VAAI XCOPY\" is hundreds of MB/s, many times its normal.",
				Means: "The array copies data inside itself for ESXi (Storage vMotion, clones), on the same devices as the VMs.", Hop: "group", Check: "VAAI XCOPY"},
			{Do: "Open vCenter's recent tasks for the datastores of the group (Monitor > Tasks), and the step \"PowerMax front end\".",
				Look:  "Storage vMotions and clones run since about an hour ago; the director queues filled a few minutes after them.",
				Means: "Answer: the array is busy with XCOPY copies, in the storage group; the full director queues are their side effect. Fix: fewer copies at once, out of business hours."},
		},
	},
	{
		ID: "na-gone-dark", Title: "Gone dark", Level: "medium", Platforms: []string{"netapp"}, Minutes: 20,
		Story: "\"{{vm}} and other VMs on its datastore froze and logged disk errors about an hour ago, and still hang now and then. vSphere shows plenty of free space on that datastore.\"",
		Cause: "na-ems-space", Accept: []string{"na-ems-lun"}, Where: "array",
		NoRoot: "the full volume is the one that holds the game VM's own LUN, which the step \"ONTAP events (EMS)\" names.",
		Fix:    "Grow the NetApp volume or delete old snapshots, bring the LUN back online and rescan the hosts; then turn on volume autosize and snapshot autodelete so it cannot fill again.",
		Explain: "The NetApp volume {{na_volume}} that holds the LUN ran out of space (snapshots grew while autosize was off). A thin LUN in a full volume cannot take new writes, " +
			"so ONTAP took it offline to protect it, and the ESXi hosts saw the device disappear: their I/O failed and the VMs froze. " +
			"The free space vSphere shows is inside the datastore (VMFS); the space that ran out is the NetApp volume's under it. The dead paths in the host log are the effect: the LUN went away on every path at once, the fabric is fine.",
		Herrings: []string{
			"The ESXi log shows the device lost on every path at once, which looks like a fabric outage: the switches and links are fine; the array took the LUN away.",
			"The datastore's free space in vSphere: it counts VMFS blocks, not the NetApp volume under the LUN.",
		},
		Sim: slices.Concat(vmSlow(26, 19), []Rule{davg(25),
			naLUN("lun_avg_write_latency", 24), naLUN("lun_avg_read_latency", 17),
			emsEvent("wafl.vol.full", "alert"),
			from(emsEvent("LUN.offline", "notice"), 2*time.Minute),
		}),
		Logs: []LogLine{
			{App: "vobd", Msg: "[esx.problem.scsi.device.state.permanentloss] Device: {{naa}} has been removed or is permanently inaccessible. Affected datastores (if any): {{datastore}}.", Once: true, Before: -2 * time.Minute},
			{App: "vobd", Msg: "[vob.scsi.scsipath.pathstate.dead] scsiPath vmhba2:C0:T0:L4 changed state from on to dead", Once: true, Before: -2 * time.Minute},
			{App: "vobd", Msg: "[vob.scsi.scsipath.pathstate.dead] scsiPath vmhba3:C0:T0:L4 changed state from on to dead", Once: true, Before: -2 * time.Minute},
		},
		Clues: []Clue{
			whyTab("Compare the VM's \"Write latency\" with the same number in the step \"NetApp LUN\".",
				"Nearly all of the VM's wait is inside the NetApp array, not on the way to it.", "na-lun", "Write latency"),
			{Page: whyPage, Do: "Read the step \"ESXi log (syslog)\": what the host logged, and on how many paths.",
				Look:  "The device was lost on every path in the same second.",
				Means: "One bad link takes one path; every path at once means the device itself went away. Ask the array why.", Hop: "log", Check: "All paths down"},
			{Page: whyPage, Do: "Go to the step \"ONTAP events (EMS)\".",
				Look:  "ONTAP logged the LUN's volume as full (still active), and the LUN going offline right after.",
				Means: "Answer: the NetApp volume under the LUN ran out of space and ONTAP took the LUN offline. Fix: grow the volume or free snapshots, bring the LUN online, turn on autosize.",
				Hop:   "na-events", Check: "Event"},
		},
	},
	{
		ID: "na-carrying-two", Title: "Carrying two", Level: "medium", Platforms: []string{"netapp"}, Minutes: 20,
		Story: "\"Everything on the NetApp has been slow for about an hour, {{vm}} too. The ESXi team sees lost paths and blames the switches.\"",
		Cause: "na-takeover", Accept: []string{"na-node"}, Where: "backend", AcceptWhere: []string{"array-port"},
		NoRoot: "the node left running is the one that owns the game VM's LUN, and its partner is the only other node of the pair; the step \"NetApp HA pair and aggregate space\" names both.",
		Fix:    "Find why the partner node went down, give its storage back once it is healthy, and keep each node of the pair under the load it can carry for both.",
		Explain: "The HA partner of {{na_node}} was taken over: {{na_node}} now serves both nodes' LUNs with one CPU, one NVRAM and its own ports. " +
			"Every LUN of the pair slows down, {{vm}}'s too. The paths the hosts lost are the partner's: its LIFs went down with it, so ESXi logged them dead. " +
			"The fabric is fine; the place to look is the array, which runs on half its nodes.",
		Herrings: []string{"Dead paths in the ESXi log, all at one minute: they are the taken-over node's LIFs, not a switch or a cable."},
		Spread:   []Spread{{Scope: SpreadArray, Factor: 0.6}},
		Sim: slices.Concat(vmSlow(14, 11), []Rule{davg(13),
			naLUN("lun_avg_write_latency", 13), naLUN("lun_avg_read_latency", 10),
			naNode("node_cpu_busy", 88),
			naNode("headroom_cpu_current_utilization", 128),
			{Metric: "node_labels", Labels: map[string]string{"cluster": "{{na_cluster}}", "node": "{{na_partner}}", "ha_partner": "{{na_node}}", "state": "taken_over"}, Value: 1, Add: true},
			{Metric: "node_new_status", Labels: map[string]string{"cluster": "{{na_cluster}}", "node": "{{na_partner}}"}, Value: 0, Add: true},
		}),
		Logs: []LogLine{
			{App: "vobd", Msg: "[vob.scsi.scsipath.pathstate.dead] scsiPath vmhba2:C0:T2:L4 changed state from on to dead", Once: true, Before: -1 * time.Minute},
			{App: "vobd", Msg: "[vob.scsi.scsipath.pathstate.dead] scsiPath vmhba3:C0:T2:L4 changed state from on to dead", Once: true, Before: -1 * time.Minute},
		},
		Clues: []Clue{
			whyTab("Compare the VM's \"Write latency\" with the same number in the step \"NetApp LUN\".",
				"The time is spent inside the NetApp array: the switches would add time before it, not in it.", "na-lun", "Write latency"),
			{Page: whyPage, Do: "Read the step \"ESXi log (syslog)\": which paths died, and when.",
				Look:  "Paths died in one burst, on both fabrics, about an hour ago.",
				Means: "Both fabrics at the same minute is not a cable or a switch: the targets went away. Which targets?", Hop: "log", Check: "Paths dead"},
			{Page: whyPage, Do: "Go to the step \"NetApp HA pair and aggregate space\".",
				Look:  "\"Nodes' work it carries\" reads 2: the LUN's node runs alone, its partner taken over.",
				Means: "Answer: a NetApp HA takeover; one node carries the pair's work, and the dead paths are the partner's LIFs. Fix: give back once the partner is healthy.",
				Hop:   "na-ha", Check: "Nodes' work it carries"},
		},
	},
	{
		ID: "pm-two-arrays-one-write", Title: "Two arrays, one write", Level: "hard", Platforms: []string{"pmax"}, Minutes: 25,
		Story: "\"Database commits on {{vm}} have taken three times longer for about an hour. Queries are as fast as ever.\"",
		Cause: "pmax-rdf-director", Accept: []string{"pmax-srdf-sync"}, Where: "array", AcceptWhere: []string{"array-port", "backend"}, // SANset's place is "replication": no layer of its own, every in-array pick that follows it scores
		NoRoot: "the busy SRDF directors serve every synchronous group of the array; the step \"PowerMax SRDF directors\" names them.",
		Fix:    "Spread the RDF groups over more SRDF directors and ports (or add links), and move resyncs or bulk replication jobs off the directors that carry the synchronous groups.",
		Explain: "The storage group is replicated synchronously (SRDF/S): a write is acknowledged only when the remote array has it too. " +
			"The SRDF directors that send those writes are now past 80% busy, so each remote write queues in them before it reaches the link: the remote write time went from under a millisecond to about 9 ms, and every write of the group carries it. " +
			"Reads are served by the local array alone, so they are as fast as ever. Cache write pending rose after the writes slowed: a side effect, under its limit.",
		Herrings: []string{"Cache write pending on the array rose to about 55%: real, but it rose minutes after the writes slowed, because writes wait for the remote array; it is under its limit."},
		Spread:   []Spread{{Scope: SpreadSG, Factor: 0.9}},
		Sim: slices.Concat(vmSlowW(14), []Rule{davg(13),
			pmGroup("write_response_time", 12),
			{Metric: "sanset_powermax_srdf_state", Labels: map[string]string{"array": "{{pmax_array}}", "sg": "{{pmax_sg}}", "rdf_group": rdfGroup, "mode": "Synchronous", "state": "Synchronized"}, Value: 1, Add: true, From: -8 * 24 * time.Hour},
			{Metric: "sanset_powermax_rdfs_response_time", Labels: map[string]string{"array": "{{pmax_array}}", "rdf_group": rdfGroup}, Value: 0.7, Add: true, From: -8 * 24 * time.Hour},
			// every synchronous RDF group of the array waits in the same directors (the demo's own groups too)
			{Metric: "sanset_powermax_rdfs_response_time", Labels: map[string]string{"array": "{{pmax_array}}"}, Value: 9},
			{Metric: "sanset_powermax_rdf_director_percent_busy", Labels: map[string]string{"array": "{{pmax_array}}", "id": "RF-1E"}, Value: 91, Add: true},
			{Metric: "sanset_powermax_rdf_director_percent_busy", Labels: map[string]string{"array": "{{pmax_array}}", "id": "RF-2E"}, Value: 86, Add: true},
			{Metric: "sanset_powermax_rdf_director_io_service_time", Labels: map[string]string{"array": "{{pmax_array}}", "id": "RF-1E"}, Value: 7, Add: true},
			{Metric: "sanset_powermax_rdf_director_io_service_time", Labels: map[string]string{"array": "{{pmax_array}}", "id": "RF-2E"}, Value: 6, Add: true},
			from(pmArray("array_percent_cache_wp", 55), 8*time.Minute),
		}),
		Clues: []Clue{
			whyTab("Find the step \"PowerMax storage group\" and compare its write and read response.",
				"Writes are slow, reads are normal: whatever it is, only writes wait.", "group", "Write response"),
			{Page: whyPage, Do: "In the same step, read \"SRDF/S write time\".",
				Look:  "Each write waits about 9 ms for the remote array, far above its normal.",
				Means: "The group is replicated synchronously: a write is done only when the other array has it. The remote leg is slow.", Hop: "group", Check: "SRDF/S write time"},
			{Page: whyPage, Do: "Go to the step \"PowerMax SRDF directors\" just under it.",
				Look:  "The SRDF directors are past 80% busy.",
				Means: "Answer: SRDF/S writes queue in busy SRDF directors, in the array. Fix: spread the RDF groups over more directors or links, move bulk replication off them.",
				Hop:   "pmax-rdf", Check: "SRDF director busy"},
		},
	},
	{
		ID: "ucs-half-upgraded", Title: "Halfway there", Level: "medium", Platforms: []string{"fc", "ucs"}, Minutes: 15,
		Story: "\"The firmware work on one of our fabric interconnects finished about an hour ago, and {{vm}} feels a little slower since. The other one is next on the list. Can we go ahead?\"",
		Cause: "path-dead-events", Where: "fi", AcceptWhere: []string{"host", "switch"},
		NoRoot: "the vHBA that did not log back in is the game host's own on the upgraded FI; the steps \"ESXi log (syslog)\" and \"ESXi multipathing\" name its paths.",
		Fix:    "Do not reboot the other FI yet: reset that vHBA (or reboot the blade) so it logs in again, rescan the host, and check every host behind the FI has paths on both sides first.",
		Explain: "When the upgraded fabric interconnect ({{fi}}) came back, the host's vHBA on it never logged in to the fabric again: its paths stayed dead, and the host runs on the other fabric alone. " +
			"Nothing warns about it, and the VM is only a little slower (half the paths carry all the I/O). Rebooting the second FI now would take away the last paths: every VM on the host would lose its storage. " +
			"The FI itself and its uplinks are healthy; the gap is one vHBA's login.",
		Herrings: []string{herringCRC, "The FI and its uplinks read healthy: the upgrade went fine; one vHBA behind it did not log back in."},
		Inv:      []InvRule{{Kind: InvPathDead, Args: map[string]string{"host": "{{host}}", "vc": "{{vc}}", "wwpn": "{{hba_wwpn}}"}}},
		Changes: []ChangeRow{{At: 5 * time.Minute, Kind: "ucs", Action: "changed", Object: "{{fi}}",
			Detail: "firmware activated, fabric interconnect rebooted", Refs: []string{"host:{{vc}}/{{host}}"}}},
		Sim: append(startAt(10*time.Minute, append(vmSlow(7, 5.5), davg(6))...), port("sanset_mds_port_crc_errors_total", "{{other_switch}}", "{{other_port}}", 4)),
		Logs: []LogLine{
			{App: "vobd", Msg: "[vob.scsi.scsipath.pathstate.dead] scsiPath vmhba2:C0:T0:L4 changed state from on to dead", Once: true, Before: -10 * time.Minute},
			{App: "vobd", Msg: "[vob.scsi.scsipath.pathstate.dead] scsiPath vmhba2:C0:T1:L4 changed state from on to dead", Once: true, Before: -10 * time.Minute},
			{App: "vobd", Msg: "[esx.problem.storage.redundancy.lost] Lost path redundancy to storage device {{naa}}. Path vmhba2:C0:T1:L4 is down. Affected datastores: {{datastore}}.", Once: true, Before: -10 * time.Minute},
		},
		Clues: []Clue{
			whyTab("Read the step \"ESXi log (syslog)\": what the host logged about an hour ago.",
				"Paths died in one burst, right after the interconnect's reboot, and did not come back.", "log", "Paths dead"),
			{Page: whyPage, Do: "Go to the step \"ESXi multipathing\" and read \"Paths\" for the VM's device.",
				Look:  "Half the device's paths are dead: every path through one HBA, the one on the upgraded interconnect.",
				Means: "The host runs on one fabric only. The vHBA on the upgraded FI never logged back in.", Hop: "host-mp", Check: "Paths"},
			{Do: "Open Maintenance impact for the other fabric interconnect (Fabric page > the FI > What breaks if I reboot this).",
				Look:  "The host is on the list of hosts that lose every path.",
				Means: "Answer: dead paths on the upgraded FI's side (a vHBA not logged in), so the other FI cannot be rebooted yet. Fix: get that vHBA logged in and rescan first."},
		},
	},
}
