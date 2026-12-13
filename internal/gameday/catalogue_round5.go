package gameday

import (
	"slices"
	"time"
)

// Round 5 games (Gilad 2026-12-13: cases his storage team meets, starting
// from a monitoring alert): a LUN not presented to one HBA (NetApp igroup,
// PowerMax initiator group), a dim optic at the array's switch port, and an
// array port running near line rate. Simulated only. The catalogue order is
// set at the end (caseOrder in clues.go), so where they land is by platform.

var round5Causes = []Choice{
	{"lun-masking", "The host's HBA is left out of the LUN's igroup or initiator group (LUN masking)"},
}

var round5Teaches = map[string]teach{
	"na-left-out": {[]string{"NetApp", "MDS", "ESXi"}, "Telling zoning from LUN masking when a host sees a LUN on one fabric only."},
	"pm-left-out": {[]string{"PowerMax", "MDS", "ESXi"}, "Reading a masking view end to end: storage group, port group, initiator group."},
	"dim-light":   {[]string{"MDS", "ESXi", "VM"}, "Following an optic alert to the I/O it hurts, and which end of the cable to fix."},
	"rush-hour":   {[]string{"MDS", "ESXi", "VM"}, "Telling a link that is simply full from a slow device on it."},
}

func init() {
	for id, t := range round5Teaches {
		teaches[id] = t
	}
	for _, c := range round5Causes {
		if !slices.ContainsFunc(Causes, func(x Choice) bool { return x.Value == c.Value }) {
			Causes = append(Causes, c)
		}
	}
	catalogue = append(catalogue, round5Games...)
}

// leftOutLogs: one HBA's paths to the device die at once, ESXi says the
// redundancy is gone (10 minutes after the overlay's start).
var leftOutLogs = []LogLine{
	{App: "vobd", Msg: "[vob.scsi.scsipath.pathstate.dead] scsiPath vmhba2:C0:T0:L7 changed state from on to dead", Once: true, Before: -10 * time.Minute},
	{App: "vobd", Msg: "[vob.scsi.scsipath.pathstate.dead] scsiPath vmhba2:C0:T1:L7 changed state from on to dead", Once: true, Before: -10 * time.Minute},
	{App: "vobd", Msg: "[esx.problem.storage.redundancy.lost] Lost path redundancy to storage device {{naa}}. Path vmhba2:C0:T1:L7 is down. Affected datastores: {{datastore}}.", Once: true, Before: -10 * time.Minute},
}

var round5Games = []Scenario{
	{
		ID: "na-left-out", Title: "Left out", Level: "medium", Platforms: []string{"netapp", "fc"}, Minutes: 20,
		Story: "\"vCenter alarm on {{host}}: lost path redundancy to {{naa}}. The storage team did a clean-up for a host refresh about an hour ago and swears they only touched old hosts. {{vm}} feels a bit slower since.\"",
		Cause: "lun-masking", Accept: []string{"path-dead-events"}, Where: "array",
		NoRoot: "the initiator left out is the game host's own HBA in fabric {{fabric}}, which the multipathing step names; the cause and fix name it.",
		Fix:    "Add the HBA's WWPN back to the igroup {{na_igroup}} (lun igroup add), rescan the host, and check every path of the device is active again.",
		Explain: "The clean-up took this host's HBA ({{hba_wwpn}}) out of the igroup {{na_igroup}} that maps the LUN {{na_lun}}. The zoning is untouched and the HBA is still logged in to the switch, " +
			"but ONTAP no longer presents the LUN to it: every path through that HBA died at once and the device runs on the other fabric alone. The VM is a little slower (half the paths carry all the I/O) and one more failure on the other side takes the datastore down.",
		Hints: []string{
			"Paths died through one HBA only, and the switch port is healthy.",
			"The HBA is logged in and zoned. What else decides whether the array shows a LUN to an HBA?",
			"Open the LUN's initiator group and compare its members with the host's HBAs.",
		},
		Herrings: []string{herringCRC, "The zone of that HBA is unchanged and it is logged in: the fabric side is fine."},
		Inv: []InvRule{
			{Kind: InvInitiatorUnmasked, Args: map[string]string{"wwpn": "{{hba_wwpn}}"}},
			{Kind: InvPathDead, Args: map[string]string{"host": "{{host}}", "vc": "{{vc}}", "wwpn": "{{hba_wwpn}}", "naa": "{{naa}}"}},
		},
		Changes: []ChangeRow{{At: 10 * time.Minute, Kind: "config", Action: "changed", Object: "{{na_igroup}}",
			Detail: "igroup clean-up: initiators removed", Refs: []string{"host:{{vc}}/{{host}}", "lun:{{naa}}"}}},
		Sim:  append(startAt(10*time.Minute, append(vmSlow(6.5, 5), davg(5.5))...), port("sanset_mds_port_crc_errors_total", "{{other_switch}}", "{{other_port}}", 4)),
		Logs: leftOutLogs,
		Clues: []Clue{
			whyTab("Read the step \"ESXi log (syslog)\": what the host logged about an hour ago.",
				"Paths to the VM's device died in one burst, and the host says the redundancy is lost.", "log", "Paths dead"),
			{Page: whyPage, Do: "Go to the step \"ESXi multipathing\" and read \"Paths\" for the device.",
				Look:  "Every path through one HBA is dead; the other HBA's paths are fine.",
				Means: "One HBA lost the LUN. Check the fabric first: the switch port, its login and its zone.", Hop: "host-mp", Check: "Paths"},
			{Page: "/fabric/{{switch}}?port={{port_q}}", Do: "Open the HBA's switch port.",
				Look:  "The port is up, clean, and the HBA is logged in and zoned to the LIFs as before.",
				Means: "The fabric lets the HBA reach the array. So the array must have stopped showing the LUN to it."},
			{Page: "/luns/{{naa}}", Do: "Open the LUN and follow its LUN map to the initiator group {{na_igroup}}.",
				Look:  "The igroup holds the host's other HBA, but not {{hba_wwpn}}.",
				Means: "Answer: LUN masking, at the array: the HBA was left out of the igroup in the clean-up. Fix: add it back and rescan."},
		},
	},
	{
		ID: "pm-left-out", Title: "Not on the list", Level: "medium", Platforms: []string{"pmax", "fc"}, Minutes: 20,
		Story: "\"vCenter alarm on {{host}}: lost path redundancy to {{naa}}, just after the storage team tidied up the PowerMax for a host refresh. {{vm}} lives there.\"",
		Cause: "lun-masking", Accept: []string{"path-dead-events"}, Where: "array",
		NoRoot: "the initiator left out is the game host's own HBA in fabric {{fabric}}, which the multipathing step names; the cause and fix name it.",
		Fix:    "Add the HBA's WWPN back to the initiator group {{pmax_ig}} (Unisphere: Hosts > the host > Add initiator), rescan the host and check every path is active again.",
		Explain: "The tidy-up took this host's HBA ({{hba_wwpn}}) out of the initiator group {{pmax_ig}} of the masking view that presents the storage group {{pmax_sg}}. " +
			"Zoning and logins are untouched, but the array no longer presents the devices to that HBA: its paths died at once and the device runs on the other fabric alone.",
		Hints: []string{
			"Paths died through one HBA only, and the switch port is healthy.",
			"A masking view has three parts. Which one names the host's HBAs?",
			"Compare the initiator group's members with the host's HBAs.",
		},
		Herrings: []string{herringCRC, "The zone of that HBA is unchanged and it is logged in: the fabric side is fine."},
		Inv: []InvRule{
			{Kind: InvInitiatorUnmasked, Args: map[string]string{"wwpn": "{{hba_wwpn}}"}},
			{Kind: InvPathDead, Args: map[string]string{"host": "{{host}}", "vc": "{{vc}}", "wwpn": "{{hba_wwpn}}", "naa": "{{naa}}"}},
		},
		Changes: []ChangeRow{{At: 10 * time.Minute, Kind: "config", Action: "changed", Object: "{{pmax_ig}}",
			Detail: "initiator group tidy-up: initiators removed", Refs: []string{"host:{{vc}}/{{host}}", "lun:{{naa}}"}}},
		Sim:  append(startAt(10*time.Minute, append(vmSlow(6.5, 5), davg(5.5))...), port("sanset_mds_port_crc_errors_total", "{{other_switch}}", "{{other_port}}", 4)),
		Logs: leftOutLogs,
		Clues: []Clue{
			whyTab("Read the step \"ESXi log (syslog)\": what the host logged about an hour ago.",
				"Paths to the VM's device died in one burst, and the host says the redundancy is lost.", "log", "Paths dead"),
			{Page: whyPage, Do: "Go to the step \"ESXi multipathing\" and read \"Paths\" for the device.",
				Look:  "Every path through one HBA is dead; the other HBA's paths are fine.",
				Means: "One HBA lost the device. Check the fabric first: the switch port, its login and its zone.", Hop: "host-mp", Check: "Paths"},
			{Page: "/fabric/{{switch}}?port={{port_q}}", Do: "Open the HBA's switch port.",
				Look:  "The port is up, clean, and the HBA is logged in and zoned as before.",
				Means: "The fabric is fine: the array has stopped presenting the device to that HBA."},
			{Page: "/luns/{{naa}}", Do: "Open the device and follow its masking view to the initiator group {{pmax_ig}}.",
				Look:  "The initiator group holds the host's other HBA, but not {{hba_wwpn}}.",
				Means: "Answer: LUN masking, at the array: the HBA was left out of the initiator group. Fix: add it back and rescan."},
		},
	},
	{
		ID: "dim-light", Title: "Dim light", Level: "easy", Platforms: []string{"fc"}, Minutes: 15,
		Story: "\"Monitoring alert: transceiver warning on {{array_switch}} {{array_port}}. Nobody worried, until {{vm}}'s owners said it has short stalls for about an hour.\"",
		Cause: "fab-crc", Accept: []string{"fab-path-aborts", "fab-timeout-drops"}, Where: "switch", AcceptWhere: []string{"array-port"},
		NoRoot: "the optic is on the switch port toward the array that the alert names; the cause and fix name it.",
		Fix:    "Clean or replace the optic and the patch cable between {{array_switch}} {{array_port}} and the array port (check both ends), then watch the light level and CRC counters.",
		Explain: "The switch port facing the array receives too little light (below its warning level): a dirty connector or a weak optic at the array's end of the cable. " +
			"Weak light means bit errors, so frames from the array arrive corrupt and are dropped (CRC errors); the host waits out a timeout and retries those I/Os, which is the stalls. " +
			"The array itself answers fast; the time is lost on that one link.",
		Hints: []string{
			"The alert is the clue: what does a low receive level do to frames?",
			"Read the switch port toward the array, not only the host's side.",
			"Which end of the cable sends the light that the switch receives?",
		},
		Herrings: []string{herringCRC},
		Sim: append(vmSlow(8.5, 9), davg(8),
			port("sanset_mds_port_crc_errors_total", "{{array_switch}}", "{{array_port}}", 60),
			port("sanset_mds_sfp_rx_power_dbm", "{{array_switch}}", "{{array_port}}", -12.4),
			port("sanset_mds_port_crc_errors_total", "{{other_switch}}", "{{other_port}}", 4),
		),
		Clues: []Clue{
			lostBeforeArray("Time is lost before the array. Look at the path through the fabric."),
			whyTab("Find the step \"Switch ports, array side\" and read \"CRC errors\" on the port {{array_port}}.",
				"Corrupt frames arrive on the port facing the array: the host retries those I/Os after a timeout.", "array-port", "CRC errors"),
			{Page: "/fabric/{{array_switch}}?port={{array_port_q}}", Do: "Open the port on its switch page and read its optic.",
				Look:  "Receive power is about -12 dBm, below the warning level; CRC errors rise with it.",
				Means: "Answer: a weak optic or dirty cable on the link to the array, in the fabric. Fix: clean or replace it (both ends)."},
		},
	},
	{
		ID: "rush-hour", Title: "Rush hour", Level: "medium", Platforms: []string{"fc"}, Minutes: 20,
		Story: "\"Monitoring alert: utilisation above 90% on {{array_switch}} {{array_port}} for about an hour. {{vm}} and a few other VMs are slower since, and the array says it is fine.\"",
		Cause: "fab-overload", Accept: []string{"fab-slow-drain-array"}, Where: "switch", AcceptWhere: []string{"array-port"},
		NoRoot: "the full link is the switch port toward the array that the alert names; the cause and fix name it.",
		Fix:    "Spread the load: zone the busiest hosts to the array's other ports (or add ports to the port group / LIFs), and check the link runs at its full speed at both ends.",
		Explain: "The link between the switch and one array port runs near its line rate: more hosts send through it than it can carry, so frames queue in the switch (TxWait) behind each other. " +
			"Nothing is broken and the array answers fast; the port is simply full at this hour, which a slow device would not explain (its link would not be busy).",
		Hints: []string{
			"An alert about how busy a port is, not about errors.",
			"Is the link full, or waiting on a slow device? Read both numbers.",
			"Where else could the same hosts reach the array?",
		},
		Herrings: []string{herringCRC},
		Sim: append(vmSlow(9, 8), davg(8.5),
			port("sanset_mds_port_utilization_ratio", "{{array_switch}}", "{{array_port}}", 0.94),
			port("sanset_mds_port_txwait_total", "{{array_switch}}", "{{array_port}}", txwaitTicks(9)),
			port("sanset_mds_port_crc_errors_total", "{{other_switch}}", "{{other_port}}", 4),
		),
		Clues: []Clue{
			lostBeforeArray("Time is lost before the array. Look at the path through the fabric."),
			whyTab("Find the step \"Switch ports, array side\" and read \"Utilisation\" on the port {{array_port}}.",
				"The port toward the array runs above 90% of its line rate.", "array-port", "Utilisation"),
			{Page: "/fabric/{{array_switch}}?port={{array_port_q}}", Do: "Open the port on its switch page: read TxWait and who drives the load.",
				Look:  "TxWait is up with the load, there are no errors, and many hosts share the port.",
				Means: "Answer: a full link to the array, in the fabric (not a slow device). Fix: spread the hosts over more array ports."},
		},
	},
}
