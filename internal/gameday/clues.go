package gameday

import (
	"maps"
	"net/url"
	"slices"
	"strings"
)

// The way to each answer, page by page. Every clue names the page to open,
// the number to read there and what it tells; the simulated games are
// tested to show each number (TestGameDaySimulated, internal/api).

const whyPage = "/vms/{{vc_q}}/{{vm_q}}?tab=why"

// whyTab: the first stop of every game, the VM's "Why it is slow" tab.
func whyTab(look, means, hop, check string) Clue {
	return Clue{Page: whyPage, Do: "Open {{vm}} (search for it at the top) and pick the tab \"Why it is slow\" (\"Step by step\" in Detective games).",
		Look: look, Means: means, Hop: hop, Check: check}
}

// lostBeforeArray: the VM's latency minus the array's own.
func lostBeforeArray(means string) Clue {
	return whyTab("In the first step, \"VM and ESXi host\", read \"VM minus array (guest, ESXi queue, fabric)\": the milliseconds the I/O spends before it reaches the array.",
		means, "vm", "VM minus array")
}

var clues = map[string][]Clue{
	"quiet-throttle": {
		whyTab("Compare \"Write latency\" in the first step (the VM) with the same number in the step \"NetApp LUN\".",
			"They are almost the same, so nearly all the time is spent inside the NetApp array. The switch ports on the way are not the problem.", "na-lun", "Write latency"),
		{Page: whyPage, Do: "On the same tab, find the step \"Where ONTAP spends the time\".",
			Look:  "Which delay center holds the most milliseconds? It is \"QoS limit (throttle)\".",
			Means: "Disks, node and network inside ONTAP are quiet. The time is spent waiting in a queue that ONTAP adds on purpose.", Hop: "na-where", Check: "Time spent here", Item: "throttle"},
		{Page: "/luns/{{naa}}", Do: "Open the VM's NetApp LUN (click it in the step \"NetApp LUN\") and read the card \"QoS and write alignment\".",
			Look:  "A QoS policy sits on the LUN itself, with a max of a few hundred IOPS, and the LUN runs at that max; its VMs' IOPS fell when the latency rose.",
			Means: "Someone put a QoS policy with a low maximum on the LUN. Answer: NetApp QoS throttle, in the storage array. Fix: take the policy off or raise its maximum.",
			API:   "/api/luns/{{naa}}/netapp-qos", Want: "pg_sql_std"},
	},
	"crooked-writes": {
		whyTab("Compare \"Write latency\" and \"Read latency\" of the VM with the step \"NetApp LUN\".",
			"Writes are slow and reads are fine, and the LUN shows the same write time. So the extra time is spent in the array, but only for writes.", "na-lun", "Write latency"),
		{Page: whyPage, Do: "Stay in the step \"NetApp LUN\" and read its rows one by one.",
			Look:  "\"Misaligned writes\" is far above zero (tens of percent), and the LUN's IOPS rose at the same time while this VM's did not.",
			Means: "ONTAP stores data in 4 KB blocks. A write that starts off the 4 KB grid touches two blocks, so ONTAP has to read before it can write. Someone else on the LUN sends them.", Hop: "na-lun", Check: "Misaligned"},
		{Page: "/o/datastore?vc={{vc_q}}&name={{datastore}}", Do: "Open the datastore {{datastore}} and read \"VMs on this datastore, busiest first\" with \"vs its normal\" and \"Write latency\".",
			Look:  "One VM's IOPS jumped several times its normal, almost all writes, and it has the slowest writes of all.",
			Means: "Its new app writes off the 4 KB grid. Answer: misaligned writes, inside that VM (the LUN shows them); root = that VM. Fix: align its I/O to 4 KB."},
	},
	"wrong-side": {
		whyTab("Read \"Write latency\" in the step \"NetApp LUN\".",
			"The LUN itself is slow, so look inside NetApp.", "na-lun", "Write latency"),
		{Page: whyPage, Do: "Stay in the step \"NetApp LUN\" and read its rows.",
			Look:  "\"I/O through the partner node\" is high. Normally it is close to 0%. The LUN's IOPS is its usual.",
			Means: "The I/O arrives on the node that does not own the LUN and crosses the cluster link to the owner. Every I/O pays that extra hop.", Hop: "na-lun", Check: "partner"},
		{Page: whyPage, Do: "Go to the step \"Array target ports, per path\" and read \"LIF state\" of each LIF.",
			Look:  "Both LIFs on the node that owns the LUN are down; the partner node's LIFs are up.",
			Means: "With the owner's LIFs down, ESXi uses the paths that are left: the partner node's (ALUA non-optimized).", Hop: "tport", Check: "LIF state"},
		{Page: "/history", Do: "Open History (the change log) for the last hours, or the LIF pages, to see when each LIF went down.",
			Look:  "One LIF went down about a quarter of an hour before the other; the VM slowed only when the second one went.",
			Means: "Answer: indirect I/O through the partner node, at the array front end; root = a LIF of the owning node (either of the two counts). Fix: repair their ports and set them up again."},
	},
	"busy-neighbour": {
		whyTab("Read \"Write latency\" in the step \"NetApp LUN\".",
			"The LUN is slow, but its own load is normal. Something next to it is using up the array.", "na-lun", "Write latency"),
		{Page: whyPage, Do: "Find the step \"NetApp node and aggregate\".",
			Look:  "\"Aggregate … headroom used\" is over 100%, and its latency is past the optimal point's.",
			Means: "The aggregate (the disks under the LUN's volume) is past its optimal point. Every volume on it waits.", Hop: "na-node", Check: "headroom"},
		{Page: "/o/netapp-aggr?cluster={{na_cluster}}&aggr={{na_aggr}}", Do: "Open the aggregate {{na_aggr}} (click it in that step) and read \"Volumes on it\" with \"vs its normal\" and \"Rose at\".",
			Look:  "One volume, not this VM's, runs many times its normal IOPS and rose first; its own latency stays low.",
			Means: "That volume fills the aggregate.", API: "/api/obj/netapp-aggr?cluster={{na_cluster}}&aggr={{na_aggr}}", Want: "{{root}}"},
		{Do: "Open that volume and read its VMs.", Look: "One VM on it writes hundreds of MB/s since this VM slowed.",
			Means: "Another volume on the same aggregate is the noisy neighbour. Answer: a noisy neighbour volume, in the array's back end; root = the volume that rose. Fix: move or limit the noisy volume."},
	},
	"narrow-pipe": {
		lostBeforeArray("Many milliseconds are lost before the array. The array is not the problem: look at the fabric and the host."),
		{Page: whyPage, Do: "Find the step \"UCS fabric interconnect\" and read \"Busiest member of\" its port-channel.",
			Look:  "One member link runs near 100% busy while the other members are under a third busy.",
			Means: "The FI's uplinks to the switch are one SAN port-channel (NPV). The channel as a whole is far from full, but one of its links is: every vHBA whose frames land on it waits.", Hop: "fi", Check: "Busiest member"},
		{Page: "/top-ports?by=load&window=1h&q={{pc_switch}}", Do: "Open Top ports, the last hour, and filter on the switch {{pc_switch}}.",
			Look:  "One member of the FI's port-channel is at the top, near line rate and waiting for credits; its siblings are far lower.",
			Means: "That link is the narrow one.", API: "/api/fabric/top?by=load&window=1h&q={{pc_switch}}", Want: "{{root_member}}"},
		{Page: pageMBps, Do: "Open the Hosts and VMs list, filter on the host {{host}} and sort by throughput.",
			Look:  "{{vm}} itself reads more than two gigabytes per second: its backup.",
			Means: "Answer: one member of the FI's port-channel carries more than its share, at the FI uplinks; root = that member link. Fix: bring the link to the others' speed and spread the exchanges, and move the backup to a quieter time."},
	},
	"one-leg-short": {
		whyTab("Find the step \"UCS fabric interconnect\" and read \"Uplinks down\".",
			"One of the FI's uplinks to the switch is down and the ones left are busy.", "fi", "Uplinks down"),
		{Page: "/fabric/fi/{{fi_page}}", Do: "Click the fabric interconnect to open its page and read its uplinks and SAN port-channel.",
			Look:  "One uplink is down; the port-channel runs on fewer members and less speed than it has.",
			Means: "The port-channel between the FI and the MDS lost a leg, so the remaining links carry all of the FI's blades."},
		{Page: "/changes", Do: "Open Changes and look at the last few hours.",
			Look:  "The switch reported one of its ports, a member of that port-channel, going down about an hour ago.",
			Means: "That member is the missing leg.", API: "/api/changes?since=6h", Want: "{{root}}"},
		{Do: "Ask where the missing capacity went.", Look: "Every blade behind the FI is slower, not one VM.",
			Means: "Answer: FI port-channel running on fewer members, at the UCS fabric interconnect; root = the member that is down. Fix: bring it back up (optic, cable, no shutdown)."},
	},
	"ghost-path": {
		whyTab("Find the step \"ESXi log (syslog)\" and read \"Paths dead or lost (last hour)\".",
			"ESXi logged paths going dead under this VM, in one burst.", "log", "Paths dead"),
		{Page: "/events?host={{host_q}}", Do: "Click the path or device in that step to open the Events page for the host.",
			Look:  "Read the log lines: which paths (vmhba…) died and when.",
			Means: "The paths of one HBA went away together while the others stayed. The VM now runs on one fabric."},
		{Page: whyPage, Do: "Find the step \"ESXi multipathing\" and read \"Paths\" for the VM's devices.",
			Look:  "Half the paths of every device are dead, and the switch port shows no errors and stays up.",
			Means: "A path vanishes with a healthy link when the fabric no longer lets the HBA see its targets.", Hop: "host-mp", Check: "Paths"},
		{Page: "/changes", Do: "Open Changes and look at the zoning changes of the last hours.",
			Look:  "A zone of this host's HBA lost a member at the minute the paths died.",
			Means: "Answer: paths dead after a zoning change, in the fabric; root = that zone. Fix: put the member back, activate the zoneset, rescan.", API: "/api/changes?since=6h", Want: "{{root}}"},
	},
	"one-lane-road": {
		whyTab("Find the step \"ESXi multipathing\" and read \"Path policy\" for each of the VM's devices.",
			"One device is not on Round Robin, so ESXi uses one path at a time for it.", "host-mp", "Path policy"),
		{Page: whyPage, Do: "Stay in that step and read \"HBAs on\" the host: the MB/s per HBA.",
			Look:  "One HBA carries far more than the other.",
			Means: "That device's whole load squeezes through one path while the others sit idle."},
		{Do: "Ask who chose one path.", Look: "The path policy is a setting of the device on this host, made in vCenter or by a claim rule.",
			Means: "Answer: path policy not Round Robin, on the ESXi host. Fix: set its path policy back to Round Robin and fix the claim rule's default."},
	},
	"queue-jam": {
		lostBeforeArray("Time is lost before the array, while the array's own steps look fine."),
		{Page: "/vms/{{vc_q}}/{{vm_q}}", Do: "On the VM page, read its IOPS now and how it changed.",
			Look:  "IOPS fell to about 150 about an hour ago and is a flat line, peaks included, while few I/Os are in flight.",
			Means: "Something caps the VM's I/O at a fixed number. Not the array: it is quiet."},
		{Page: whyPage, Do: "Stay in the step \"VM and ESXi host\" and read \"Virtual disk IOPS limit (vCenter)\".",
			Look:  "One of its virtual disks has a limit of 150 IOPS, and the VM does exactly that.",
			Means: "ESXi holds the I/O over the limit back on purpose.", Hop: "vm", Check: "Virtual disk IOPS limit", API: "/api/vms/{{vc_q}}/{{vm_q}}/diagnosis", Want: "{{root}}"},
		{Page: "/vms/{{vc_q}}/{{vm_q}}", Do: "On the VM page, read What changed.",
			Look:  "A \"Reconfigure VM\" row (a vCenter event) at the minute the IOPS fell: who set that disk's IOPS limit from unlimited to 150.",
			Means: "Someone set the limit in vCenter; the row names who and when."},
		{Do: "Ask who set it.", Look: "A limit is a setting on the VM, in vCenter.",
			Means: "Answer: an IOPS limit on the VM's virtual disk, on the host; root = that disk. Fix: remove or raise the disk's IOPS limit in vCenter."},
	},
	"starved-cpu": {
		lostBeforeArray("Time is lost before the array, and the fabric and array look fine."),
		{Page: whyPage, Do: "Stay in the step \"VM and ESXi host\" and read its rows.",
			Look:  "\"CPU ready\" is high (well above 5%), and \"CPU limit (vCenter)\" is set.",
			Means: "The VM waits for CPU before it can even issue or finish its I/O.", Hop: "vm", Check: "CPU ready"},
		{Page: "/hosts/{{vc_q}}/{{host_q}}", Do: "Open the host page: its CPU, and the CPU ready of its other VMs.",
			Look:  "The host's CPU is at its usual level and its other VMs do not wait.",
			Means: "Not a busy host: a cap on this VM. Answer: CPU wait, on the host. Fix: remove the VM's CPU limit in vCenter."},
	},
	"dirty-fibre": {
		lostBeforeArray("Time is lost before the array. Look at the path through the fabric."),
		{Page: whyPage, Do: "Find the step \"UCS fabric interconnect\" and read \"CRC errors at the MDS end\".",
			Look:  "Hundreds of CRC errors in the last hour. A healthy link shows 0.",
			Means: "Frames arrive damaged on a link between the FI and the switch and are sent again, so every lost frame costs time.", Hop: "fi", Check: "CRC errors"},
		{Page: "/top-ports?by=errors&window=1h&q={{pc_switch}}", Do: "Open Top ports, rank by errors over the last hour, and filter on the switch {{pc_switch}}.",
			Look:  "One member of the FI's port-channel has all of the errors (the channel shows their sum); open it: its receive light is far below the others'.",
			Means: "Damaged frames point at the cable or the optics of that one link.", API: "/api/fabric/top?by=errors&window=1h&q={{pc_switch}}", Want: "{{root_member}}"},
		{Do: "Check the red herring: the port in the other fabric is busy but has no errors.", Look: "Busy is not broken.",
			Means: "Answer: bit errors on an FI uplink, at the fabric interconnect's links; root = that member. Fix: clean or replace its cable and optics."},
	},
	"queue-full": {
		lostBeforeArray("Time is lost before the array answers. Look at what ESXi logs."),
		{Page: "/events?host={{host_q}}", Do: "Find the step \"ESXi log (syslog)\" and click the device to open the Events page.",
			Look:  "\"QUEUE FULL from the array (last hour)\" has dozens of lines.",
			Means: "The array port tells ESXi to wait: its queue is full, so ESXi backs off and retries.", Hop: "log", Check: "QUEUE FULL"},
		{Page: "/o/pmax-port?array={{target_array}}&port={{target_fe}}", Do: "Open the array port the path uses and read \"Who drives the load through it, by peak\".",
			Look:  "One VM's peak is tens of thousands of IOPS, far above the others, on another host as often as this one.",
			Means: "That VM keeps more commands in flight than the port has slots."},
		{Page: "/vms?array={{pmax_array}}&sort=-iopsmax", Do: "Or open the Hosts and VMs list for the array, sorted by \"IOPS max, busiest first\" (the worst 20 seconds).",
			Look:  "The same VM is at the top, with its average far below its peak.",
			Means: "It floods the port in bursts of commands.", API: "/api/vms?array={{pmax_array}}&sort=-iopsmax", Want: "{{root}}"},
		{Do: "Ask who is full: the host or the array.", Look: "The array answers QUEUE FULL, so the limit is at the array port.",
			Means: "Answer: QUEUE FULL from the array port; root = the VM that floods it. Fix: cap that VM or move it to other ports, and turn on adaptive queue depth."},
	},
	"the-ceiling": {
		whyTab("Read the VM's \"Write latency\", then the steps about switch ports: their TxWait (time at zero credits).",
			"The VM is slow, but the switch ports show no wait for it. Look at the array.", "vm", "Write latency"),
		{Page: whyPage, Do: "Find the step \"PowerMax storage group\" and read \"Load against its host I/O limit\" (in Detective: \"Host I/O limit\" next to the group's \"IOPS\") and \"Time over its host I/O limit\".",
			Look:  "The group runs at its limit (the note gives both numbers) and is over it most of the time.",
			Means: "The storage group hits a ceiling that is set on it, so PowerMax holds I/O back on purpose.", Hop: "group", Check: "Load against its host I/O limit"},
		{Page: "/vms/{{vc_q}}/{{vm_q}}", Do: "On the VM page, read \"What changed\" and the IOPS chart.",
			Look:  "A host I/O limit was set on the group about an hour ago, and the VM's IOPS have been flat since.",
			Means: "Answer: PowerMax host I/O limit, in the array; the value is the one set an hour ago, below what the group needs. Fix: raise it above the group's usual peak, or remove it."},
	},
	"rebuild": {
		whyTab("Read \"Write latency\" in the step \"PowerFlex volume\".",
			"The volume itself is slow, so look inside PowerFlex.", "pf-volume", "Write latency"),
		{Page: whyPage, Do: "Find the step \"PowerFlex pool\".",
			Look:  "\"Rebuild traffic\" is hundreds of MB/s (normally 0), and some data is not fully protected.",
			Means: "PowerFlex is copying data to rebuild after a failure, and that traffic competes with the VM's I/O.", Hop: "pf-pool", Check: "Rebuild"},
		{Page: whyPage, Do: "Go down to the step \"PowerFlex disks\" (one row per SDS) and read \"SDS state\".",
			Look:  "One SDS is not connected, and its disks report nothing.",
			Means: "Answer: PowerFlex rebuild, in the array's back end; root = the SDS that dropped out. Fix: let the rebuild finish (or lower its priority) and bring the node back.", Hop: "pf-disk", Check: "SDS state"},
	},
}

func init() {
	appendRound4() // after every catalogue_*.go file's init
	for i := range catalogue {
		if c, ok := clues[catalogue[i].ID]; ok {
			catalogue[i].Clues = c
		}
	}
	sortCatalogue()
}

// The case numbers (Case 01, 02...) follow the catalogue's order. Gilad
// 2026-12-13: number them by platform, NetApp first, then PowerMax, ESXi,
// the fabric (MDS, UCS), PowerFlex, OpenShift; within a platform easy
// before hard, so a team can work through one platform in order.
var platformOrder = []string{"NetApp", "PowerMax", "ESXi", "MDS", "PowerFlex", "OpenShift", "VAST"}

// CaseGroup: the platform a case is numbered under.
func CaseGroup(s Scenario) string {
	switch {
	case slices.Contains(s.Platforms, "netapp"):
		return "NetApp"
	case slices.Contains(s.Platforms, "pmax"):
		return "PowerMax"
	case slices.Contains(s.Platforms, "pflex"):
		return "PowerFlex"
	case slices.Contains(s.Platforms, "vast"):
		return "VAST"
	case strings.HasPrefix(s.Cause, "ocp-"):
		return "OpenShift"
	case strings.HasPrefix(s.Cause, "fab-"), strings.HasPrefix(s.Cause, "fi-"), strings.HasPrefix(s.Cause, "path-"), slices.Contains(s.Platforms, "ucs"):
		return "MDS"
	}
	return "ESXi"
}

var levelOrder = map[string]int{"easy": 0, "medium": 1, "hard": 2}

func sortCatalogue() {
	slices.SortStableFunc(catalogue, func(a, b Scenario) int {
		if d := slices.Index(platformOrder, CaseGroup(a)) - slices.Index(platformOrder, CaseGroup(b)); d != 0 {
			return d
		}
		return levelOrder[a.Level] - levelOrder[b.Level]
	})
}

// FillClues fills a clue list's {{vars}}. A page that would keep a missing
// value is dropped (the step still reads fine without the link).
func FillClues(cs []Clue, base map[string]string) []Clue {
	vars := maps.Clone(base)
	for _, k := range []string{"vm", "vc"} { // links: escaped forms
		if base[k] != "" {
			vars[k+"_q"] = url.PathEscape(base[k])
		}
	}
	for _, k := range []string{"host", "port", "array_port"} {
		if base[k] != "" {
			vars[k+"_q"] = url.QueryEscape(base[k])
		}
	}
	if dom, side, ok := strings.Cut(base["fi"], " "); ok { // fi is "<domain> <side>"
		vars["fi_page"] = url.PathEscape(dom) + "/" + url.PathEscape(side)
	}
	out := make([]Clue, len(cs))
	for i, c := range cs {
		var miss []string
		c.Do, _ = Fill(c.Do, vars)
		c.Look, _ = Fill(c.Look, vars)
		c.Means, _ = Fill(c.Means, vars)
		c.API, _ = Fill(c.API, vars)
		c.Want, _ = Fill(c.Want, vars)
		if c.Page, miss = Fill(c.Page, vars); len(miss) > 0 {
			c.Page = ""
		}
		out[i] = c
	}
	return out
}
