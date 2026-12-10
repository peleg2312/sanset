# vCenter read directly (vSphere Web Services, SOAP): what SANset reads, by version

Source type `vcenter`, one source per vCenter, a read-only user (the built-in Read-only role on the vCenter root,
propagated). Code: `internal/sources/vcenter` (a small vim25 SOAP client on the standard library, no govmomi).
Settings: `sources[].vcenter.*` in docs/config.md, or Settings > Sources > vCenter (read directly).

Supported: vSphere 6.7, 7.0 and 8.0 (vCenter Server Appliance). `sanset probe` warns on anything older than 6.7 or on
an ESXi host instead of a vCenter (`about.apiType` not `VirtualCenter`). Every call is a read: SANset sends only
`RetrieveServiceContent`, `Login`, `Logout`, `CurrentTime`, `CreateContainerView`, `RetrievePropertiesEx`,
`ContinueRetrievePropertiesEx` and `QueryPerf`; the client refuses any other operation before it leaves the pod.
A container view lives in the vCenter's session only (nothing is saved in its inventory) and goes with the session.

## Calls

| When | Call | What |
|---|---|---|
| once per session | `RetrieveServiceContent`, `Login` (cookie `vmware_soap_session` kept and reused) | version, instance UUID, the managers' refs |
| once per session | `CreateContainerView` on the root folder, types HostSystem, VirtualMachine, Datastore, ClusterComputeResource, ComputeResource, StoragePod | one view all reads page through |
| hourly (`vcenter.inventory_every`) | `RetrievePropertiesEx` + `ContinueRetrievePropertiesEx`, `maxObjects` 500 (hosts 25), explicit `pathSet`, never `all` | hosts: `name`, `parent`, `runtime.connectionState`, `runtime.inMaintenanceMode`, `summary.config.product.{version,build}`, `config.multipathState` (path names and states: compact). VMs: `name`, `runtime.host`, `runtime.powerState`, `config.template`, `config.hardware.numCPU`, `config.hardware.device`, `summary.config.vmPathName`, `datastore`. Datastores: `name`, `parent`, `summary.{type,capacity,url}`, `info`. Clusters and pods: `name` |
| when a host's path or HBA set changes, else once a day per host | `RetrievePropertiesEx` on 5 hosts at a time | `config.storageDevice.{hostBusAdapter,scsiLun,multipathInfo}`: HBA WWNs, driver, model; NAA per LUN, queue depth; PSP and SATP. The big answer, so only when needed |
| once a day | `RetrievePropertiesEx` on PerformanceManager `perfCounter` | counter keys by `group.name.rollup`; only the ones below are asked |
| every 5 min | `QueryPerf`, `format=csv`, `intervalId=20` (realtime), `startTime` = last successful end | VMs (powered-on only): 100 per call; hosts (connected only): 20 per call, HBA and LUN instances in the same call |
| after a gap older than ~55 min | `QueryPerf` `intervalId=300` (5-min history), at most 2 h per cycle, back to `max_refill` (24 h) | the same counters; needs statistics level 3 for the instance counters |
| on stop | `Logout` | |

A `NotAuthenticated` fault (session expired or vCenter restarted) logs in again once. `InvalidLogin` or `NoPermission`
holds sign-ins for 15 minutes (AD lockout). A `ManagedObjectNotFound` on the view (vCenter restarted) creates a new view.

## Counters

| Series (same names and labels as the Aria collector) | Counters |
|---|---|
| `sanset_vm_{read,write}_latency_ms`, `_iops`, `_kbps`, `sanset_vm_outstanding_io`, each with `*_peak` | `virtualDisk.{totalReadLatency,totalWriteLatency,numberReadAveraged,numberWriteAveraged,read,write}.average`, `virtualDisk.{readOIO,writeOIO}.latest`; disks summed (IOPS, KB/s, OIO), latency weighted by IOPS |
| `sanset_vm_cpu_ready_pct` | `cpu.readiness.average`, else `cpu.ready.summation` / (20 s x 1000) x 100 / vCPUs |
| `sanset_esx_hba_*` (`hba`, `wwpn`) | `storageAdapter.{totalReadLatency,totalWriteLatency,numberReadAveraged,numberWriteAveraged,read,write,queueLatency,outstandingIOs}.average` |
| `sanset_esx_lun_{device,kernel,queue,total}_latency_ms` (`naa`) | `disk.{deviceLatency,kernelLatency,queueLatency,totalLatency}.average`, only LUNs the host's VMs use, at most `vcenter.host_luns` (32) per host |
| extras (`vcenter.extra`, on): `sanset_vm_{cpu,mem}_usage_pct`, `sanset_vm_mem_{balloon,swapped}_kb`, `sanset_vm_net_{rx,tx}_kbps`, `sanset_esx_{cpu,mem}_usage_pct` | `cpu.usage.average`, `mem.usage.average`, `mem.vmmemctl.average`, `mem.swapped.average`, `net.{received,transmitted}.average` |

Each 5-minute window (B-5m, B] gives the average and the peak (worst 20 s sample), stamped B, the source time; a window
is used only once the entity's newest sample has reached B. Percent counters are in hundredths, divided by 100.
VM labels: `vc`, `vm`, `aria_id` = `<vc>/<moref>`, `instance`. A VM that sends no numbers is asked once more alone in the
same cycle (no-gap rule 4); still missing, it is listed in the source's warning.

## Inventory

Written hourly as `<inventory_dir>/vcenter/<vc>.json` in kuparashit's export layout (docs/vendor/kuparashit.md):
hosts with pWWNs, LUNs, cluster, HBAs and the per-LUN multipath block (`paths`, `active`, `standby`, `dead`,
`path_list`, PSP, SATP, queue depth), VMs with host, datastores and NAAs (RDMs by `deviceName` or `vml.` + LUN UUID),
datastores with NAAs (VMFS extents; NFS as `nfs://`, vSAN and vVol by URL). The topology reads these exactly as
kuparashit files. Also exported every cycle: `sanset_esx_paths`, `sanset_esx_paths_active`,
`sanset_esx_multipath_policy`, `sanset_vcenter_{hosts,vms,vms_powered_on,datastores,paths_dead,missing_vms,info}`.

## With Aria and kuparashit too (dedupe)

- `vcenter.prefer_perf: direct` (default): the Aria collector skips that vCenter's VMs and hosts while this source
  has written numbers in the last 15 minutes; when it stops, Aria takes them back on its next cycle. `aria`: this
  source reads no numbers while Aria has written that vCenter in the last 15 minutes.
- `vcenter.prefer_inventory: direct` (default): the topology uses this source's file for that vCenter and drops
  kuparashit's; a file older than 26 h (or none) falls back to the other one. `kuparashit`: the reverse.
- The vCenter name (`vcenter.name`, else the source name) must match what kuparashit and Aria call it (exact or the
  first DNS label).
- Setups without a `vcenter` source are unchanged.

## Stays unconfirmed (needs a site probe)

- Whether the vCenter's reverse proxy gzips SOAP answers (asked with `Accept-Encoding: gzip`; plain works too).
- `storageAdapter.queueLatency` and `outstandingIOs` exist on every version (probe lists missing counters; missing ones
  are skipped, not an error).
- Statistics level 3 or higher for 5-minute history of instance counters (refill older than 1 hour). At level 1 the
  refill is VM aggregates only.
- Round-robin IOPS limit (`esxcli ... roundrobin`) is not in the vim API: the `mp_rr_iops` check stays a kuparashit
  check. The FI (UCS) column stays empty from this source: UCS Central fills it.
