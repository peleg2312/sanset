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
| zone | zone created or deleted, members added or removed (active zoneset) |
| masking | a device became visible / invisible to ESXi hosts (from kuparashit) |
| sg | PowerMax devices added to / removed from a storage group |
| device | PowerMax device created, deleted, expanded |
| rdm | RDM added to / removed from a VM |
| datastore | added, removed, grown, moved to another device |
| vm | VM added, removed, moved to another host or datastore |
| host | ESXi host added, removed, moved to another cluster |
| powerflex | volume mapped / unmapped to SDCs, resized |
| openshift | PVs created / deleted (grouped per cluster) |
| ucs | vHBA moved to another FI or service profile; FC uplink state |
| ems | an ONTAP EMS event raised or cleared (Harvest; at the event's own time, see [ems.md](ems.md)) |
| version | software or firmware version of an array (PowerMaxOS), switch (NX-OS), PowerFlex system, UCS domain, or ESXi host (build, FC HBA driver, when the export has them); grouped into rollouts on the Rollouts page (docs/rollouts.md) |
| config | an MDS switch's running config changed from one daily copy to the next (docs/config-backup.md); Since/At are the two copies' read times |
| problem | a problem SANset flags appeared or cleared (logged-out HBA, single fabric, ...) |
| source | a vCenter export, switch, array, PowerFlex system, OpenShift cluster or UCS domain started or stopped reporting |

Rules that keep the history honest:

- Objects of a source missing from either build are not compared: a switch
  that did not answer is reported once as "no longer in the snapshot", never as
  thousands of logouts. Zones are compared only where the same switches reported
  them both times.
- A new host's devices are the host's own change, not a masking change.
- One kind adds at most 500 rows per build; the rest is one summary row.
  Grouped changes (devices of one storage group, VMs of one vCenter) are one row
  each, listing up to 12 names.

Cost at site scale (36k VMs, 1.3M host-device links): about 0.5 s per build.
Hosts, VMs and devices carry a digest of their device, RDM and storage group
lists, so the big link tables are compared only for objects whose list changed.

## Where it shows

- **What changed** page (`/history`): filter by time, kind and text; export CSV.
- **Home**: changes in the last 24 hours.
- **VM, host, device and switch pages**: "What changed" on that object's
  storage path (the VM, its host, datastore and devices, HBAs, switches and
  ports, zoned array ports, storage groups, PowerFlex volumes). On the VM page
  the latency chart marks each change with a dashed line.
- **Ask SANset / MCP**: the `recent_changes` tool, and the keyword router
  answers "what changed on X".

## API

    GET /api/changes?since=7d&kind=login,zone&q=text&related=vm:vc/name&offset=0&limit=50

`related` takes `vm:vc/name`, `host:vc/name`, `lun:naa.…` or `switch:name`.
`ref=` (repeatable) matches one object exactly. `from`/`to` take RFC 3339.
