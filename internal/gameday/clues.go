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
			Means: "Answer: indirect I/O through the partner node, at the array front end; root = the LIF that went first. Fix: bring the owning node's LIFs (their ports) back up."},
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
		{Page: whyPage, Do: "Find the step \"Switch ports, host side\" and its red port.",
			Look:  "\"Utilisation\" is near 100% and \"TxWait (time at zero B2B credits)\" is well above 1%.",
			Means: "The switch port to the host is full. Frames wait for buffer credits because the link cannot carry the load (a full link: TxWait with high utilisation; slow drain is TxWait on a quiet link).", Hop: "host-port", Check: "TxWait"},
		{Page: "/fabric/{{switch}}?port={{port_q}}", Do: "Click the port name to open the port on its switch page. Read \"What it means\" and \"Who drives the load\" under it.",
			Look:  "The port is a busy link (near 100% busy, TxWait high), and one VM reads far more than every other VM behind it: {{vm}}'s backup.",
			Means: "The pipe is too narrow for the backup's load. Answer: switch port near line rate, at the switch. Fix: give the link its full speed back, or spread the load over more ports (or move the backup to a quieter time)."},
	},
	"one-leg-short": {
		whyTab("Find the step \"UCS fabric interconnect\" and read \"Uplinks down\".",
			"One of the FI's FC uplinks to the switch is down.", "fi", "Uplinks down"),
		{Page: "/fabric/fi/{{fi_page}}", Do: "Click the fabric interconnect to open its page and read its uplink members.",
			Look:  "One member is down and the members that are left carry more.",
			Means: "The port-channel between the FI and the MDS lost a leg, so the remaining links are fuller."},
		{Do: "Ask where the missing capacity went.", Look: "The FI side of the path is narrower than usual.",
			Means: "Answer: FI uplink down, at the UCS fabric interconnect. Fix: bring the uplink member back up."},
	},
	"ghost-path": {
		whyTab("Find the step \"ESXi log (syslog)\" and read \"Paths dead or lost (last hour)\".",
			"ESXi logged paths going dead under this VM.", "log", "Paths dead"),
		{Page: "/events?host={{host_q}}", Do: "Click the path or device in that step to open the Events page for the host.",
			Look:  "Read the log lines: which path (vmhba…) died and when.",
			Means: "One path went away while the others stayed. The VM now runs on fewer paths.", Hop: "log", Check: "Paths dead", Item: "path"},
		{Do: "Ask what makes a path vanish with no errors on the port.", Look: "The port has no new errors and the link stays up.",
			Means: "The path was taken away in the zoning. Answer: paths dead, on the host's side of the fabric. Fix: put the zone member back and activate the zoneset."},
	},
	"one-lane-road": {
		whyTab("Find the step \"ESXi multipathing\" and read \"Path policy\".",
			"The LUN is not on Round Robin, so ESXi uses one path at a time.", "host-mp", "Path policy"),
		{Page: whyPage, Do: "Find the step about the host's HBAs.",
			Look:  "One HBA carries all of the LUN's I/O and the other carries almost none.",
			Means: "All the I/O squeezes through one path while the others sit idle."},
		{Do: "Ask who chose one path.", Look: "The path policy is a setting on the host, made in vCenter.",
			Means: "Answer: path policy not Round Robin, on the ESXi host. Fix: set the LUN's path policy back to Round Robin in vCenter."},
	},
	"queue-jam": {
		lostBeforeArray("Time is lost before the array, while the array's own steps look fine."),
		{Page: whyPage, Do: "Stay in the step \"VM and ESXi host\" and read its rows.",
			Look:  "\"Outstanding I/O (queued in ESXi)\" is very high, tens of I/Os waiting.",
			Means: "I/O piles up inside ESXi before it is even sent. Something on the host holds it back.", Hop: "vm", Check: "Outstanding"},
		{Page: "/vms/{{vc_q}}/{{vm_q}}", Do: "On the VM page, read its IOPS now and its worst in 24 hours.",
			Look:  "IOPS sits at about 150, and its 24-hour worst is the same 150: a flat ceiling, while I/O waits in the queue.",
			Means: "Something caps the VM's I/O at a fixed number. Not the array: it is quiet."},
		{Do: "Ask what makes ESXi hold I/O back on purpose.", Look: "The array and switches are quiet.",
			Means: "The VM's disk has an IOPS limit in vCenter (or too small a queue). Answer: ESXi queue, on the host. Fix: remove the disk's IOPS limit in vCenter."},
	},
	"starved-cpu": {
		lostBeforeArray("Time is lost before the array, and the fabric and array look fine."),
		{Page: whyPage, Do: "Stay in the step \"VM and ESXi host\" and read its rows.",
			Look:  "\"CPU ready\" is high (well above 5%).",
			Means: "The VM waits for CPU before it can even issue or finish its I/O.", Hop: "vm", Check: "CPU ready"},
		{Do: "Ask why the VM waits for CPU.", Look: "The host is not out of CPU for everyone.",
			Means: "The VM has a CPU limit set in vCenter. Answer: CPU wait, on the host. Fix: remove the VM's CPU limit in vCenter."},
	},
	"dirty-fibre": {
		lostBeforeArray("Time is lost before the array. Look at the path through the fabric."),
		{Page: whyPage, Do: "Find the step \"Switch ports, host side\" and its red port.",
			Look:  "\"CRC errors, 24 h\" is in the hundreds. A healthy port shows 0.",
			Means: "Frames arrive damaged and are sent again, so every lost frame costs time.", Hop: "host-port", Check: "CRC"},
		{Page: "/fabric/{{switch}}?port={{port_q}}", Do: "Click the port name to open it on its switch page. Read \"Optic Rx / Tx\" and \"What it means\".",
			Look:  "The port shows Errors, and the box under it says what CRC errors mean and how to fix them.",
			Means: "Damaged frames point at the cable or the optics of this one link."},
		{Do: "Check the red herring: the port in the other fabric is busy but has no errors.", Look: "Busy is not broken.",
			Means: "Answer: CRC errors (a bad cable or optic), at the switch port. Fix: clean or replace the cable or SFP."},
	},
	"queue-full": {
		lostBeforeArray("Time is lost before the array answers. Look at what ESXi logs."),
		{Page: "/events?host={{host_q}}", Do: "Find the step \"ESXi log (syslog)\" and click the device to open the Events page.",
			Look:  "\"QUEUE FULL from the array (last hour)\" has dozens of lines.",
			Means: "The array tells ESXi to wait: its queue for this device or port is full, so ESXi backs off and retries.", Hop: "log", Check: "QUEUE FULL"},
		{Do: "Ask who is full: the host or the array.", Look: "The array answers QUEUE FULL, so the limit is at the array port or device.",
			Means: "Answer: QUEUE FULL from the array, on the host's I/O to it. Fix: lower the queue depth or spread the LUNs over more array ports."},
	},
	"the-ceiling": {
		whyTab("Read the VM's \"Write latency\", then the steps about switch ports: their TxWait (time at zero credits).",
			"The VM is slow, but the switch ports show no wait for it. Look at the array.", "vm", "Write latency"),
		{Page: whyPage, Do: "Find the step \"PowerMax storage group\" and read \"Load against its host I/O limit\" and \"Time over its host I/O limit\".",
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
