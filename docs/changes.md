# What changed (change history)

SANset keeps a history of configuration changes so an incident can be read
against what changed just before it. It is DII's "change analysis" for this
estate, built from the inventories SANset already pulls: no extra calls to any
source.

## How it works

Every topology build (hourly, or when a source's inventory changes, at most
once per `collector.topology_gap`) compares the new snapshot with the one it
replaces and appends the differences to the `changes` table of the new
`topology.db`. The old history is copied forward, so every snapshot carries the
last 90 days (at most 250,000 rows) and the API replicas need nothing else.

A change is known to have happened between two builds: `Since` is the old
build's time, `At` the new one's.

| Kind | What is compared |
| --- | --- |
| login | WWPN logged in to / out of a switch port (FLOGI) |
| port | switch port state or speed |
| portchannel | MDS port-channel member joined, left, moved to another channel, or its member state changed (up/down) ([Port-channel members](#port-channel-members)) |
| zone | zone created or deleted, members added or removed (active zoneset) |
| masking | a device became visible / invisible to ESXi hosts (from kuparashit) |
| sg | PowerMax devices added to / removed from a storage group |
| device | PowerMax device created, deleted, expanded |
| rdm | RDM added to / removed from a VM |
| datastore | added, removed, grown, moved to another device |
| vm | VM added, removed, moved to another host, datastore or vCenter (a name that left one vCenter and appeared in another in the same build); data disks moved to, added on or removed from other datastores |
| host | ESXi host added, removed, moved to another cluster |
| powerflex | volume mapped / unmapped to SDCs, resized |
| openshift | PVs created / deleted (grouped per cluster) |
| ucs | vHBA moved to another FI or service profile; FC uplink state |
| ems | an ONTAP EMS event raised or cleared (Harvest; at the event's own time, see [ems.md](ems.md)) |
| vcevent | a vCenter event a vcenter source read (at the event's own time, see [vcenter.md](vcenter.md) "Events"): "Reconfigure VM by CORP\\jdoe: disk scsi0:1 IOPS limit unlimited → 150" (a disk's IOPS limit, CPU limit or reservation, memory, memory limit or reservation, vCPUs), "vMotion by DRS: host esx01 → esx02", "Relocate VM by …"; touches the VM, both hosts and datastores |
| version | software or firmware version of an array (PowerMaxOS), switch (NX-OS), PowerFlex system, UCS domain, or ESXi host (build, FC HBA driver, HBA firmware with its model, when the export has them); grouped into rollouts on the Rollouts page (docs/rollouts.md) |
| config | an MDS switch's running config changed from one daily copy to the next (docs/config-backup.md); Since/At are the two copies' read times |
| problem | a problem SANset flags appeared or cleared (logged-out HBA, single fabric, ...) |
| source | a vCenter export, switch, array, PowerFlex system, OpenShift cluster or UCS domain started or stopped reporting |

Rules that keep the history honest:

- Objects of a source missing from either build are not compared: a switch
  that did not answer is reported once as "no longer in the snapshot", never as
  thousands of logouts. Zones are compared only where the same switches reported
  them both times.
- Problems are compared the same way: a problem of a VM or host in a vCenter
  missing from either build is not compared, and while the set of switches,
  vCenters or PowerFlex systems differs between the two builds, the problems
  those sources decide (HBA not logged in or zoned, single fabric, stale RDM,
  PowerFlex unmapped) are not compared either. A switch that misses one build
  is one "source" row, not "HBA not logged in" appearing and clearing.
- A switch port spelled another way in the two builds (`fc01/01` before a release that reads port names in the
  switch's own spelling) is the same port: a login that left under one spelling and came back under the other is no change.
- A PowerFlex system that is new (or gone) changes which of the SDCs' own
  devices the hosts list; those are not counted as masking changes.
- Details name the vCenter (VM, host, datastore, RDM, problem, host versions)
  and the array port behind a target WWPN (logins, zones), since names repeat.
- A new host's devices are the host's own change, not a masking change.
- One kind adds at most 500 rows per build; the rest is one summary row.
  Grouped changes (devices of one storage group, VMs of one vCenter) are one row
  each, listing up to 12 names.

Cost at site scale (36k VMs, 1.3M host-device links): about 0.5 s per build.
Hosts, VMs and devices carry a digest of their device, RDM and storage group
lists, so the big link tables are compared only for objects whose list changed.

## Port-channel members

Kind `portchannel`: "fc1/3 left port-channel5 on mds-a-01", "fc1/4 joined ...",
"fc1/2 of port-channel5 on mds-a-01 went down (was up)". Read from the stored
membership (`port_channel_members`, "show port-channel database", hourly with
the inventory: no new switch call), never from metric labels (a member's
`port_kind` label does not survive a collector restart).

- A switch is compared only when both builds have it and both hold port-channel
  members for it: a switch not read, a stale one (it keeps its last copy), or a
  first read after a restart whose port-channel query was refused is no change.
  Limit: a switch whose last port-channel is deleted shows no "left" rows.
- A member state is compared only when both builds give one (some NX-OS
  versions give none: "not known", not a change). `Up`, `up(active)` are up.
- Port and channel spelling (`fc01/01`, `san-port-channel5`) is not a change.
- Each row refs the switch, the member port and the channel (in the spelling
  FLOGI uses), so it lands in "What changed" and as a dashed marker on the
  latency chart of every VM whose host logs in through that channel (NPV FI uplinks).

## Where it shows

- **What changed** page (`/history`): filter by time, kind and text; export CSV.
- **Home**: changes in the last 24 hours.
- **VM, host, device and switch pages**: "What changed" on that object's
  storage path (the VM, its host, datastore and devices, HBAs, switches and
  ports, zoned array ports, storage groups, PowerFlex volumes). On the VM page
  the latency chart marks each change with a dashed line.
- **Ask SANset / MCP**: the `recent_changes` tool, and the keyword router
  answers "what changed on X".
- **Time machine** (VM, host and LUN pages, "View as of…"): the object's path as it was at a
  past time, from the per-object history kept next to this table (docs/time-machine.md).

## API

    GET /api/changes?since=7d&kind=login,zone&q=text&related=vm:vc/name&offset=0&limit=50

`related` takes `vm:vc/name`, `host:vc/name`, `lun:naa.…` or `switch:name`.
`ref=` (repeatable) matches one object exactly. `from`/`to` take RFC 3339.
