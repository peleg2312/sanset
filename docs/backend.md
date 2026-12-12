# How the backend processes data

A plain description of what happens to the data, from the sources to the screen.
Every statement points at the code it comes from, so it can be checked.

## 1. The pipeline in one picture

```
 kuparashit files   Aria   Unisphere x5   MDS x12   PowerFlex x20   UCS   OpenShift x4    ONTAP x18
 (vCenter exports)    |         |             |          |            |         |             |
        |             +---------+------+------+----------+------------+---------+        Harvest (own binary,
        |                              |                                                  RestPerf 5 min)
        |              sanset collector (2 pods, 1 leader via Kubernetes Lease)               |
        |              one job per source, staggered, 60% deadline, breaker                   |
        |                     |                         |                                    |
        |          inventories saved as JSON     samples (source timestamps)                 |
        |                     |                         |                                    |
        +------> topology job (every 30 s,        vmagent x2 -----> VictoriaMetrics x2 <-----+
                 rebuild only on change)                               ^
                        |                                              | PromQL (vmauth)
                  topology.db (SQLite)                                 |
                        | GET /topology.db (ETag = sha256)             |
                        v                                              |
              sanset api x3: local copy of topology.db + caches -------+
                        |                                              |
                    React UI                                  Grafana (reads VictoriaMetrics directly)
```

- Leader election: `internal/collector/collector.go` (`Run`, `lead`). Only the leader polls; a standby pod
  proxies `/topology.db` and on-demand calls to the leader (`leaderProxy`).
- Each source job runs on a 5-minute boundary plus an offset: Aria +30 s, Unisphere +60 s, PowerFlex +90 s,
  OpenShift +120 s, UCS +150 s, MDS switch n at n x 25 s (`offsets`, `offset` in `collector.go`).
- A cycle gets 60% of its interval as a deadline, never overlaps itself, and a breaker pauses a source after
  3 failed cycles (`internal/sched/runner.go`, `collector.go` `start`). Only a cycle that got nothing, or an
  auth refusal, counts. A partial cycle (one array or category failed, objects missing) is logged and does
  not count (`sched.Partial`, `breakerErr`). A vmagent write error never counts against the source: it is
  logged and counted in `sanset_sink_errors_total`.
- Samples are written with their own 30 s timeout, not the cycle deadline. Aria and Unisphere move their
  window (`lastEnd`, refill range) only after the write succeeds (`Result.Commit`); a failed write asks for
  the same window again.
- Lease: a standby expires the lease on its own clock, from when it last saw the Lease change (as client-go
  does), so clock skew cannot give two leaders. The leader steps down 2/3 of a lease after its last renew,
  each Lease call has at most min(2 s, time left) (`internal/sched/lease.go`).
- Lease length 30 s (step-down after 20 s without a renew): a k3s etcd stall of 10-15 s no longer ends the term
  (each new term restarts every source job and reads every inventory again). A leader that shuts down
  releases the lease, so a rolling upgrade hands over at the standby's next check (5 s).
- A cycle that panics (an answer a parser cannot take) fails that cycle only (`sched.Recover`): source problem
  `cycle_panic`, a failed pull, the breaker counts it. Before, the panic ended the process, and the standby,
  reading the same answer, ended the same way. A live read that panics fails that read only.
  A failed renew is retried every RenewEvery/4 (each call at most a quarter of the renew window), so one slow
  etcd write does not cost leadership. Error answers (403, 429, 5xx) are logged with the Kubernetes Status
  reason and do not count as "someone else holds it". On shutdown the leader hands the lease back after its
  jobs have ended (holder empty, 1 s), so the standby takes over at its next check.
- Vendor behaviour this relies on:
  - client-go leaderelection (pkg.go.dev/k8s.io/client-go/tools/leaderelection, v0.37.4): defaults
    LeaseDuration 15 s, RenewDeadline 10 s, RetryPeriod 2 s (the leader retries inside RenewDeadline);
    ReleaseOnCancel releases the lock when the run context ends; it "does not guarantee that only one
    client is acting as a leader" (no fencing), hence the SansetTwoCollectorLeaders alert.
  - k3s embedded etcd (docs.k3s.io/datastore/ha-embedded): quorum is (n/2)+1, so 3 servers tolerate one down;
    slow disks cause etcd performance problems, which show up as slow or 5xx Lease writes.
  - Kubernetes API: an update with a stale resourceVersion answers 409 Conflict (the lost race); API Priority
    and Fairness rejects with 429; etcd timeouts surface as 500/504 with a Status body.
  - net/http Server.Shutdown: ListenAndServe returns ErrServerClosed at once; the program must wait for
    Shutdown to return, which both modes now do.
- API replicas poll `/topology.db` every 30 s with `If-None-Match`, verify the sha256, and swap the file in.
  The collector sends `X-Sanset-Schema`; an API of another schema keeps its snapshot without downloading, and a
  checksum it could not open is not downloaded again. The build fsyncs the file and the dir; the checksum and
  the file are swapped together. Only inventories of configured sources are loaded (`Inputs.Only`).
  Each request pins the snapshot it reads; the old file is closed and deleted once nothing holds it and at
  least 2 minutes have passed (15 minutes at most) (`internal/api/snapshot.go`).

## 2. What each collector pulls, and how often

| Source | Inventory (slow) | Numbers (every 5 min) | Code |
|---|---|---|---|
| kuparashit | One JSON per vCenter: hosts (HBA WWPNs, NAAs seen), VMs (host, datastore, RDM NAAs), datastores (NAA). File hash decides "changed". | none | `internal/sources/kuparashit/kuparashit.go` |
| Aria | Resource id list and vCenter adapter instances, hourly (VM -> vCenter) | VM disk latency, IOPS, KB/s, OIO, CPU ready, per VM | `internal/sources/aria/collector.go` |
| Unisphere | Hourly: arrays, volumes (id, NAA, size, storage groups), FE ports (WWPN), storage group ids, SRP capacity | Performance categories per array (storage group, FE port, FE director, SRP...) | `internal/sources/unisphere/collector.go`, `inventory.go`, `srp.go` |
| MDS | Hourly in the same NX-API call: FLOGI database, active zoneset, version; SAN Analytics check | Port counters every cycle; IT-flow totals where Analytics is on | `internal/sources/mds/collector.go`, `analytics.go` |
| PowerFlex | Hourly: system, pools, volumes, SDCs, SDS/devices | Volume and pool statistics for known ids, batches of 2000 | `internal/sources/powerflex/collector.go` |
| UCS | Hourly: vHBAs (WWPN, FI side, profile), FC uplinks | counts only | `internal/sources/ucs/ucs.go` |
| OpenShift | Hourly: PVs, claims, pods, CSI handles | counts only | `internal/sources/ocp/ocp.go` |
| ONTAP | Not polled by SANset. Harvest writes its own series (`lun_*`, `volume_*`, `lun_labels`...). | | read in `internal/api/*` |

Inventories are saved as JSON files in the inventory dir only when their hash changes. The topology job
(`topologyJob` in `collector.go`) runs every 30 s, rebuilds only when an export or saved inventory changed,
and waits at least `topology_gap` (default 5 min) between builds.

No-gap rules, as coded:

- **Source timestamps.** Aria samples keep Aria's sample time; Unisphere keeps each row's `timestamp`
  (`toSamples` in `unisphere/collector.go`). MDS and PowerFlex counters are stamped with the cycle time; they are
  cumulative or windowed, so the next delta covers a miss.
- **Window from last success.** Aria asks from the newest stored sample minus one interval, capped at 24 h back,
  catching up 30 min per cycle (`aria/collector.go` `Cycle`). Unisphere picks a `time_range` of 1-24 h to cover
  the gap per array and category (`window`), measured on the source's clock (smallest delay of the last day),
  so a Unisphere minutes behind our clock is not a gap. An Aria clock ahead of ours is clamped to now.
  `sanset_source_newest_sample_age_seconds` is our clock minus the newest source sample (normal: the source's
  publishing lag, ~5-6 min for Aria; negative: the source clock is ahead).
- **Missing objects.** Aria re-fetches ids that came back empty, once. Unisphere and PowerFlex compare expected
  ids with received ones and export `sanset_pull_missing_objects`.
- **Re-emit.** `internal/metrics/lastvalue.go` keeps the newest sample of every series (keyed by a 64-bit hash).
  Every 5 min it resends: performance samples with their original timestamp (a no-op if already stored),
  state samples (inventory counts, capacity) at the current boundary, for 15 min (3 intervals) after their last
  real observation, so a dead source's state does not look current. Baselines, runway and topology counts are
  written rarely on purpose and keep their own longer time. A removed source's series are dropped at once; a new
  leadership term starts empty. Performance series older than 24 h are dropped.
- **Gap checker.** Every 5 min (offset 4 min), per source, it counts series of one metric per 5-min bucket over
  the last 24 h (`refill_max`) (`count(count_over_time(...))`; Aria counts VMs by `aria_id`, so a VM whose labels
  change, such as gaining `vc`, is not counted twice). Expected is the median of the 12 newest non-empty buckets
  (not the day's maximum: retired VMs would make every later bucket short). A bucket under 95% of it is a gap.
  Aria and Unisphere get a refill request; a bucket already asked once is only reported, also after a config
  reload (`GapMemory`, `internal/metrics/gaps.go`).

## 3. How things are joined

Identifiers are normalised first: NAA as `naa.<lower hex>`, WWPN as lower-case colon form
(`NormNAA`, `NormWWPN` in `kuparashit.go`). All joins below happen at build time in
`internal/topology/build.go`, except where marked "read time".

| Link | Key | Stored in |
|---|---|---|
| VM -> ESXi host | host name, same vCenter | `vms.host_id` |
| VM -> datastore | datastore name, same vCenter | `vms.datastore_id` |
| datastore -> device | datastore NAA | `datastores.naa` -> `luns` |
| VM -> RDM device | RDM NAA | `vm_rdms` |
| host -> devices it sees | NAA list of the host | `host_luns` |
| host -> HBA | WWPN | `hbas` |
| HBA -> switch port | WWPN in FLOGI | `fabric_logins`; first login per WWPN in `wwpn_hop` |
| HBA -> zone -> array port | WWPN in active zone members | `zones`, `zone_members` (read time: `zonedWith` in `read.go`) |
| array FE port | target WWPN | `pmax_ports` (array, FA port) |
| device -> PowerMax volume -> storage groups | NAA | `pmax_volumes.lun_id`, `pmax_vol_sgs` |
| SRP | per array, from metrics only (label `array`) | not in topology.db |
| NetApp LUN | serial = the 24 hex chars after `naa.600a0980` | read time: `NetAppSerial` (`read.go`) matched to Harvest `lun_labels{serial_hex}` |
| PowerFlex volume | `eui.<system id><volume id>` (both orders tried) | `pflex_volumes.lun_id`, `pflex_maps` (SDCs) |
| OpenShift PV, PowerMax CSI | handle `...-<12-digit array>-<5 hex dev>` -> NAA | `ocp_pvs.lun_id` (`Resolve`, `PowerMaxNAA` in `ocp.go`) |
| OpenShift PV, FC static | first WWID -> NAA | `ocp_pvs.lun_id` |
| OpenShift PV, PowerFlex CSI | handle `[system-]volume` | `ocp_pvs.pflex_volume` |
| OpenShift PV, Trident | `internalName` = ONTAP FlexVol name | `ocp_pvs.ontap_volume`; LUN/namespace found in Harvest at read time |
| UCS vHBA -> FI side | WWPN | `ucs_vhbas` |
| NetApp LUN -> device | `naa.600a0980` + hex of the LUN serial (Harvest `lun_labels{serial_hex}`) | `ontap_luns.lun_id` |
| NetApp FC LIF -> switch port, cluster, SVM | LIF WWPN (Harvest `fc_lif_labels{wwpn}`) in FLOGI and zones | `ontap_lifs` (schema 12); read time: `zonedWithAll`, `targetsFor` |

**Names repeat across systems.** Storage group names and device ids repeat across PowerMax arrays,
PowerFlex volume and pool names across systems, ONTAP SVM, volume, LUN, node and aggregate names across
clusters. So every storage key carries its system: `array/group`, `array` + device id, `system/volume`,
`cluster/svm/volume[/lun]`, `cluster/node`, `cluster/aggr`, `switch/port`, in topology.db, in every metric
read (selector and `by (...)`), in URLs (`/luns?group=array/SG`, `/luns?pfvolume=system/volume`) and in
tool arguments. Only NAA and WWPN are unique alone. A Trident PV knows only its FlexVol name:
`/api/ontapstats` takes `cluster/svm/flexvol` or a bare name, and a bare name Harvest has on more than one
cluster or SVM gets no numbers (`Ambiguous`). A PowerFlex PV handle without its system id links only when
the volume id is unique across systems.

**The path table.** `vm_paths` has one row per VM x device x host HBA, with `via` (datastore or rdm) and
`host_sees_lun`. It is filled while the VMs are inserted, at every build. After all sources are loaded the build
adds per-row counts (`addCounts`: `luns.vm_count`, `vms.path_count`, `vms.problem`...) and `vms.fabrics`
(`markFabrics`), runs the health checks (`runChecks`), records changes against the previous snapshot, and fills
the FTS5 `search` table. The fabric, zone, FI and array-port hops are NOT precomputed per path: the VM page adds
them at read time with a few small queries per HBA (`VMPath`, `addDevice`, `addFabric` in `read.go`).

**NetApp in the topology (schema 10).** SANset does not poll ONTAP. Every hour the collector reads Harvest's
`lun_labels`, `lun_size`, `volume_labels` and `volume_size` from VictoriaMetrics (`sources/ontap`) and saves
`ontap-harvest.json` in the inventory dir. An empty answer keeps the last file. The build fills `ontap_volumes`
and `ontap_luns`, so a NetApp device names its cluster, SVM, volume and LUN on the VM path and the LUN page,
like a PowerMax device names its array, group and device. `luns.sys` and `luns.vol` hold the NetApp cluster or
PowerFlex system and the volume; `luns.q` is the text the LUN list's `q` matches (NAA, array, device ids and
names, storage groups, datastores, volumes). `?array=` takes a PowerMax serial, NetApp cluster or PowerFlex system.
Schema 12 adds `ontap_lifs` from `fc_lif_labels`: a zoned LIF names its cluster, SVM and home port, and a NetApp
LUN's lanes (VM page and impact) keep only its own cluster's LIFs.

**Devices no ESXi host sees (schema 11).** Every ONTAP LUN with a serial and every PowerFlex volume has a `luns`
row, like a PowerMax device in no storage group: kind `no_host` when no ESXi host reports it. So
`/luns?array=<cluster or system>` lists all of them, search hits open their page, and the delete check says
"check first" for NetApp (SANset reads no ONTAP igroups). An unmapped PowerFlex volume is safe (no PowerFlex replication on site). A PV on such a PowerFlex volume
links to it. ONTAP volumes with no LUN row (NAS) show as one line under the cluster's LUN list
(`/api/ontap/volumes?cluster=&q=`).

**Search.** One FTS5 row per VM, host, datastore, LUN, PowerMax device id, storage group, array or cluster,
switch, switch port, PowerMax FA port, target WWPN, PowerFlex volume, NetApp SVM, volume and LUN, and PVC.
NAAs are also indexed without `naa.`/`eui.` and WWPNs without colons. `place` says where the object lives
(vCenter, array, cluster, fabric); hits show it, since names repeat. For the new kinds `ref` is the UI page.
Words inside a name ("prd-sql-001" -> "sql", "001"; not short numbers) are indexed too, and PowerMax arrays by their
short serial ("0020", "020"). Typed IDs in other tools' forms are matched as well: WWNs with dashes, dots or `0x`,
and Linux multipath WWIDs ("3" + NAA). A name typed whole comes first, before longer names that start with it.
The query is cut to 8 distinct terms and 256 bytes (FTS syntax in it is quoted, never run). The answer says `More`
when there are more hits than asked; a datastore hit carries `Page`, its LUN's page.

**When a key is missing**, the row is still written and an `issues` row says why:

| Case | What happens |
|---|---|
| VM host not in export | `vm_unknown_host`; VM has no paths |
| Host does not see the VM's device | `path_host_blind`; path rows kept with `host_sees_lun = 0` |
| RDM that no host sees (stale RDM) | `rdm_no_hosts` |
| Device only seen by hosts (orphan) | `luns.kind = unused` (reclaim candidate). The UI says "Unused" only with no I/O: with IOPS seen it reads "No VMware or OpenShift user, but I/O seen" (`web/src/lunuse.ts`) |
| Both datastore and RDM | `lun_conflict` |
| HBA not in any FLOGI (logged out) | `hba_not_logged_in`; path has no switch hop |
| HBA in no active zone | `hba_not_zoned` (only if that fabric's zones were read) |
| Zone member is a device-alias or FCID | `zone_member_unresolved` |
| VM reaches one fabric only | `single_fabric` (only if both fabrics polled) |
| PowerFlex volume with no SDC | `powerflex_volume_unmapped` |
| Released/Available PV still holding a device | `pv_unbound` |
| NAA not known to Unisphere | device row has no array/storage group; platform guessed from NAA prefix |

## 4. Metrics

Series names (labels in brackets), from the collectors:

- Aria: `sanset_vm_{read,write}_latency_ms`, `..._peak_ms`, `sanset_vm_{read,write}_iops`, `..._kbps`,
  `sanset_vm_outstanding_io`, `sanset_vm_cpu_ready_pct`, `sanset_vm_cpu_usage_pct` [`vm`, `vc`, `aria_id`, `instance`]. `vm` is the VM name and
  `vc` the kuparashit vCenter name: VM names repeat across vCenters. The collector reads each VM's `VMEntityVCID`
  and maps it through Aria's vCenter adapter instances (`VCURL` host, full or first DNS label, or adapter name,
  case-insensitive; `aria.vcenters` overrides) to the topology's vCenter names; unmapped VMs get `vc=""` and one
  warning per hour. The API keys every VM number by `vc/name` (`internal/api/vmkey.go`): queries group by
  `(vc, vm)`; a series without `vc` counts only when its name belongs to one VM in the topology.
- Unisphere: `sanset_powermax_<category>_<metric>`, e.g. `sanset_powermax_storage_group_write_response_time`,
  `..._host_ios`, `sanset_powermax_fe_port_percent_busy`, `sanset_powermax_srp_response_time` [`instance`, `array`, `id`]. The call asks for every metric
  (`metric_type=All`); only the fields in `CategoryKeep` (`internal/sources/unisphere/collector.go`) become
  series. Add a field there before a page or panel reads it.
- MDS: `sanset_mds_port_*` counters (`_rx_bytes_total`, `_txwait_total`, `_crc_errors_total`...),
  `sanset_mds_port_up`, `sanset_mds_port_utilization_ratio` [`instance`=switch, `fabric`, `port`];
  `sanset_mds_flow_*_total` per IT flow.
- PowerFlex: `sanset_powerflex_volume_{read,write}_{iops,bytes_per_second,latency_ms}` [`system`, `pool`,
  `volume`, `volume_id`], pool capacity/rebuild, SDS disk latency.
- Own: `sanset_pull_*`, `sanset_topology_objects`, `sanset_gap_coverage_ratio`, and two precomputed series written
  by the collector's insights job: `sanset_baseline_write_latency_ms` (4-week median, every 6 h) and the capacity
  runway (every 15 min) (`insightsJob` in `collector.go`, `BaselineSamples` in `internal/api/insights.go`). VM
  baselines have `kind="vm"` (write) or `kind="vm_read"` (read), `system` = vCenter and `id` = `vc/name`.
  The API reads them all in one query, cached 10 minutes (`stored` in `insights.go`): Home, the slow-VM list
  (`/api/estate/slow`), VM hops and Insights read no 28-day window while they are there. ONTAP LUNs get
  their volume's normal. Until the first run, normals are computed live.

How the API reads them (`internal/metrics/query.go`, `internal/api/estate.go`):

- Only one call exists: `query_range` over GET, 20 s HTTP timeout. An "instant" query is a range query with
  start = end (`instant` in `estate.go`).
- "Now" = `avg_over_time(...[15m])`. "Normal" = `quantile_over_time(0.5, ...[28d])` (7d on the neighbours page).
  A normal needs 3 days of history (`BaselineMinAge`, `norm28` in `insights.go`): the median is kept only for
  series with samples 3 days ago. Before that the object has no normal; the UI says "normal not known yet" and
  the slow rule uses the limit alone. The stored baseline reruns hourly while over a tenth of objects are that young.
  "Peak" = `max_over_time(...[24h])`.
- Range charts: VM latency (`server.go` `latency`), list sparklines (24 h at 30 min step), heatmap, capacity,
  flow trends.
- Per-device latency and per-LUN flow rows are not stored: they are read live from Unisphere or the switch
  through the collector (`/ondemand/...`, 30 s cache, coalesced, `internal/collector/ondemand.go`).

## 5. How "problems" are computed

Thresholds come from `api.thresholds` (Settings screen), defaults in `internal/config/settings.go`:
slow = write latency now >= 5 ms AND (no normal yet OR >= 2 x its 4-week median) (`slowRule`: Home, Insights, Health, lists); port 70/90 %; TxWait 1/10 %;
FE port 50/70 %; director 60/80 %; queue 50/80 %; host I/O limit 5/25 %; IOPS jump 1.8 x
(`internal/api/limits.go`, `isSlow` in `diagnose.go`).

| Feature | Inputs | Rule | Cost | Cache |
|---|---|---|---|---|
| Why is it slow (`diagnose.go`, `diagnose_platforms.go`) | VM path from topology.db; Aria, MDS, Unisphere, PowerFlex, Harvest metrics; flow set | Each hop gets now/normal/peak checks. Verdict order: host I/O limit, then (if a storage group is slow) FE director, FE port, pool, the group itself; then PowerFlex/ONTAP; then fabric (credit loss, slow drain, utilisation, CRC); else host/guest (host-wide, queue, CPU ready). | About 25-45 instant queries, 8 at a time, several over 28 days; one also covers every storage group of the VM's arrays | 1 min fresh, 10 min stale-while-revalidate, key = snapshot + VM, 20 s deadline |
| VM hops (`estate.go` `loadHops`) | same, lighter | now vs normal per hop | ~10-20 queries, 4 at a time | 1 min / 10 min, key = VM |
| Estate / home (`estate.go` `loadEstate`) | all storage groups, all VMs | slow groups; slow VMs (top 500 by latency, then their 28 d normal); cause = the VM's slowest slow group, else its host | 4 estate-wide queries; group normals from the stored baseline (live 28 d median only before it exists) | 1 min / 10 min, one key |
| Noisy neighbours (`neighbours.go`) | all SG, FE, SRP, PowerFlex series; stored baselines; SG -> FE ports from zoning (`topology/neighbours.go`) | greedy: IOPS >= 1.8 x 7-day median and +1,000; victim: slow and not greedy; resource stressed at warn % busy, SRP 2 x normal and > 3 ms, or PowerFlex rebuild | ~13-15 estate-wide queries, 7 d medians | 1 min / 10 min, one key, 40 s |
| Fabric health (`api/fabric.go`) | all switch ports from topology.db, 4 port queries | down > CRC > slow drain (TxWait >= 1 % of the hour) > busy (>= 70/90 %, fixed in code) > logged in but not zoned | 4 estate-wide queries + 3 SQLite reads | 1 min / 10 min, key = snapshot |
| Heatmap (`heatmap.go`) | per platform: latency, IOPS, 28 d median | cells = worst latency per 30 min / 4 h / 1 d; sort by latency or ratio to median (last 2 cells x10 when >= 2 x) | 3 range queries per platform | 1 min / 10 min per range+platform; paging and sorting done in memory |
| Insights / off normal (`insights.go`) | stored baseline, or live 28 d median until it exists | the slow rule (same as Home's slow groups); plus pools filling within N days | few queries when baselines exist | 1 min / 10 min |
| Capacity (`capacity.go`) | daily max used/total per pool | straight-line fit, needs 7 days | 1 range query per platform and metric | 1 min / 10 min per window |
| Checks (`topology/checks.go`) | topology.db | 16 SQL rules (one fabric, single HBA, not zoned, one target, fan-in, partial datastore, FI mismatch...), first-seen carried from the last build | run once per build | stored in `check_findings`; ignore rules applied per request |
| Impact (`topology/impact.go` `ImpactMany`) | `vm_paths` + `wwpn_hop` + zones + `pmax_ports` (+ `ucs_vhbas`) | a lane is cut by its HBA side or by all its zoned array ports; per VM and device: every lane cut = loses access; some = loses redundancy | fabric tables whole, then `vm_paths` of touched hosts | per snapshot, max 32 answers, 1 min deadline |
| PowerFlex impact (`topology/impact_pflex.go`) | `pflex_sds`, `pflex_pools`, `pflex_sds_pools`, `pflex_volumes`, `pflex_maps`, `ocp_pvs` | one SDS down per protection domain: survivable, check first (with reasons) or lose access; gateway: management only | small tables, then `vm_paths` by LUN | as above |
| Flows (`flows.go`) | MDS flow totals | ECT = rate(time)/rate(I/Os) over 10 min; normal = 7 d ending 1 h ago | few estate-wide queries, max 100,000 flows | 1 min / 10 min, key = snapshot |

`cache` in `internal/api/cache.go`: identical requests share one load; an answer is fresh for 1 min, then
served up to 10 min old while one background load refreshes it; errors are not cached.
`snapCache`: answers from topology.db only, kept until the next snapshot, at most 32 per cache.

## 6. Request time vs precomputed

| Endpoint | Reads | Precomputed part | Cache |
|---|---|---|---|
| `/api/search` | FTS5 `search` | table built at build | none (limit <= 100) |
| `/api/vms`, `/api/hosts`, `/api/luns` | indexed columns, page <= 500 | counts and sort columns (`addCounts`) | none; metric sorts: sorted key list cached 1 min / 10 min |
| `/api/vms/{vc}/{name}` | `vm_paths` + per-HBA hop queries | `vm_paths` | none |
| `/api/vms/.../latency` | 11 range queries (averages, Aria peaks, throughput) + 2 for the normal | - | none |
| `/api/vms/.../arrayview` | 2-3 range queries per device, at most 6 devices (only when the chart's array overlay is on) | `vm_paths`, fabric logins | none |
| `/api/vms/.../hops`, `/diagnosis` | see section 5 | path | 1 min / 10 min |
| `/api/luns/{naa}/health` | SG and up to 200 VMs, 28 d medians | path | 1 min / 10 min, key = snapshot + NAA |
| `/api/estate` | estate-wide queries | - | 1 min / 10 min |
| `/api/neighbours`, `/api/insights` | estate-wide queries | 6-hourly baselines | 1 min / 10 min |
| `/api/heatmap` | range queries per platform | - | 1 min / 10 min |
| `/api/fabric/health` | all ports + 4 queries | port and zone tables | 1 min / 10 min |
| `/api/flows` | flow queries | - | 1 min / 10 min |
| `/api/impact`, plan | `vm_paths` scan | `vm_paths`, `wwpn_hop` | per snapshot (32) |
| `/api/checks` | all `check_findings` rows | rules run at build | none |
| `/api/summary`, `/api/clusters`, `/api/groups`, `/api/fabric` | SQLite aggregates | - | per snapshot |
| `/ondemand/...` (collector) | live Unisphere / switch | - | 30 s, coalesced |

Warm (`warm.go`): each API replica asks, itself, the first request of every page exactly as the UI writes it
(`warmPhases`: the layout's summary, estate, sources, problems and freshness; Home; the VM, host, LUN and OpenShift
lists sorted by latency, first 100 rows; fabric health, flows, congestion, optics, switch health, neighbours,
replication; capacity 30 and 90 days; reclaim, idle and NetApp sizing; heatmap 24 h, 7 d and 30 d; health scores,
checks, history, apps, report) after every topology swap and every 5 minutes at +90 s, `api.warm_parallel` (3)
at a time, so no page's first view waits on SQLite or VictoriaMetrics. The pass refreshes rather than reads: an
answer past its fresh minute is served stale and reloaded in the background (cache[T]), and the pass waits for
the reloads its requests start (`refreshes` in `cache.go`) before taking the next path, so at most 3 loads
run at once and when the pass ends every answer is new. A user therefore sees numbers at most one pass (about
5 minutes) old. Paths run in three phases (direct answers, then estate, then problems, health scores, apps and
report, which are built from the first two), so composite answers are rebuilt from this pass's numbers. Each pass
logs `warm pass` with its duration and slowest path.

Measured on the full-scale demo estate (one replica, fake metrics server, Dec 8 2026): a full pass of 38 paths
takes 2.7-3.0 s from cold (4.7 s one at a time) and 1.5 s when refreshing. Each page's first request right after
the pass: 0.5-8 ms (before: up to 0.8 s, e.g. flows 820 ms, apps 210 ms, OpenShift PVs 190 ms, LUN list 110 ms).
Home, estate and the report read stored normals, not a live 28-day median over every group.

Speed check over every route (Dec 11 2026, docs/testing.md): every GET route, real targets, warm answer under
300 ms on the full-size demo estate. What it found and what changed:
- `/api/fingerprints` (the collector's report, 3-4 s to fetch and decode at full scale) and `/api/rollouts` (every
  page's rollout banner: versions, changes, fault events) were not in the warm pass, so the first person after a
  swap or a quiet spell waited. Both are warm paths now.
- The estate workbook read 30 days of hourly series per platform on every click (4-5 s of its 6.8 s). The
  performance profile is kept per hour (its window ends at the last whole hour), and the VM numbers and the
  profile load in the background from the first byte while the topology sheets stream: 1.9 s, 5.2 s the first
  in an hour.
- The port's load (`/api/fabric/port-load`) computed the port's and the FI's impact (`vm_paths` scan) on every
  ask; it now shares `/api/impact`'s per-snapshot cache.
- The game day replay ran its 12 diagnoses one after another (1.25 s); 4 at a time now, and the answer is kept a
  minute per snapshot, VM and window.

## 7. A bad day, measured (Dec 7 2026)

`sansim -day bad` at full scale (docs/simulation.md): 6,325 slow VMs, busy directors, slow-drain ports,
flapping HBAs, PowerFlex rebuilds, slow NetApp aggregates, Aria and Unisphere outages. Real collector,
real VictoriaMetrics with 28 days of history (848k series now, ~2 billion samples), one API replica.
Everything (VictoriaMetrics, simulator, collector, API, load generator) shared one 4-vCPU sandbox, so these
are worst-case numbers; on site each API replica has its own node. `sansim load`, think time 0.3 s.

| 200 people at once | main before | this change |
| --- | --: | --: |
| Requests per second served | 902 | 1,067 |
| VM page (`/api/vms/{vc}/{name}`) p95 | 916 ms | 516 ms |
| VM latency chart p95 | 1,605 ms | 820 ms |
| VM hops p95 | 1,550 ms | 949 ms |
| VM diagnosis p95 | 927 ms | 480 ms |
| Device page p95 | 774 ms | 448 ms |
| Host page p95 | 728 ms | 420 ms |
| LUN list p95 | 695 ms | 358 ms |
| Device page while its Unisphere is down | 30 s hang per device | fails in under 1 s with "not answering" |
| Slow VMs counted on Home | 500 (capped) | 6,325 (all) |

At 50 people (about 120 requests/s) every endpoint was under 0.2 s at p95 before and after; the slowest
first loads after a restart are the 1-hour and 7-day heatmaps and neighbours (about 1.5 s, then cached).

Limits that hold on a bad day: list pages max 500 rows; fabric health sends the worst 200 problem ports
(max 1,000) with totals; Home sends the 300 biggest causes and 2,000 slow groups with totals; SAN flow LUNs
max 2,000; every cache has an entry bound (64, or 5,000 for per-VM and per-device answers, 16 for impact);
metric queries carry a deadline (30 s interactive, 3 min for the 28-day baselines) and pass it to
VictoriaMetrics as `timeout`; queries go as POST so 500-name filters never hit URL limits; on-demand reads
to a source stop after 15 s and fail fast for 30 s once the source is down.
