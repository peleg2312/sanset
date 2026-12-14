# vCenter, read directly (`type: vcenter`)

An optional source. It reads one vCenter with a read-only account and gives SANset the VM, host, datastore and path
inventory (like kuparashit, but with HBA WWNs and the state of every path) and the real 20-second VM and host
numbers (like Aria, but without Aria's 5-minute averaging). Use it instead of Aria or kuparashit, or next to them.
Code: `internal/sources/vcenter`, wiring `internal/collector/vcenter.go`. Version facts: docs/vendor/vcenter.md.

## Configuration

```yaml
sources:
  - name: vc01
    type: vcenter
    url: https://vc01.corp.local
    username: sanset-ro@vsphere.local
    password_file: /etc/sanset/secrets/vc01
    ca_file: /etc/sanset/ca/vc01.crt   # optional
```

That is all. SANset finds the rest on its own: version and build, datacenters, clusters, hosts, the query limit
(`config.vpxd.stats.maxQueryMetrics`), which counters exist, the vCenter's name in the topology (the kuparashit name
of the same vCenter when kuparashit has it, matched by host name or by its hosts; else vCenter's FQDN), and whether
Aria reports the same VMs. Hidden overrides with defaults are in docs/config.md (`sources[].vcenter.*`); none is
needed. Settings > Sources shows only address, account, password and CA for this type.

Role: the built-in **Read-only** role on the vCenter root, propagated. It covers inventory, host storage configuration
and performance. SANset calls only the read methods listed in `transport.go` (`readOnly`); anything else is refused
before it leaves the collector.

## What is read

| When | Call | What |
|---|---|---|
| Once per process | `RetrieveServiceContent`, `Login` | version, build, API version; one session, reused (keep-alive). A new login only after `NotAuthenticated`; `Logout` on stop. A refused password waits 15 minutes (no AD lockout). |
| Once per process | `RetrievePropertiesEx` `perfCounter`; `QueryOptions` `config.vpxd.stats.maxQueryMetrics` (and `VirtualCenter.FQDN` only when the URL is an IP) | counter ids by `group.name.rollup`; vCenter's query limit, kept as the fallback batch size (256 when unreadable, 1,024 when -1) |
| First cycle (new session) | `CreateContainerView` + two `CreatePropertyCollector`/`CreateFilter`, then `WaitForUpdatesEx` pages | VMs: name, host, power, uuid, instance uuid, template, CPUs, memory, virtual disks (backing file, datastore, RDM device and LUN uuid). Hosts: name, parent, connection state, maintenance, version, build. Datastores: name, type, capacity, free, uncommitted (thin provisioning; same filter, no extra call), VMFS extents, version and UNMAP settings (all in `info`), NFS remote, parent pod. Virtual disks also keep their controller unit, thin/thick, RDM mode, sharing and the controller's bus sharing (all in `config.hardware.device`; [vsphere-facts.md](vsphere-facts.md)). Clusters, pods, datacenters: name. The heavy host storage properties (`config.storageDevice.hostBusAdapter`, `.scsiLun`, `.multipathInfo`) come from a second collector in pages of 20 hosts, the light properties in pages of 1,000 objects. Exact property paths only, never a whole object. |
| Once a day | `WaitForUpdatesEx` from the empty version on the same two collectors | everything again (catches anything an update missed); no new view, collector or filter |
| Every cycle | `WaitForUpdatesEx` (version token, `maxWaitSeconds` 0, `maxObjectUpdates` paging) on both collectors | only what changed since the last cycle, property by property: 2 calls when nothing did |
| Every cycle | `QueryPerf`, interval 20 s, CSV, explicit counter ids, `startTime` = end of the last stored 5-minute bucket | see the counters below; VMs and hosts in the same batches of up to 250 entities and 4,000 metric ids, 2 calls at once |
| Every cycle (`events`, default on) | `EventManager.QueryEvents`, four event types, `beginTime` = end of the last successful read minus 2 minutes, `endTime` = now, `maxCount` 1,000, `disableFullMessage` | VM reconfigurations that changed a resource setting and vMotion / relocate moves: see "Events" below. Only when a window holds 1,000 or more events: `CreateCollectorForEvents`, `RewindCollector`, `ReadNextEvents` (1,000 a page, at most 10 a cycle), `DestroyCollector` |

Every answer is asked with `Accept-Encoding: gzip` and decoded as it streams in (XML compresses about 10x; the
property collector's multipath tables are most of the first read). Calls go through govmomi's raw `methods.*`
(one SOAP call each): no `find.Finder`, `object.*` or `property.Collector` helpers, no per-object or per-host call.
The session, the counter-id map and the query limit are read once per process.

**Why real-time batches are not cut at `vpxd.stats.maxQueryMetrics`.** That setting limits queries vCenter answers
from its database (historical intervals; Broadcom KB 2107096 "a limit to the number of entities that are included in
a single database query"). Real-time (20 s) data comes from the hosts, and widely used collectors (telegraf's vSphere
input) send real-time queries without that limit. Should a vCenter refuse a batch for its size anyway
(`InvalidArgument` naming `querySpec`), SANset splits it, drops its batch size to the limit it read (then halves),
and keeps that size for the life of the process: one extra call, once.

A changed inventory writes `<kuparashit dir>/vcenter/direct-<source>.json`, at most every 15 minutes, only when its
bytes changed. It has the kuparashit export shape (`vc`, `esx`, `vms`, `ds`) plus optional fields: `hbas`, `pwwns`,
`fc_paths` (I-T nexus per HBA and target WWPN with active, standby and dead path counts) and an `it` field on each
multipath record (the real paths of that device and their state). The kuparashit API source never sees or deletes
this folder. The topology merges it (`kuparashit.MergeDirect`):

- no kuparashit export of that vCenter: the file stands alone (the whole topology works without kuparashit);
- a kuparashit export of the same vCenter: kuparashit stays the base; the file only adds what kuparashit lacks
  (HBA WWNs, per-path state and targets, missing hosts, VMs, datastores and RDMs). Nothing is counted twice.

The VM page's SAN path then uses the real ESXi path list (which array ports the host actually uses, and their
state) where it exists, and the old inference elsewhere.

**ESXi target number (exact path to array port).** Each `fc_paths` pair also carries `"target": T`, ESXi's target
number of that array port on that HBA (the T of `vmhba2:C0:T1:L5`). It is read from each path's key
(`key-vim.host.MultipathInfo.Path-vmhba2:C0:T1:L5`) or, on older ESXi, its name, in the same `multipathInfo` property
SANset already reads: no extra call, no extra property. ESXi numbers targets per HBA, one T per array port, the same
on every device, so the topology keeps it on each HBA-to-array-port pair (`esx_its.target`, NULL when not known; an
older snapshot has no such column). With it:

- the diagnosis' ESXi log step maps a log line's `vmhba2:C0:T1:L5` to exactly one array port and its zone
  ("vmhba2 T1 = FA-1D:4 (zone z_esx01_hba0)") instead of every port the HBA reaches ("one of FA-1D:4, FA-2D:4");
- the multipathing step names each path that is not active ("dead: vmhba2 T1 = FA-1D:4");
- the host's per-path I/O table (Path I/O) shows `vmhba2 T1` next to the array port, with the zone in its tooltip;
- the VM path's targets carry `ESXHBA`/`ESXT` in the API.

A kuparashit export that carries `fc_paths` with `target` (or `target_number`, `t`) is read the same way; kuparashit's
own esx exports have no per-path records today, so without a vcenter source the log step lists every port the HBA
reaches, as before.

### Counters (real-time, 20 s)

| Object | Counters | Series |
|---|---|---|
| VM (powered on, on a connected host) | `virtualDisk.totalReadLatency/totalWriteLatency/numberReadAveraged/numberWriteAveraged/read/write.average`, `readOIO/writeOIO.latest` per disk (`*`); `cpu.ready.summation`, `cpu.usage.average` (the VM page's CPU chart); `mem.swapped`, `mem.vmmemctl`, `mem.swapinRate.average` (host-vm-swap). `mem.active/consumed` only in the live view | the Aria names (`sanset_vm_read_latency_ms`, `_iops`, `_kbps`, `_outstanding_io` and the `*_peak` names of aria/peakkeys.go) with `vm`, `vc`, `moid`, `instance`; `sanset_vm_cpu_ready_pct`, `sanset_vm_cpu_usage_pct`; `sanset_vm_mem_swapped_mb`, `_balloon_mb`, `_swapin_mbps` (MB/s) only for VMs with a sample above 0 in the cycle's window (most VMs never swap: no series of zeros); per disk `sanset_vm_disk_{read,write}_{latency_ms,iops}{disk}` only with `per_disk: true` (off: nothing charts them; the live view shows disks) |
| Host (connected, not in maintenance) | `storageAdapter.*` per vmhba (latency, IOPS, KBps, queue latency); `disk.deviceLatency/kernelLatency/queueLatency/totalLatency` for the 8 LUNs its VMs use most | `sanset_esx_hba_*{vc,host,hba,wwpn}`, `sanset_esx_lun_*{vc,host,naa}` (DAVG, KAVG, QAVG) |
| Host paths (inventory, every cycle) | `multipathInfo` | `sanset_esx_paths`, `_paths_active`, `_paths_standby`, `_paths_dead`, `sanset_esx_multipath_policy{policy}`, and `sanset_esx_path_state{naa,hba,target_wwpn,state}=1` for each path that is not active |

Every 5-minute bucket gets its average and its worst 20-second sample (`*_peak`), stamped with the bucket's end
(vCenter's own sample times). Per-path I/O (`storagePath.*`) is off by default (`path_luns`).

## Events

Who changed a VM's resource settings, and which host it moved from and to, with the time vCenter recorded:

| Event | Kept as | Example (What changed, History) |
|---|---|---|
| `VmReconfiguredEvent` that changed a virtual disk's IOPS limit, the CPU limit or reservation, memory, the memory limit or reservation, or vCPUs | `reconfigure` | Reconfigure VM by CORP\jdoe: disk scsi0:1 IOPS limit unlimited → 150 |
| `VmMigratedEvent`, `DrsVmMigratedEvent` (vMotion) | `vmotion` | vMotion by DRS: host esx-r35-11 → esx-r35-16 |
| `VmRelocatedEvent` (relocate, cold migration) | `relocate` | Relocate VM by CORP\jdoe: host esx02 → esx04, datastore ds-07 → ds-09 |

Other reconfigurations (a backup proxy hot-adding a disk, a renamed VM, notes) are not kept. The old value comes from
the event's `configChanges` (vSphere 6.7 and later: `config.hardware.device(2001).storageIOAllocation.limit: -1 -> 150`);
without it, from SANset's inventory as read before the event (only when that read is older than the event); else the
row says "set to 150". The disk is named by its performance instance (scsi0:1), from the inventory by device key.
The user is the event's `userName`; a DRS move with none reads "DRS".

How it is read (`events.go`): one `QueryEvents` per cycle, after the inventory changes, filtered to the four types,
from the end of the last successful read minus 2 minutes (events are committed a little late and clocks differ; the
event key removes the overlap) to now. The first read of a source covers the last 24 hours; after an outage the read
starts at the last successful end (no-gap rule 3; vCenter keeps events 30 days by default, SANset reads at most 7 days
back). Times are the events' own `createdTime` (rule 2). `QueryEvents` answers the newest 1,000 matches at most: a
window with that many is paged oldest first with a history collector of this session (`CreateCollectorForEvents`,
`RewindCollector`, `ReadNextEvents` of 1,000, `DestroyCollector`), at most 10 pages a cycle; past that the read ends at
the last event read and the next cycle goes on from there. Every call goes through the source's budget (sessions,
calls per second, the 429/503 slow-down, backoff), inside the cycle and its deadline, never overlapping it. A failed
read is a warning on the Sources page (the cycle's numbers are still stored) and moves nothing: the next cycle asks the
same window again. `sanset_vcenter_events_lag_seconds{source,instance}` is how far behind the last good read is.

Where it goes: `<inventory dir>/vcevents/<source>.json` (the last 7 days, at most 20,000 events, one per event key).
Each topology build adds the events it has not recorded yet to the change history (kind `vcevent`, at the event's
time, touching the VM, both hosts and datastores), like ONTAP EMS events: they show on What changed (`/history`), the
VM page's What changed (and its latency chart's change marks) and the hosts' pages from the next build (hourly, or
sooner when the inventory changed: a vMotion does). Turn it off per vCenter with `vcenter.events: false`.

Cost (measured, `TestFullScale` with sansim's meter, 2026-12-12): one `QueryEvents` per vCenter per 5 minutes, +0.2
calls/min per vCenter (steady 14–15 calls per cycle, 2.8–3.0 a minute; first cycle 35–37), a few KB
(`disableFullMessage`). A busy DRS vCenter (30 events an hour in the fake) answers about 3 events per cycle. Off
switch: `vcenter.events: false`.

## VM configuration (snapshots, disk IOPS limits, datastore space)

From answers the collector already gets: no call, property or counter is added for these
(`internal/sources/vcenter/vmconf.go`). Written every cycle at collection time, like the path counts, so they are
re-emitted every 5 minutes. The slow-VM causes `host-vm-snapshot`, `host-ds-full` and
`host-vm-swap` read them (docs/diagnosis.md); any other page may too.

| Series | Labels | From | Written for |
|---|---|---|---|
| `sanset_vcenter_vmconf_vms` | `vc`, `instance` | VMs whose `config.hardware.device` was read | every vCenter source; it says "this vCenter's VM configuration is known", so a VM without the series below has no snapshot and no limit (a vCenter read only through Aria or kuparashit has no marker: "no data") |
| `sanset_vm_snapshot_depth` | `vc`, `vm`, `moid`, `instance` | each virtual disk's backing `parent` chain (flat, SE sparse, sparse, RDM), or a `-00000N.vmdk` file name when the answer has no parents; the deepest disk | VMs running on a snapshot only |
| `sanset_vm_disk_iops_limit` | `vc`, `vm`, `instance`, `disk` (scsi0:1) | `VirtualDisk.storageIOAllocation.limit` (collector.go vmLimitSamples; cause `vm-iops-limit`) | each capped disk |
| `sanset_datastore_capacity_bytes`, `sanset_datastore_free_bytes` | `vc`, `datastore` (name), `moid`, `type` (VMFS, NFS, vsan, VVOL), `instance` | `summary.capacity`, `summary.freeSpace` | every datastore with a capacity (a few thousand series at site scale) |

The datastore pair is generic: used % = 1 - free / capacity per datastore; a datastore-free page can read it as is.
Snapshot age: `count_over_time(sanset_vm_snapshot_depth{...}[7d])` × 5 minutes is the time on a snapshot in the
last 7 days (no age property is read). Memory: `mem.swapped` and `mem.vmmemctl` (KB) and `mem.swapinRate` (KBps)
are three more counter ids per VM in the same `QueryPerf` (13 ids a VM, 3,250 a call of 250 VMs: under the 4,000
cap, so the number of calls is unchanged; requests about 20 % larger).

Simulator: `sansim -fault vmconf` plants a 3-deep snapshot chain, a disk capped at 150 IOPS, a VM swapping at
4 MB/s and a datastore at 2 % free on the first VMs of vc01 (`internal/sim/faults_vmconf.go`).

## No gaps

- `startTime` is the end of the last bucket stored; a failed write asks the same window again.
- vCenter keeps real-time data about an hour: a hole found by the gap checker (by `moid`) or after a failover (the
  newest stored sample, `seeder`) is read again up to 55 minutes back.
- VMs missing in an answer are asked once more in the same cycle; the rest is a warning on the Sources page.

## 20 s for 30 days (Gilad 2026-12-14)
vCenter keeps its real-time (20 s) samples for about an hour. Every 5 minutes the collector already reads
all of them (15 per counter per VM); the main store keeps them as a 5-minute average and the worst 20 s,
for a year. The 20 s store (`vmfine` in the chart, on by default) keeps the 20 s samples themselves for 30
days, for 8 lines per VM: read and write latency, IOPS and KB/s, CPU used and ready
(`sanset_vm20s_<name>`, the same labels as `sanset_vm_<name>`).

- No extra vCenter calls: the same cycle, the same samples, the source's own 20 s times.
- Its own VictoriaMetrics pair (same image, retention 31d, dedup 20 s). It stops taking samples when the
  node has under 150 GB free, before the main store (120 GB), so it can never crowd the main store out. The main store's
  one-year retention and 1-minute dedup stay as they are, so the main store does not grow.
- The collector writes both copies itself, in the background (a slow or down copy never holds up a cycle;
  up to 4 batches wait per copy). Not re-emitted (no-gap rule 1 is for the main store), not refilled
  beyond what a re-asked window sends again.
- The API reads both copies and joins them by time, so one copy down or restarting leaves no hole.
- VM chart, ranges up to 24 h: 20 s lines in place of the 5-minute line, never both. A 5-minute point and
  its peak are left out where 20 s samples cover those 5 minutes; where the 20 s store has a hole, or
  before its first sample, the 5-minute numbers stay. The newest hour is still read from vCenter (the
  stored samples lag one cycle). 7 and 30 days keep 5-minute averages and peaks: at that width they say
  the same.
- Size at full scale, measured 2026-12-14 (SANSET_BIG test with SANSET_FINE_VM, a real VictoriaMetrics
  v1.158.0): 4,238,400 samples per 5 minutes for 36,180 VMs (285,956 series), 55.1M samples in an hour took
  113 MB after a forced merge: 2.05 bytes a sample on the simulator's numbers. A day is 1.22 billion samples,
  so up to ~2.5 GB a day and ~75 GB for 30 days (real numbers are usually calmer and pack smaller).
  VictoriaMetrics deletes a past month's data as whole parts, so a copy can briefly hold up to ~2 months:
  plan ~150 GB on each node. The collector's cycle time did not change (same 15 s steady cycle with and
  without it in the sandbox).
- `vmfine.enabled: false` turns it off: the VM chart then draws only the last hour at 20 s.

## Load at site scale (measured)

`SANSET_BIG=1 go test ./internal/sources/vcenter -run FullScale -v`: 14 fake vCenters (36,180 VMs, 2,540 hosts),
sansim's meter counting every call, budget 5 calls/s per vCenter, all 14 at once.

| | Calls per vCenter | Time (all 14 at once) |
|---|---|---|
| | Before (2026-12-10 morning) | Now |
|---|---|---|
| Steady 5-minute cycle, calls per vCenter | 45–167 (2 `WaitForUpdatesEx` + 43–165 `QueryPerf`) | 14–15 (2 `WaitForUpdatesEx` + 11–12 `QueryPerf`, 250 a call, one at a time, + 1 `QueryEvents`; 13–14 with `vcenter.events: false`; see "Least load on vCenter" below) |
| Calls per minute, steady | 9–33 | 2.8–3.0 |
| First cycle, calls per vCenter | 69–193 | 35–37 (1 `RetrieveServiceContent`, 1 `Login`, 1 view, 2 collectors, 2 filters, 13–14 `WaitForUpdatesEx`, 1 `RetrievePropertiesEx`, 2 `QueryOptions`, 11–12 `QueryPerf`, 1 `QueryEvents`) |
| Answer bytes, steady cycle per vCenter | 14–17 MB | 2.7–3.3 MB (gzip) |
| Answer bytes, first cycle per vCenter | 295–358 MB | 11–14 MB (gzip) |
| Request bytes, steady cycle per vCenter | ~3 MB | ~3 MB (the metric ids of every entity; vCenter is not known to take gzip requests) |
| All 14 at once, steady / first | 34 s / 91–114 s | 19 s / 81–117 s, one call at a time per vCenter (the first read is CPU on the test machine: 14 fakes building and compressing 4 GB of multipath XML) |
| Logins after the first | 0 | 0 |

Samples are identical before and after (587,740 per cycle at site scale with today's counters). The number of `QueryPerf` calls is now
about `entities / 250` (VMs and hosts together): 12 for a 2,700-VM vCenter, asked one at a time, whatever `vpxd.stats.maxQueryMetrics`
is set to. In the collector the 14 vCenters start 5 s apart (45 s, 50 s ... 110 s after the boundary), so they never
start in the same second. vCenter reads real-time data from the hosts' own memory, so the cost on vCenter is small;
SANset never asks for historical intervals.

## Least load on vCenter (Gilad 2026-12-12)

The goal is the least struggle for vCenter and its API, not the fewest calls. What SANset does for that:

- **Only what is used.** Property collector: exact property paths, never a whole object; only changes after the
  first read (2 calls and almost no bytes on a quiet vCenter). Performance: only the counters a page or a cause reads
  (VM disks, CPU ready and used; HBAs; DAVG/KAVG of each host's 8 busiest LUNs, by name, not every LUN), only
  powered-on VMs on connected hosts, only hosts not in maintenance, CSV answers, explicit metric ids (never
  `QueryAvailablePerfMetric`).
- **Real time only.** Interval 20 s, from the end of the last stored 5 minutes to now (15 samples). vCenter reads
  these from the hosts' memory; SANset never asks historical intervals, so the vCenter database is never queried.
- **One call at a time, moderate size.** At most one SANset QueryPerf in vCenter at any moment, of up to 250 VMs
  and hosts and 4,000 metric ids (about 1.5 MB before gzip). vpxd builds each answer whole in memory, so smaller
  answers asked in turn keep its peak memory and threads low. 250 follows VMware's guide for large-scale performance
  retrieval (moderate batches, neither one entity per call nor one giant call) and stays under the 256 real-time
  entities a call that Telegraf's vSphere input uses as the vCenter 6.5+ limit, so no vCenter version refuses a batch
  for its size. 500 (8 calls) and 1,000 (5 calls) a call were tried and left: fewer calls, but bigger answers held
  in vpxd memory. Steady cycle: 2 `WaitForUpdatesEx` + 12 `QueryPerf`, max 1 at once.
- **Ways looked at and not taken (2026-12-12).** vStats REST (`/api/stats`): Technology Preview, and it needs
  acquisition specs created in vCenter, a write. Historical intervals (5 min rollups): read from the vCenter database,
  the expensive path. Asking ESXi hosts directly: SANset reads ESX through vCenter only. A faster poll than 20 s:
  real-time refresh is 20 s, so it would only repeat data.
- **Backs off by itself.** A call slower than 10 s halves the batch from the next cycle; a failed or 60 s call is
  split and asked again (at most 8 a cycle, never on login or network errors); a busy answer slows the whole source
  (docs/source-load.md).
- **One session.** One login per process, reused (SSO logins are the expensive call); logout on stop.
- **Full re-read weekly.** The full inventory read (every host's storage tables again, about 12 MB) is a safety net
  once a week, not daily: every change already comes with the 5-minute change read.
- **Charts and pages.** The VM chart's 20 s hour is one small call for one VM, coalesced, cached 30 s, refreshed every
  5 minutes while open, at most 30 live reads a minute per vCenter; "is this VM read by vCenter" costs no call.
- **Spread out.** The 14 vCenters start 5 s apart, and every source is jittered.

Not done, on purpose: reading idle VMs every 15 minutes instead of 5 (a VM with no disk I/O for an hour is rare, the
saving is under one call per cycle now that a call carries 250 VMs, and it needs per-VM windows); one property
collector instead of two (the two keep the first read's pages small for hosts and large for the rest; vCenter sends
only changed properties either way, so the split costs one call per cycle); gzip on requests (not known to be
accepted by vCenter).

Memory: the multipath table keeps one copy of each HBA key, state, policy and WWN string per host, and path names
only when `path_luns` is set (millions of paths at site scale).

Per-path I/O (host page "Path I/O", VM page path tab, LUN page): ESXi's `storagePath` counters, read and write IOPS
and latency of each HBA-to-array-port path. Read on demand: one `QueryPerf` on the HostSystem for the paths of one
device, or with no device the paths of the devices the host's VMs use most, at most 64 paths
(`GET /api/hosts/{vc}/{host}/paths/live?naa=`, the collector's `/ondemand/vcenter/paths`, same live-read queue as a
VM: coalesced, cached 30 s, 30 a minute per vCenter). The counter instance is ESXi's path runtime name; when the
inventory keeps no names (`path_luns` 0) it is built from the WWNs: `fc.<hba wwnn>:<hba wwpn>-fc.<target
wwnn>:<target wwpn>-<naa>` (FC only; iSCSI and NVMe/TCP paths are skipped and counted). Each path is laid over the
topology for its switch port, array port or LIF and ALUA state, and checked: no I/O while its siblings carry it
(round robin, optimized paths only), much slower than its siblings (2x their median and 3 ms more: a cable, optic or
port), most I/O on non-optimized paths, dead paths. Without a vcenter source for the host (Aria or kuparashit only)
the card says per-path I/O needs the vCenter source.

Stored per-path history: `path_luns: N` asks the same counters every cycle for the N devices per host its VMs use
most, stored as `sanset_esx_path_{read,write}_{iops,latency_ms}{vc,host,naa,hba,wwpn,target_wwpn}` and shown as the
card's average over the range (`GET /api/hosts/{vc}/{host}/paths/io`). Cost at site scale (2,540 hosts, about 8
paths a device, 4 counters): 2,540 x N x 8 x 4 = about 81,000 x N metric ids and series per cycle, so with N = 4
about 325,000 more series (a third of the 1M budget) and about 80 more `QueryPerf` calls per 5 minutes across the 14
vCenters (4,000 ids a call; about 6 more per vCenter). That is why it is off by default and the live read is the
normal way.

Live read (the VM page's chart): one `QueryPerf` for one VM, through the collector's live-read queue (coalesced,
cached 30 s, at most 30 a minute per vCenter, `GET /api/vms/{vc}/{name}/live?window=1h`). For a VM a vcenter source
has (`?check=1`, no call to vCenter) and a range of 24 h or less, the chart's last hour is vCenter's 20 s samples
(about 180, real time kept on the hosts for an hour) in place of the 5-minute line, never both; older parts of the
range are the stored 5-minute averages and worst 20 s. No separate panel (Gilad 2026-12-12: fewer sections). VM
latency there is weighted by each disk's IOPS; IOPS and throughput are the disks' sum.

## Aria and vCenter together

Both write the same metric names. A VM that a vcenter source delivered numbers for in the last 15 minutes has its
Aria samples of those names dropped before they are stored (`vcCover`, `internal/collector/vcenter.go`): charts and
answers show vCenter's real 20-second data where it exists and Aria's elsewhere, never a mix in one bucket. When the
vcenter source stops, Aria's numbers are stored again after 15 minutes. Aria is still read as before (its calls are
cheap and it keeps history SANset can refill from). Queries already use `max by (vc, vm)`, so the one bucket where
both exist (start-up) is not doubled. Expect a short warning from Aria's gap checker in the cycles after a vcenter
source starts (Aria's object count drops); it settles by itself.

Series: about 20 per powered-on VM (plus 4 per extra disk) and ~40 per host. A site read only by vCenter has ~0.9M
VM series instead of Aria's ~0.5M; `per_disk: false` saves the per-disk ones.

## vCenter 7, 8 and 9 (2026-12-12)

Gilad's vCenters are mostly 7.0 and 8.0, moving to 9.0. The collector needs no setting per version:

- **API version.** SANset reads `AboutInfo.apiVersion` before signing in and speaks that version (6.7.3, 7.0.3.0,
  8.0.3.0, 9.0.0.0), capped at the newest the built-in govmomi knows (9.1.0.0 today). A newer vCenter (9.2+) is
  asked in 9.1, which it still answers, so it never sends object types the decoder cannot read.
- **Same calls on all.** `WaitForUpdatesEx`, `RetrievePropertiesEx`, `QueryPerf` (real-time, 20 s) and the property
  paths SANset reads are the same in 7, 8 and 9 (SOAP / vim25 is still the full API in 9.0). Only `nvmeTopology`
  (NVMe-oF controllers) is asked on 7.0+, never on 6.7.
- **Counters by name.** Counter ids are read from `PerformanceManager.perfCounter` on each vCenter and matched by
  name (`disk.totalReadLatency.average` ...), never hard-coded, so ids that differ between versions do not matter.
- **Load advice is the same.** Real-time data comes from the hosts' memory on all three; 250 entities a call, one at a
  time, no historical intervals.
- **Sign-in.** Username and password through the session manager (SSO / LDAP or AD-over-LDAP identity source).
  9.0 removed Integrated Windows Authentication (direct AD join); SANset never used it. Use a read-only role user.
- **TLS.** 8.0 U3 and 9.0 have TLS profiles (`COMPATIBLE`, `NIST_2024`: TLS 1.2 with AES-GCM ECDHE suites, or 1.3).
  SANset offers TLS 1.2 and 1.3 with those suites by default; `tls_legacy` only for old gear.
- **Not used:** the VI/JSON API (8.0 U1+). It runs the same vpxd work as SOAP and 7.0 lacks it; SOAP with gzip
  answers works on all three.
- **Tested:** the fake vCenters answer as 8.0.3, 7.0.3, 6.7.0 and 9.0.0 in turn (full-scale test covers all four);
  `TestSpeakVersion` checks the version cap.

QoS: each virtual disk's `storageIOAllocation` (already in `config.hardware.device`, no extra call): a disk with
`limit` > 0 gets `sanset_vm_disk_iops_limit{vc,vm,disk,datastore,naa}` (plus `moid`, `instance`; `naa` for an RDM),
and `sanset_vm_disk_iops_limits{vc}` counts them (0 = read, none). Shares level kept in the inventory. Unverified on site.
Sim: one VM in 40 has its home disk limited, one `sql-*`/`db*` VM in three about half of its first six data disks (500, 1000, 2000, 5000).

## Simulator

`sansim -vcenter` serves one lean SOAP fake per vCenter (same VM, host, datastore, NAA and WWPN names as the other
fakes; versions 8.0.3, 7.0.3, 6.7.0, 9.0.0 in turn; query limits 256, -1 and unreadable in turn) after the brain's
ports, and adds vcenter sources to the written config. Off by default: the full-scale truth checks plant Aria's
numbers. `TestAgainstVCSim` runs the client against govmomi's vcsim as well.

## Only the counters SANset reads (2026-12-11)
The 5-minute cycle asks only counters some page, chart or slow-VM cause reads. Dropped from the cycle: VM `cpu.usage` and
`mem.*` (live view only), host `cpu.usage` and `mem.usage`, `storageAdapter.outstandingIOs`; per-disk series off by default.
Full scale (14 vCenters): 552,420 samples per cycle instead of 937,160 (-41%), answers ~2.1-2.3 MB per vCenter per cycle
instead of 2.7-3.3 MB, calls unchanged (13-14: one call carries 250 entities either way).
