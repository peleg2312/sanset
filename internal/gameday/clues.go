package gameday

import (
	"maps"
	"net/url"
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
		{Do: "Think about what a throttle is.", Look: "The throttle delay center is not hardware. It only fills when a QoS policy caps the LUN or its volume.",
			Means: "Someone put a QoS policy with a low maximum on the LUN. Answer: NetApp QoS throttle, in the storage array. Fix: take the policy off or raise its maximum."},
	},
	"crooked-writes": {
		whyTab("Compare \"Write latency\" and \"Read latency\" of the VM with the step \"NetApp LUN\".",
			"Writes are slow and reads are fine, and the LUN shows the same write time. So the extra time is spent in the array, but only for writes.", "na-lun", "Write latency"),
		{Page: whyPage, Do: "Stay in the step \"NetApp LUN\" and read its rows one by one.",
			Look:  "\"Misaligned writes\" is far above zero (tens of percent).",
			Means: "ONTAP stores data in 4 KB blocks. A write that starts off the 4 KB grid touches two blocks, so ONTAP has to read before it can write.", Hop: "na-lun", Check: "Misaligned"},
		{Do: "Ask where the offset comes from.", Look: "The array is not busy. Node, aggregate and ports are all fine.",
			Means: "The VM (its partition or app) writes off the 4 KB grid. Answer: misaligned writes, inside the VM. Fix: align the I/O to 4 KB."},
	},
	"wrong-side": {
		whyTab("Read \"Write latency\" in the step \"NetApp LUN\".",
			"The LUN itself is slow, so look inside NetApp.", "na-lun", "Write latency"),
		{Page: whyPage, Do: "Stay in the step \"NetApp LUN\" and read its rows.",
			Look:  "\"I/O through the partner node\" is high. Normally it is close to 0%.",
			Means: "The I/O arrives on the node that does not own the LUN and crosses the cluster link to the owner. Every I/O pays that extra hop.", Hop: "na-lun", Check: "partner"},
		{Page: "/events?host={{host_q}}", Do: "Open the step \"ESXi log (syslog)\" and click the device to see the log lines on the Events page.",
			Look:  "Paths to the LUN went dead around the time the VM slowed down.",
			Means: "The paths through the owning node's LIFs are down, so ESXi uses the paths that are left: the partner node's. Answer: indirect I/O through the partner node, in the array. Fix: bring the owning node's LIFs (or paths) back.", Hop: "log", Check: "Paths dead"},
	},
	"busy-neighbour": {
		whyTab("Read \"Write latency\" in the step \"NetApp LUN\".",
			"The LUN is slow, but its own load is normal. Something next to it is using up the array.", "na-lun", "Write latency"),
		{Page: whyPage, Do: "Find the step \"NetApp node and aggregate\".",
			Look:  "\"Aggregate … headroom used\" is over 100%.",
			Means: "The aggregate (the disks under the LUN's volume) is past its optimal point. Every volume on it waits.", Hop: "na-node", Check: "headroom"},
		{Page: "/o/netapp-aggr?cluster={{na_cluster}}&aggr={{na_aggr}}", Do: "Open the aggregate {{na_aggr}} (click it in that step) and read \"Volumes on it, busiest first\".",
			Look:  "One volume, not this VM's, runs many times its normal IOPS and rose first.",
			Means: "That volume fills the aggregate.", API: "/api/obj/netapp-aggr?cluster={{na_cluster}}&aggr={{na_aggr}}", Want: "{{root}}"},
		{Do: "Ask who fills the aggregate.", Look: "This VM's LUN is not the busy one.",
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
			Means: "That VM keeps more commands in flight than the port has slots.", API: "/api/obj/pmax-port?array={{target_array}}&port={{target_fe}}", Want: "{{root}}"},
		{Do: "Ask who is full: the host or the array.", Look: "The array answers QUEUE FULL, so the limit is at the array port.",
			Means: "Answer: QUEUE FULL from the array port; root = the VM that floods it. Fix: cap that VM or move it to other ports, and turn on adaptive queue depth."},
	},
	"the-ceiling": {
		whyTab("Read the VM's \"Write latency\", then look at the steps about switch ports.",
			"The VM is slow, but the switch ports are quiet. Look at the array.", "vm", "Write latency"),
		{Page: whyPage, Do: "Find the step \"PowerMax storage group\".",
			Look:  "\"Time over its host I/O limit\" is high (tens of percent).",
			Means: "The storage group hits a ceiling that is set on it, so PowerMax holds I/O back on purpose.", Hop: "group", Check: "host I/O limit"},
		{Do: "Ask who set the ceiling.", Look: "The array's disks and ports are fine.",
			Means: "Answer: PowerMax host I/O limit, in the array. Fix: raise or remove the storage group's host I/O limit."},
	},
	"rebuild": {
		whyTab("Read \"Write latency\" in the step \"PowerFlex volume\".",
			"The volume itself is slow, so look inside PowerFlex.", "pf-volume", "Write latency"),
		{Page: whyPage, Do: "Find the step \"PowerFlex pool\".",
			Look:  "\"Rebuild traffic\" is hundreds of MB/s. Normally it is 0.",
			Means: "PowerFlex is copying data to rebuild after a failure, and that traffic competes with the VM's I/O.", Hop: "pf-pool", Check: "Rebuild"},
		{Do: "Ask what is rebuilding.", Look: "A disk or node failed and the pool is making new copies.",
			Means: "Answer: PowerFlex rebuild, in the array's back end. Fix: let it finish (or lower its priority) and replace the failed part."},
	},
}

func init() {
	for i := range catalogue {
		if c, ok := clues[catalogue[i].ID]; ok {
			catalogue[i].Clues = c
		}
	}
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
	for _, k := range []string{"host", "port"} {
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
