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
| Once per process | `RetrievePropertiesEx` `perfCounter`; `QueryOptions` `config.vpxd.stats.maxQueryMetrics`, `VirtualCenter.FQDN` | counter ids by `group.name.rollup`, the query limit (256 when unreadable, SANset's own cap 1,024 when -1) |
| First cycle and once a day | `CreateContainerView` + two `CreatePropertyCollector`/`CreateFilter`, then `WaitForUpdatesEx` pages | VMs: name, host, power, uuid, instance uuid, template, CPUs, memory, virtual disks (backing file, datastore, RDM device and LUN uuid). Hosts: name, parent, connection state, version, build. Datastores: name, type, capacity, free, VMFS extents, NFS remote, parent pod. Clusters, pods, datacenters: name. The heavy host storage properties (`config.storageDevice.hostBusAdapter`, `.scsiLun`, `.multipathInfo`) come from a second collector in pages of 20 hosts, the light properties in pages of 500 objects. |
| Every cycle | `WaitForUpdatesEx` (version token, no wait) on both collectors | only what changed since the last cycle: 2 calls when nothing did |
| Every cycle | `QueryPerf`, interval 20 s, CSV, `startTime` = end of the last stored 5-minute bucket | see the counters below, batched (≤ the query limit of metric ids and ≤ 64 entities per call), 3 calls at once |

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

### Counters (real-time, 20 s)

| Object | Counters | Series |
|---|---|---|
| VM (powered on, on a connected host) | `virtualDisk.totalReadLatency/totalWriteLatency/numberReadAveraged/numberWriteAveraged/read/write.average`, `readOIO/writeOIO.latest` per disk (`*`); `cpu.ready.summation`, `cpu.usage.average`, `mem.active/consumed/vmmemctl/swapped.average` | the Aria names (`sanset_vm_read_latency_ms`, `_iops`, `_kbps`, `_outstanding_io` and the `*_peak` names of aria/peakkeys.go) with `vm`, `vc`, `moid`, `instance`; per disk `sanset_vm_disk_{read,write}_{latency_ms,iops}{disk}` for VMs with more than one disk; `sanset_vm_cpu_ready_pct`, `sanset_vm_cpu_usage_pct`, `sanset_vm_mem_{active,consumed,balloon,swapped}_mb` |
| Host (connected) | `storageAdapter.*` per vmhba (latency, IOPS, KBps, outstanding I/Os, queue latency); `disk.deviceLatency/kernelLatency/queueLatency/totalLatency` for the 8 LUNs its VMs use most; `cpu.usage`, `mem.usage` | `sanset_esx_hba_*{vc,host,hba,wwpn}`, `sanset_esx_lun_*{vc,host,naa}` (DAVG, KAVG, QAVG), `sanset_esx_cpu_usage_pct`, `sanset_esx_mem_usage_pct` |
| Host paths (inventory, every cycle) | `multipathInfo` | `sanset_esx_paths`, `_paths_active`, `_paths_standby`, `_paths_dead`, `sanset_esx_multipath_policy{policy}`, and `sanset_esx_path_state{naa,hba,target_wwpn,state}=1` for each path that is not active |

Every 5-minute bucket gets its average and its worst 20-second sample (`*_peak`), stamped with the bucket's end
(vCenter's own sample times). Per-path I/O (`storagePath.*`) is off by default (`path_luns`).

## No gaps

- `startTime` is the end of the last bucket stored; a failed write asks the same window again.
- vCenter keeps real-time data about an hour: a hole found by the gap checker (by `moid`) or after a failover (the
  newest stored sample, `seeder`) is read again up to 55 minutes back.
- VMs missing in an answer are asked once more in the same cycle; the rest is a warning on the Sources page.

## Load at site scale (measured)

`SANSET_BIG=1 go test ./internal/sources/vcenter -run FullScale -v`: 14 fake vCenters (36,180 VMs, 2,540 hosts),
sansim's meter counting every call, budget 5 calls/s per vCenter, all 14 at once.

| | Calls per vCenter | Time (all 14 at once) |
|---|---|---|
| First cycle (login, setup, full paged inventory, numbers) | 69–193 | 91 s |
| Steady 5-minute cycle | 45–167 (2 `WaitForUpdatesEx` + 43–165 `QueryPerf`) | 34 s |
| Calls per minute, steady | 9 (limit -1) to 33 (limit 256) | deadline 180 s |
| Logins after the first | 0 | |

The number of `QueryPerf` calls is about `(VMs × 14 + hosts × ~60) / limit`: a 2,700-VM vCenter with the default
limit 256 needs ~165 calls per 5 minutes, at 5 calls/s about 33 s of a 180 s deadline. Raising
`vpxd.stats.maxQueryMetrics` on vCenter (or -1) cuts that to ~45. vCenter reads real-time data from the hosts' own
memory, so the cost on vCenter is small; SANset never asks for historical intervals.

Live read (VM page, "Live, 20 s"): one `QueryPerf` for one VM, through the collector's live-read queue (coalesced,
cached 30 s, at most 30 a minute per vCenter, `GET /api/vms/{vc}/{name}/live`). The panel shows only when a vcenter
source has the VM (`?check=1`, no call to vCenter).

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

## Simulator

`sansim -vcenter` serves one lean SOAP fake per vCenter (same VM, host, datastore, NAA and WWPN names as the other
fakes; versions 8.0.3, 7.0.3, 6.7.0, 9.0.0 in turn; query limits 256, -1 and unreadable in turn) after the brain's
ports, and adds vcenter sources to the written config. Off by default: the full-scale truth checks plant Aria's
numbers. `TestAgainstVCSim` runs the client against govmomi's vcsim as well.
