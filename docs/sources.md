# How SANset reads each source

Goal: fast, accurate, only the fields we use, and light on every system.
All timings are estimates for this estate; replace them with `sanset probe` results.

| Source | Every 5 min | Hourly / on change | Parallel | Estimated cycle |
|---|---|---|---|---|
| Aria / VCF Operations (2 instances, ~41k objects) | `POST /suite-api/api/resources/stats/query`, ~1,000 resource IDs per call, explicit statKeys (~8: disk latency avg + peak, IOPS, throughput), `metrics: true`, `begin` = last successful end minus one interval, or the newest sample of a vCenter published late (up to 30 min) | Resource ID list (with each VM's `VMEntityVCID`) and the vCenter adapter instances (`VCURL`, `VMEntityVCID`), one short list | 2 calls per Aria | 45–90 s |
| Unisphere (5 servers, 24 arrays) | Enhanced API (10.1+): `GET /univmax/rest/v1/systems/{id}/performance-categories/{StorageGroup,FEPort,SRP,FEDirector}` with select/filter; read just after the 5-min interval closes | `GET /univmax/rest/v1/systems/{id}/volumes` and `/storage-groups` with select, paged; staggered across the hour; masking for impact: `/masking-views` (id, storage group, port group, host or host group), `/port-groups` (id, ports), `/hosts` (id, initiators), `/host-groups` (id, hosts), 4 calls per array per hour, best effort, last good kept; a Unisphere without these objects (404) falls back to classic `/sloprovisioning/symmetrix/{id}/maskingview`, `/portgroup/{id}`, `/host/{id}`, `/hostgroup/{id}` at most 400 calls per array per hour, details cached and the oldest refreshed first; SRDF groups, replicated storage groups and snapshot counts via the classic replication API (GETs, at most 200 SGs per array per hour, docs/replication.md); RDFA category every 5 min only on arrays with SRDF/A | 1 session per Unisphere (Dell limit: 5 clients, 50 GET/s) | 30–60 s |
| ONTAP via Harvest (18 clusters) | RestPerf, objects trimmed to what SANset shows (volume, lun, namespace, node, aggr, fcp, lif) | Rest collector (adds SnapMirror for the replication page; Aggregate for capacity). SANset reads the LUN, volume and FC LIF labels from VictoriaMetrics hourly for the topology, never ONTAP itself | 1 poller per cluster group, jitter | 10–40 s per cluster |
| PowerFlex (20 systems) | One bulk statistics call per system (verify `querySelectedStatistics` on the gateway version) | Inventory via the delta mechanism | 5 at a time | 10–20 s total |
| MDS (12 switches) | One NX-API call per switch with the smallest command set that returns CRC, credit loss, TxWait, utilisation | Zones, FLOGI, FCNS | 1 per switch, spread 25 s apart | 3–10 s each |
| MDS DIRL (round 2) | `show fpm ingress-rate-limit status`, joined into the same 5-min call, only on switches at 8.5(1)+ with DIRL in the port-monitor config | — | 0 extra (1 on a switch read command by command) | < 1 s |
| kuparashit (14 vCenters) | — | Diff of each new snapshot only | 1 | 10–30 s per change |
| OpenShift (4 clusters) | — | Paged LIST (limit 500) of PVs, PVCs, pods and storage classes, hourly (docs/source-load.md) | 1 | a few seconds |
| OpenShift Thanos (with `thanos_url`) | — | Instant queries: PVC fullness every 15 min (2), node paths hourly (1), node-side await and IOPS of the PVs' multipath devices every 5 min (1) (docs/openshift.md) | 1 | under a second each |
| UCS Central | — | Daily, plus on demand for one host | 1 | — |
| vCenter direct, optional (`type: vcenter`, 14 vCenters, docs/vcenter.md) | `PerformanceManager.QueryPerf`, real-time (20 s) counters only, from the last complete 5-min bucket, CSV, gzip, VMs and hosts together in batches of 250 entities (real-time queries are not cut at `vpxd.stats.maxQueryMetrics`; it is the fallback if vCenter refuses a batch): VM disk latency/IOPS/KBps/OIO per virtual disk, CPU ready and usage, memory; host HBA, per-LUN DAVG/KAVG/QAVG (top 8 LUNs), CPU and memory. 11–12 calls per vCenter | `WaitForUpdatesEx` on a container view (only the properties SANset uses): changes only, 2 calls per cycle; full paged read once a day on the same collectors; writes a kuparashit-format file (`<kuparashit dir>/vcenter/direct-<source>.json`) with HBA WWNs and per-path state | 1 session per vCenter, 2 calls at once, 5 calls/s; the 14 start 5 s apart | ~8 s steady, ~60–80 s first read |
| VAST VMS | `monitors/ad_hoc_query` for the cluster, CNodes, views and the mapped block volumes (ids in batches of 200), else `monitors/topn`, else the cluster object's own numbers (docs/vendor/vast.md) | clusters, cnodes, dnodes, tenants, vippools, views, quotas, volumes, blockhosts, block mappings with `fields=` and paging | 1 | a few seconds |

Per-device PowerMax metrics: on demand, or every 5 minutes in ranged calls when `unisphere.device_metrics` is on (docs/per-lun.md). Per-path detail: on demand only, through the per-source queue.

PowerMax identity: a device's NAA is its `effective_wwn` (what hosts see). An SRDF/Metro R2 or a migration
target answers with another device's WWN, so two devices on two arrays share one NAA; the LUN's device is the
one whose own `wwn` it is (the R1). An array that two Unisphere servers both see as local is stored once in the
topology (first source by name); its metrics come in twice (one `instance` each), so every per-group number is
read with `max by`, never summed across instances.
Caps, busy-answer slow-down and measured calls per minute: docs/source-load.md.

## ONTAP FC LIFs
SANset's Harvest template `sanset_fc_lif.yaml` (in the chart) reads `GET /api/network/fc/interfaces` hourly.
It exports `fc_lif_labels{cluster,svm,lif,wwpn,home_node,home_port,state}`. The collector reads it with the LUNs.
A LIF WWPN that logs in to an MDS port (FLOGI/FCNS) gives the NetApp array port on the path:
HBA -> MDS port -> LIF -> SVM -> LUN. A NetApp LUN's lanes keep only its own cluster's LIFs.
No `fc_lif_labels`: the old way stays (OUI `00:a0:98`, cluster named from the LUNs on the same HBA).

Assumptions to confirm on site (`sanset probe` Harvest field check lists `fc_lif_labels`):
- ONTAP REST fields `name`, `wwpn`, `svm.name`, `location.home_node.name`, `location.home_port.name`, `state`.
- Harvest picks the template from `conf/rest/9.10.0/`. With Harvest of your own, add the template there.
- Harvest writes the WWPN in colon form. SANset also accepts bare hex.
- A template of your own may name the series `fcp_lif_labels`/`fc_interface_labels`, the WWPN `port_address`/`port_name`
  and the SVM `vserver`: all are read. Without any, the probe names the LIFs Harvest's default `fcp_lif_*` perf series
  carry (no WWPN there) and says to add the template.
- PowerMax front-end ports: enhanced `/systems/{id}/ports` (any id/WWPN attribute names); none there, the classic
  `sloprovisioning/symmetrix/{id}/port` list plus one read per front-end port (max 256 per array per hour, cached 24 h).

## NetApp ONTAP read directly (`type: ontap-rest`)
Instead of, or as well as, Harvest: one source per cluster, a read-only REST user. The collector is a light
built-in Harvest: it writes the series SANset reads from Harvest (same names and labels, plus
`sanset_source="ontap-rest"`), so nothing downstream changes. Hourly inventory with only the fields used (a
4-call count check every 15 min reads it early on a change); every 5 min the counter manager tables
(`/api/cluster/counter/tables/<t>/rows?counters.name=...`, ONTAP 9.11/9.12+), else the objects' raw
`statistics` (9.7-9.10); EMS storage events since the last read. Refused fields and missing paths are
remembered an hour per server. Clusters read both ways are shown once: Harvest is the main source, the direct read only fills what Harvest lacks (1.1.5).
The inside-the-node series of the deeper diagnosis (CPU domains, WAFL CPs, aggregate disk busy, FC link
errors) come from the `system:node`, `wafl`, `disk:constituent` and `fcp` tables (9.11+ only).
Paths, fields, counters, versions and what a site probe must confirm: docs/vendor/ontap-rest.md.

### Any NetApp address, found on its own (`type: netapp` = `ontap-rest`)
The user gives an address and an account, nothing else. On the first cycle (again after a failed one, at most
every 10 min, and daily) the source asks, cheapest first: ONTAP's `/api/cluster` (a cluster), Unified Manager's
`/api/datacenter/cluster/clusters` (Active IQ Unified Manager / OCUM), Console's `/occm/api/occm/system/about`
(a NetApp Console agent), a Harvest exporter's `/metrics`. Then it reads it that way:

| Address | What SANset reads | What it lacks |
|---|---|---|
| ONTAP cluster | everything above, directly | nothing |
| Unified Manager | every cluster it manages, through its API gateway (`/api/gateways/<uuid>/<ONTAP path>`) with the same code as a direct read: same series, marked `sanset_source="aiqum"`; one budget for the whole Unified Manager; clusters a direct source reads are skipped | nothing, when API Gateway is on (else only the cluster list, with the reason) |
| NetApp Console agent | working environments and their volumes (size, used, snapshots, autosize) hourly, `sanset_source="console"` | LUNs and serials, LUN maps, FC LIFs, numbers per second, events (docs/vendor/netapp-console.md) |
| Harvest exporter | its `/metrics`, stored as Harvest's own series | what that Harvest lacks |

Several sources can cover one cluster. Per cluster and per kind of data (inventory and space, LUN maps and FC LIFs,
performance, events) the query layer reads only the best reader that has that kind lately: ONTAP direct, then
Unified Manager, then Harvest, then Console (`metrics/netappdirect.go`; each reader writes a marker
`sanset_ontap_direct_info{cluster,sanset_source,kinds}` every cycle, Harvest's kinds come from four small queries;
a reader silent 15 min drops out and the next one takes over). Nothing counts twice. Settings > NetApp shows, per
cluster and kind, which reader is used and why, and what each address turned out to be. The exclude list applies to
all of them, and SANset does not ask a cluster, Unified Manager or Console for an excluded cluster at all.

## Peaks (Aria: the worst 20 s of each 5 minutes)
Aria's vCenter adapter collects 15 real-time 20-second samples per 5 minutes and stores their average and, as
"peak within collection cycle" stats, their worst (Broadcom KB 444403: "Virtual Disk | Peak Latency within collection
cycle" = peakReadLatency + peakWriteLatency, ms; "Guest | Peak Disk Queue within collection cycle"). SANset never
polls vCenter, so these are the only sub-5-minute numbers for a VM. Their keys differ per Aria version and policy, so
once per resource list (hourly) the collector reads one VM's stat keys (`GET resources/{id}/statkeys`, the same call
the alias search uses: one call serves both) and classifies every `virtualDisk` key (plain or
`:Aggregate of all instances`; a single disk instance only when it is the VM's only one) whose stat name contains
"peak", any case (`internal/sources/aria/peakkeys.go`):

| Stat name has | Metric |
|---|---|
| latency + read | `sanset_vm_read_latency_peak_ms` |
| latency + write | `sanset_vm_write_latency_peak_ms` |
| latency, neither | `sanset_vm_latency_peak_ms` (read and write together) |
| iops / command / number + read | `sanset_vm_read_iops_peak` |
| iops / command / number + write | `sanset_vm_write_iops_peak` |
| kbps / throughput / rate / bytes, or just read (`read_peak`, `peakRead`) | `sanset_vm_read_kbps_peak` (KBps, as `read_average`) |
| the same + write | `sanset_vm_write_kbps_peak` |
| `guest*` group, "queue" | `sanset_vm_disk_queue_peak` |
| any other peak | the default name of its plain key (`sanset_aria_virtualdisk_...`) |

The chosen keys join the stats query's `statKey` list (parameters of the same call, no extra calls per cycle).
A metric a configured key already fills with numbers is not asked twice; configured keys keep working. The collector
logs once per Aria what it learned ("aria: peak stats found"), and `sanset probe` prints an `aria peak keys` line.
For peaks to appear the site's Aria must keep them: the Virtual Machine "Peak ... within collection cycle" metrics
collected (enabled in the policy that applies to the VMs) and listed by `GET resources/{id}/statkeys`. With none, the VM chart says "this Aria keeps no peak values; showing 5-min averages".

**Average and max everywhere** (`internal/api/loadmax.go`). Every IOPS and MB/s number (VM Load row, VM disk chart,
Disks tab, LUN / datastore / RDM page, host page datastore rows, VM and LUN list columns) is shown as "average · max",
and the max says what it is (`IOPSMaxKind`, `BpsMaxKind`, `MaxKind`); an average is never called a peak:

| Object | Average | Max | Kind |
|---|---|---|---|
| VM, Aria keeps peaks | 15-min average | highest `*_peak` in the 15 min (worst 20 s) | `peak` |
| VM, no peak key | 15-min average | `max_over_time` of the 5-min averages | `avg5`, "max 5-min avg" |
| NetApp LUN (Harvest) | `avg_over_time` | `max_over_time` of Harvest's own samples (often 1 min) | `array` |
| PowerMax, PowerFlex | `avg_over_time` | `max_over_time` of 5-min samples | `array5`, "array samples every 5 min" |

Totals add the read and write maxima. The VM chart's peaks use `max_over_time(peak[step])` when a step holds several
cycles, and without peaks it gets `*_max5` lines (highest 5-min average per step) only then. The LUN page's chart
draws `max_over_time(x[step])` next to `avg_over_time(x[step])` where it says more (Harvest, or steps over 5 min) and
lists the highest of the last 15 min and of the range. Sorts: `-iopsmax`, `-mbpsmax` (VM and LUN lists). All of it is
VictoriaMetrics reads of series already stored, cached like the averages: no extra source calls.

## ESXi hosts from Aria (`aria.hosts`, on by default)
"Look at the ESX in vROps and see what paths it has": each Aria also reads its HostSystems (`internal/sources/aria/hosts.go`).

| When | Call | What |
|---|---|---|
| hourly, with the VM list | `GET resources?resourceKind=HostSystem` (one page of 5,000) | host ids, names, VCID |
| hourly | `GET resources/{id}/properties` and `/statkeys` of one host | the key spellings this Aria uses (like keyalias.go): `config\|storageDevice\|...` or `configuration\|storagedevice\|...`, any case |
| hourly | `POST resources/properties/latest/query` (500 hosts per call, `instanced: true`); where it is missing (404/405/400) `GET resources/properties?resourceId=...` (50 per call, every property) | `...plugStoreTopology\|numberofPath`, `...multipathInfo\|numberofActivePath`, `...multipathInfo\|multipathPolicy`, `storageAdapter:<vmhba>\|port_WWN` |
| every cycle | `POST resources/stats/query`, 100 hosts and at most 2,000 keys per call | `storageAdapter:<vmhba>\|totalRead/WriteLatency_average, numberRead/WriteAveraged_average, queueLatency_average, outstandingIOs_average`; `disk:<naa>\|device/kernel/queue/totalLatency_average`; `cpu\|usage_average` (host CPU usage, `sanset_esx_cpu_usage_pct`: one key more per batch, game days 2026-12-11) |

Host identity: the vCenter by VCID (as for VMs), the name exact (any case), else by its first DNS label when unique in
that vCenter (FQDN vs short); with no vCenter, by name when only one vCenter has it. HBA WWNs are normalised
(colons, case, `0x`, decimal) and checked against the host's kuparashit pwwns (problem `host_wwpn_unknown`). Only FC
adapters (with a WWN) are kept. Per-LUN stats are asked and kept only for LUNs kuparashit lists for the host, the ones
its VMs use first, at most `aria.host_luns` (16) per host: 2,540 x 16 x 4 = 160k series at most.

Metrics (labels `vc`, `host`, `instance`): `sanset_esx_paths`, `sanset_esx_paths_active`, `sanset_esx_multipath_policy{policy}`
(info, 1) from the hourly properties, sent every cycle; `sanset_esx_hba_{read,write}_latency_ms`, `sanset_esx_hba_{read,write}_iops`,
`sanset_esx_hba_queue_ms`, `sanset_esx_hba_outstanding_io` (+`hba`, `wwpn`) and `sanset_esx_lun_{device,kernel,queue,total}_latency_ms` (+`naa`)
at Aria's sample time; all re-emitted between cycles like the VM numbers. Counts: `sanset_aria_hosts`, `sanset_aria_hosts_unmapped`,
`sanset_aria_hosts_with_paths`. Shown on the host page (Paths card), the VM path view's HBA card, the check
`esx_paths_inactive` (warn) and the slow-VM diagnosis (DAVG/KAVG, docs/diagnosis.md). `sanset probe` prints
`aria host paths keys`, `aria HBA metrics` and `aria per-LUN DAVG/KAVG`.

The site's Aria must collect, in the policy that applies to Host Systems: the storage device properties (path counts and
policy, on by default), the Storage Adapter instance metrics, and for DAVG/KAVG the Disk (per device) instance metrics,
which Aria's default policy keeps off. The account needs read on HostSystem resources.

## Accuracy
- Source timestamps on every sample. Rates from counter deltas between source timestamps.
- Duplicate pulls store once (same series + timestamp).
- Expected vs received object counts per cycle; re-fetch the missing IDs.

## Progress
Every job reports batches done/total, objects, bytes, calls, duration and lag (see metric names in CLAUDE.md).
The Sources page shows live progress bars from these.

## Game-day additions (2026-12-11, package D)

Read-only, inside calls SANset already makes; no new call. Each is a field a game-day root question needs
(docs/gamedays-review-2026-12-11.md, section 3).

| Source | Field | Where it rides | Series |
|---|---|---|---|
| Aria | host `cpu\|usage_average` | the host stats query (`POST resources/stats/query`), one key more per 100-host batch | `sanset_esx_cpu_usage_pct{vc,host}` (host page: CPU against its 7-day median; "limit vs contention") |
| vCenter direct | each virtual disk's `storageIOAllocation.limit` | `config.hardware.device`, already in the VM property list | `sanset_vm_disk_iops_limit{vc,vm,disk="scsi0:1"}`, only where a limit is set |
| vCenter direct | `config.cpuAllocation` (limit, reservation) | one property more on the same `WaitForUpdatesEx` filter (changes only) | `sanset_vm_cpu_limit_mhz`, `sanset_vm_cpu_reservation_mhz`, `sanset_vm_vcpus`, only for VMs with a limit or reservation |
| PowerFlex | Device `rebalanceReadBwc`, `rebalanceWriteBwc` | the per-disk `querySelectedStatistics` (Device) already asked for disk latency | `sanset_powerflex_sds_rebalance_bytes_per_second{system,pool,sds}` (summed per SDS and pool, only where it moves data) |

## Dell risk fields (2026-12-12, Dell round 2)

Read-only, inside calls SANset already makes; no new call (internal/sources/powerflex/risk.go,
internal/sources/unisphere/metro.go). They feed `pf-rebuild-unthrottled`, `pf-sds-maintenance` (docs/diagnosis.md)
and the risk checks `pflex_rebuild_*`, `pflex_pool_*`, `pflex_sds_*`, `pmax_metro_*` (docs/checks.md). Kept in the
topology (`pflex_pool_more`, `pflex_sds_mtype`, `pmax_metro`), no series.

| Source | Field | Where it rides |
|---|---|---|
| PowerFlex | StoragePool `rebuildEnabled`, `rebalanceEnabled`, `rebuildIoPriorityPolicy`, `rebalanceIoPriorityPolicy`, `capacityAlertHighThreshold`, `capacityAlertCriticalThreshold`, `capacityUsageState` | the hourly pool list (`GET /api/types/StoragePool/instances`); 5.x may leave them out (not known, no finding) |
| PowerFlex | StoragePool `netCapacityInUseInKb`, `netUnusedCapacityInKb` | two properties more in the hourly pool health `querySelectedStatistics` |
| PowerFlex | Sds `maintenanceType` | the hourly Sds list, next to `maintenanceState` |
| Unisphere | rdf_group `witness`, `witnessConfigured`, `witnessEffective`, `biasEffective`, `witnessProtectedPhysical`, `witnessProtectedVirtual`, `witnessDegraded` (names assumed; probe field check) | the hourly `GET .../replication/symmetrix/{id}/rdf_group/{n}` detail |
| PowerFlex | SDS `sdsState`, `mdmConnectionState` | the SDS list of the inventory | `sanset_powerflex_sds_state{system,sds,state}` = 1, sent every cycle (no-gap rule 1) |
| Harvest | `fc_lif_labels{state}` | Harvest's own poll (SANset's fc_lif template) | read live by the LIF, node and SVM pages and the diagnosis' target-port step |
| Harvest | per-disk `disk_busy`, `disk_user_read_latency`, `disk_user_write_latency` | Harvest's Disk template; the stock template has `export_data: false` (only the aggregate's Aggregator and Max numbers are exported). The aggregate page shows the per-disk table when the series exist and says so when not | no SANset call |

### Approved after review (2026-12-12)

Two reads left for review above were approved and are in:

| Source | What | Calls | Series |
|---|---|---|---|
| UCS (`ucs.server_ports`, default on; docs/ucs.md "Server ports, IOMs and VIC") | Hourly `etherSwitchIntFIo` (IOM fabric port to FI server port) and `etherServerIntFIo` (IOM host port to blade), plus `adaptorHostFcIf` on UCS Manager; every 5 min, only where the hourly read got counters, `etherErrStats`, `etherTxStats`, `adaptorVnicStats`, each `inFilter`-ed by dn to server ports, IOM ports and host-fc interfaces | UCS Manager +6 an hour and +3 per 5 min; UCS Central without statistics +7 an hour (`etherErrStats` asked at its 5 data managers once, the other two counter classes not at all) and +0 per 5 min; same session | `sanset_ucs_server_port_*`, `sanset_ucs_iom_port_*`, `sanset_ucs_vhba_*`, `sanset_ucs_server_stats_available` |
| Harvest RestPerf Disk (chart `harvest.perfObjects.Disk: sanset_disk.yaml`, `harvest.diskPerDisk`, default on; docs/vendor/harvest.md) | Harvest's Disk template trimmed to `disk_busy_percent => busy`, `user_read_latency`, `user_write_latency` with labels disk, partition, node, raid_group (aggr, plex, raid split from it), `export_data: true`; Aggregator and Max kept (aggr_disk_busy, aggr_disk_max_busy); Disk plugin (shelves, fans, power) dropped | no call added: the same `disk:constituent` rows call per 5 min the stock template makes; the Disk plugin's hourly shelf calls are gone | `disk_busy`, `disk_user_read_latency`, `disk_user_write_latency` per disk partition (3 each) |

UCS Central 2.0+ keeps no statistics: on Central the server ports and IOM host ports are read with their state only; the
counters need a `mode: manager` source per UCS Manager domain (docs/ucs.md).

Left for review (each needs a call SANset does not make today, or a schema change):

- ~~**vCenter `VmReconfiguredEvent`**~~ approved and built (2026-12-12): one read-only `EventManager.QueryEvents` per
  vCenter per cycle, filtered to `VmReconfiguredEvent`, `VmMigratedEvent`, `DrsVmMigratedEvent` and `VmRelocatedEvent`,
  from the last successful end (minus 2 minutes, de-duplicated by event key) to now; a history collector pages a window
  only when it holds 1,000 or more events. Change history kind `vcevent` ("Reconfigure VM by X: disk scsi0:1 IOPS limit
  unlimited → 150", "vMotion by DRS: host a → b"). Per-vCenter flag `vcenter.events` (default on). docs/vcenter.md
  "Events"; load in docs/source-load.md. The kuparashit export has no events.
- ~~**ESXi path runtime name to target**~~ built (2026-12-12): the vCenter source reads T from each path's key
  (`...MultipathInfo.Path-vmhba2:C0:T1:L5`) in the `multipathInfo` it already reads (no call, no property), writes it
  on each `fc_paths` pair (`"target": 1`) and the topology keeps it in `esx_its.target`. The log step, the multipathing
  step and the host's Path I/O table name the exact array port and zone. A kuparashit export with `fc_paths.target`
  is read too. docs/vcenter.md "ESXi target number".
- **PowerFlex SDS join time**: the REST API reports no join time; the "SDS added" row needs the topology change history to
  diff the SDS list (`pflex_sds`) between builds (internal/topology/changes.go).
