# PowerFlex collector

One source per system (`type: powerflex`, the gateway URL). Login tries the
4.x endpoint (`POST /rest/auth/login`, bearer token) and falls back to the 3.x
gateway (`GET /api/login`, token as basic-auth password). A 401 triggers one
re-login. Once 3.x worked it is tried first; when it is then refused (the system was
upgraded to 4.x, which has no `/api/login`) the 4.x login is tried again, no restart needed. GET only, plus POST to login and `/api/instances/querySelectedStatistics`.

- Hourly: `System`, `StoragePool`, `Volume` (with `mappedSdcInfo`) and `Sdc`
  instances (4 calls), saved to `collector.inventory_dir/powerflex-<name>.json`.
- Every 5 minutes: one statistics call for all known volume ids (batches of
  2,000) and pools. Volumes that do not answer are asked for once more.
- Metrics: `sanset_powerflex_volume_{read,write}_{iops,bytes_per_second,latency_ms}`
  (labels instance, system, pool, volume, volume_id) and
  `sanset_powerflex_pool_{capacity,used,allocatable}_bytes`.
- QoS, from the same hourly volume list (no extra call): each `mappedSdcInfo` item's `limitIops` and `limitBwInMbps`
  (else `bandwidthLimitInKbps`/1024; 0 = none) give `sanset_powerflex_volume_sdc_limit_{iops,mbs}` (volume labels plus
  `sdc` = SDC name, else id) and `sanset_powerflex_sdc_limits{system}` = their count, every cycle. Field names unverified
  on site (5.x: same list, read when present). Sim: 1 volume in 12 plus volume 2 of each system; bad day: `pf02-vol0002` at ~97%.
  Pool names are unique per protection domain only: a name used in two domains of one
  system is labelled (and shown everywhere) as `PD/pool`, e.g. `PD2/SP1`; other pools keep their name.
- Pool capacity is usable, not raw. `maxCapacityInKb` and `capacityInUseInKb`
  count both mirror copies; they are kept as `sanset_powerflex_pool_raw_{capacity,used}_bytes`.
  Usable used = `netCapacityInUseInKb`, usable total = that + `netUnusedCapacityInKb`.
  A gateway without the net fields gets raw / 2.
  The gateway gives rates over a short window and keeps no history, so samples
  carry the collection time and a missed cycle cannot be refilled.
- Topology: `pflex_volumes`, `pflex_maps`. A volume is linked to the device
  ESXi reports as `eui.` + system id + volume id, 16 hex digits each, lower case
  (e.g. `eui.8c40194f563e090f2902b2d600000011` for volume `2902b2d600000011`; Dell KB
  000264404 matches the last 16 digits to the volume id). The reverse order is tried too, and when
  neither matches, the last 16 digits alone (only when one volume over all systems has that id and one
  host device ends in it). The SDC's own size-0 device on each ESXi host (`eui.` + system id + SDC id)
  is dropped from the host LUN lists: it is no volume. The LUN
  page shows the volume and its SDCs; the delete check says "in use" when a
  non-ESXi SDC maps it (SDC `osType` not starting with "esx": PowerFlex says `Esx`). Issue `powerflex_volume_unmapped` marks reclaim candidates.
  A volume mapped to no SDC that ESXi still uses (datastore, RDM, or hosts see it) is
  `powerflex_unmapped_in_use` instead: a risk on Reclaim and a setup check, never free space. An unmapped volume
  nothing uses is safe: the site does not use PowerFlex replication. Snapshots are restore points: check first.
- Hourly, best effort: one statistics call for `VTree` `netCapacityInUseInKb` gives the space a volume holds
  (only for a volume alone in its VTree). A refused call leaves it unknown.
- Paths: the ESXi SDC reaches PowerFlex over IP. The builder stores one
  `vm_paths` row per VM and device with WWPN "", never one per FC HBA, so
  switch, FI and fabric impact and the single-fabric check leave it out.

## Deleted volumes

OpenShift deletes PVCs all day and csi-vxflexos deletes their volumes within
seconds. The volume list is read hourly, the statistics every 5 minutes, so a
statistics call can name a volume that no longer exists. The gateway then
refuses the whole call (`HTTP 500 Could not find the volume` on 3.x/4.x, the
body is matched, not the code) or leaves the volume out; 5.x /dtapi refuses
with 400/404 "not found". Either way SANset:

- does not retry a "could not find" 500 (it will not come back) and does not
  switch to per-type queries for it (that is for gateways without the bulk path);
- reads the volume list again (1 GET), drops the deleted volumes from the
  inventory, saves it and rebuilds the topology now, not in up to an hour;
- asks again only for the volumes still there (and the pools, when the refused
  call carried them). The source stays OK; `sanset_source_objects_deleted_total`
  counts the dropped volumes.

A volume that exists but reports no numbers stays "missing" (no-gap rule 4);
the list is re-read for it at most once per 15 minutes. The hourly inventory
does the same when a volume is deleted between its list and space queries.
OpenShift PVs whose volume is gone simply have no PowerFlex link (a Released
PV with Retain keeps its stale handle and shows unlinked).
Test: `sansim -fault pflex-delete`.

## Impact: SDS or gateway down

- Hourly, best effort: `Sds` (protection domain, fault set, state), `Device` (`maxCapacityInKb`),
  `ProtectionDomain` and one pool statistics call (degraded, failed, rebuild traffic, raw size).
  Kept in `pflex_pds`, `pflex_pools`, `pflex_sds`, `pflex_sds_pools` (schema 12; pool `scheme` for 5.x since schema 15).
- Data is mirrored on 2 SDSs of one protection domain (2 fault sets when used).
  One SDS down is **survivable**: one copy stays, a rebuild starts and slows I/O. Never "safe".
- **Check first**, with the reason, when: the domain is not Active; it has fewer than 3 SDSs
  (or fault sets); a pool is degraded or rebuilding; pool health was not read; or spare
  (raw x spare %) is below what the SDS holds, or a size is not reported.
- **Lose access** when 2 SDSs (fault sets) of one domain are down at once, counting an SDS
  the inventory saw not Normal or disconnected.
- Gateway or MDM (`pfgateway`): **management only**. SDC I/O does not pass the gateway.
  SANset loses PowerFlex inventory and metrics until it is back.
- The answer lists volumes, SDC hosts, ESXi hosts, VMs and OpenShift PVs. Health is
  as of the hourly read: confirm in PowerFlex Manager first.
- **Check a change** takes the same kinds per step ("take pflex-01/sds-03 down").
  Two SDSs of one domain in one step, or in steps run in one window: lose access.
  Steps one after another on one domain: wait for the rebuild to finish between them (docs/ai.md section 3).

## PowerFlex 5.x (Gen2)

PowerFlex 5.x moved to erasure-coded pools ("EC", protection schemes such as `TwoPlusTwo`,
`EightPlusTwo`) and a new metrics API. SANset reads 5.x systems next to 3.6 and 4.6 ones;
nothing to configure. Sources: Dell's own clients (PyPowerFlex 2.x `objects/gen2`, goscaleio
`GetMetrics`, csi-powerflex `PowerFlexGen2`, the Ansible `storagepool_v2` sample answer).

- **Which generation**: per system, from `/api/types/System/instances`: `genType` "EC", or a 5.x
  `mdmCluster.master.versionInfo` / `systemVersionName`. Not from `/api/version`: a 4.5
  system behind a 5.x PowerFlex Manager reports API 5.x and is still Gen1 (PyPowerFlex does the same).
- **Login**: same as 4.x (`POST /rest/auth/login`, bearer token). The read-only account is the same.
- **Inventory** (hourly): `System`, `StoragePool` (adds `deviceGroupId`, `protectionScheme`,
  `spHealthState`, `rawSizeGB`), `Volume` (`mappedSdcInfo`, now also NVMe/TCP hosts with
  `hostType` "NVMeHost"), `Sdc` (SDCs and NVMe hosts, with `nqn`), `Node` (storage nodes, in
  place of `Sds`), `Device` (`nodeId`, `deviceGroupId`), `ProtectionDomain`. 7 GETs, plus one
  metrics call for pool capacity and one per 2,000 volumes for `logical_used` (Reclaim's allocated space;
  per volume, so no VTree rule).
- **Numbers** (every 5 minutes): `POST /dtapi/rest/v1/metrics/query`, one per resource type
  and batch: `{"resource_type": "volume", "ids": [...], "metrics": [...]}`. The answer is
  `{"timestamps": ["2025-08-25T05:24:06Z"], "resources": [{"id", "metrics": [{"name", "values"}]}]}`;
  values are numbers or numeric strings. Per cycle on a 300-volume system: volume, pool,
  pool activity and storage node = 4 calls, plus one GET of the pool list for `spHealthState` (Gen1: 2).
  - volume: `host_{read,write}_{iops,bandwidth}`, `avg_host_{read,write}_latency`
  - storage_pool: `physical_{total,used,free}`, `raw_used`, `logical_used`
  - storage_pool, own call: `host_{read,write}_iops`, `rebuild_bandwidth`, `rebalance_bandwidth`.
    These names are a guess (Dell publishes no list). A 400 stops asking them; pool state still works.
  - storage_node: `avg_device_{read,write}_latency` (per node, not per disk: each disk gets its node's value)
- The answers are turned into the Gen1 shape, so the metric names, the Capacity page, the
  diagnosis and the impact page are the same for both generations:
  usable used = `physical_used`, usable total = used + `physical_free`, allocatable = `physical_free`,
  raw used = `raw_used`. A node shows where an SDS would (`sds` label).
- **Sample time** is the answer's timestamp (no-gap rule 2), unless it is more than 15 minutes
  old or in the future. Like Gen1, a missed cycle cannot be refilled.
- **Pool health**: `spHealthState`. Anything but "Protected" counts the pool's `logical_used`
  as not fully protected (so the impact page says "check first"); a state with "rebuild" in it
  counts as a rebuild running. Read every 5 minutes too (one GET of the pool list), so
  `sanset_powerflex_pool_degraded_bytes` (VM diagnosis, degraded alert) exists on 5.x as on 4.x.
- **Node down impact**: counted like the 2-copy mirror (one node down survivable, two of one
  domain lose access). For erasure coding this is on the safe side.
- **Units** SANset assumes: bandwidth KB/s (Dell's CSI exports `host_*_bandwidth` as kbps),
  latency microseconds, capacity bytes. The probe checks the capacity unit against the pool's
  `physicalSizeGB` and prints a latency sample to compare with PowerFlex Manager.
- `querySelectedStatistics` and `VTree` are never asked on 5.x (they refuse EC objects).

**Upgrading the site to 5.x** (no 5.x system yet as of 2026-12-08; this support is ready ahead of the upgrade):
- Nothing to change in SANset. Each system is read by its own version, so a mix of 3.6, 4.6 and 5.x
  works during the upgrade, one system at a time.
- A system upgraded while SANset runs: the next 5-minute cycle sees the old statistics call refused
  ("GenType EC") and reads the inventory again, so that system misses about one cycle of numbers, not an hour.
  While the gateway or MDM restarts, the last good inventory stays (as for any outage).
- After the first system is on 5.x, run `sanset probe -source <that system>` and read the `5.x ...` checks
  (metric names, units, pool activity names, NVMe/TCP hosts). Put the result in docs/probe-results.md.
  These checks cannot run before: no 5.x system answers them.

Simulator: `sansim -pflex-gen2 some` makes one PowerFlex system in three answer like 5.x
(pflex-03, -06, ...; pflex-03 and pflex-15 rebuild on a bad day), `-pflex-gen2 all` every one.

## Volume limits per host

A PowerFlex volume mapping can cap one SDC: `mappedSdcInfo[].limitIops` and
`limitBwInMbps` (MB/s) on the hourly `Volume` answer the collector already
reads. No new call. They are kept per volume per SDC (`Volume.Limits` in the
saved inventory; `pflex_maps.limit_iops` / `limit_mbps` in topology, schema 26).
0 = unlimited. A field that is absent, null or not a number (some versions;
5.x Gen2 has not been seen sending it) is **not known**: never shown as
"unlimited" and never flagged.

- **VM page, Disks tab**: under each PowerFlex disk's pool, "limit 5,000 IOPS /
  200 MB/s on this host · peak 4,620 IOPS, 72 MB/s" for the VM's host's SDC
  (`GET /api/vms/{vc}/{name}/pflexlimits`). "no I/O limit on this host" when both
  are 0; nothing when not known.
- **Near limit** when the volume's last-hour peak (read + write, 5-minute
  samples of `sanset_powerflex_volume_*`, added per timestamp) reaches 90% of
  the IOPS or MB/s limit, **only when the volume is mapped to this one SDC**.
  Per-SDC volume numbers are not stored, so for a volume shared by several
  hosts the peak is the total of all of them: shown as "(volume total)", never
  flagged (it would be a false alarm for this host).
- **PowerFlex volume page**: the "Mapped to (SDCs)" table has an "I/O limit on
  this SDC" column (warn tone when near limit, same rule).
- Demo: `app-pf-volume`'s host is capped at its usual IOPS (near
  limit); `app-pf-disk`'s has room. Sim: 3.x/4.x mappings send limits on some
  SDCs (5,000 IOPS / 200 MB/s), 0 on others, none on the rest; 5.x sends none.

## Odd answers (one bad value never fails a system)

Gateways send numbers as numbers, numeric strings ("104857600", "1,024") or floats, and null, "" or "N/A" where a
value is not known. SANset reads all of them (`lenient.go`): every inventory list (pools, volumes, SDCs, SDSs, disks,
protection domains) is decoded item by item, so one object that does not decode is left out, not the whole system.
A volume whose size is not a number keeps its last known size. Statistics values that are null or not numbers are
no sample (before, null read as 0: a pool with 0 capacity, a volume with 0 latency). A BWC window with
`numSeconds` 0 gives no rate (no NaN). 5.x `/dtapi`: a null newest value falls back to the newest number, and
timestamps may be RFC 3339 (zone or not) or epoch seconds or milliseconds.

What was left out is logged (`powerflex: 1 volumes SANset cannot read ...`), counted in
`sanset_pull_unreadable_objects{source="powerflex",instance}`, and printed by `sanset probe` as WARN
`unreadable data` lines. Simulator: `-fault pflex-odd-types`, `pflex-bad-item`, `pflex-gen2-nulls`.
- An expired session answered with 403 or with PowerFlex Manager's HTML login page (200), not 401, logs in again and repeats the call once; a 3.x gateway answering the 4.x login path with an HTML page gets the 3.x login (`pflex-token-expiry`).
- A volume with no name is named by its id; SDCs of one system sharing a name are listed as "name (sdc id)" so no mapping is dropped (`pflex-unnamed-volumes`, `pflex-dup-sdc-names`).
- The volume list re-read after a delete keeps the last known size of a volume whose size is "N/A", as the hourly read does.

## Assumptions to check on site (`sanset probe -source pflex-dc1`)

`sanset probe` checks each of these keys in its field check table (found / empty / MISSING). See docs/site-day.md.
The probe also asks pool `netCapacityInUseInKb` / `netUnusedCapacityInKb` and VTree net capacity (up to 50 VTrees), for reclaim.

| Assumption | Check |
| --- | --- |
| ESXi device id is `eui.<system id><volume id>` (or the reverse, or at least ends in the volume id) | `sanset topology ... -inventory DIR` prints how many volumes matched a host device; on one host `esxcli storage core device list` and compare with the volume id in PowerFlex Manager |
| The SDC control device is `eui.<system id><SDC id>` (size 0) | LUN list filtered on a PowerFlex system shows no "seen by 1 host" device per ESXi host |
| `userDataSdc*Latency` weight is summed latency in microseconds | compare `sanset_powerflex_volume_read_latency_ms` with the PowerFlex GUI |
| One system per gateway | probe fails with a clear message otherwise |
| `Sds` has `protectionDomainId`, `faultSetId`, `sdsState`; `Device` has `maxCapacityInKb`; pool has `sparePercentage` | the SDS-down impact says "check first: not reported" otherwise |
| `VTree` statistic `netCapacityInUseInKb` exists | Reclaim shows allocated space for PowerFlex volumes; else "–" |
| Pools use the 2-copy mesh mirror, and the gateway returns `netCapacityInUseInKb` and `netUnusedCapacityInKb` (3.6 and 4.6) | compare the Capacity page with the PowerFlex GUI's usable capacity; without the net fields SANset halves raw |
| 5.x: metric names (volume, pool, node) | probe `5.x volume metrics`, `5.x node disk latency`; field check rows `5.x metric ...` |
| 5.x: capacity in bytes | probe `5.x capacity unit` (physical_total against the pool's physicalSizeGB) |
| 5.x: latency in microseconds, bandwidth in KB/s | probe `5.x latency sample`: compare with PowerFlex Manager |
| 5.x: pool activity names (`host_*_iops`, `rebuild_bandwidth`, `rebalance_bandwidth`) | probe `5.x pool activity` |
| 5.x: ESXi names NVMe/TCP namespaces `eui.<system id><volume id>` like SDC volumes | probe `5.x NVMe hosts`, then `esxcli storage core device list` on one host |

## MDM cluster, SDS maintenance, disk errors (2026-12)

Extra fields on existing reads, no new call (docs/powermax-alerts.md):
`mdmCluster.clusterState/clusterMode/goodNodesNum/goodReplicasNum` on the System read,
`maintenanceState` and the software version on the SDS list, `errorState` on the device list.
An SDS in maintenance counts as already down in **Impact**; a degraded MDM cluster makes the answer
**check first**. Setup checks: `pflex_pd_no_fault_sets`, `pflex_spare_below_sds`, `pflex_mixed_versions`
(docs/checks.md). Field names: check on site.

## SDC state and version, pool raw capacity (UX audit WP8)

- SDC state is `mdmConnectionState` and the SDC version `versionInfo`, else `softwareVersionInfo`, else
  `installedSoftwareVersionInfo` (gateways name it differently), from the same `Sdc/instances` read: no new
  call. Fixture: `internal/sources/powerflex/testdata/Sdc_versions.json`.
- A pool's raw capacity (`maxCapacityInKb`, both copies and the spare) is never smaller than its usable
  capacity; when the gateway's figure is (units read wrong), the pool page says it is not usable instead of
  showing it next to a larger usable number.
- The array header shows the system's version (the resolver Advisories uses); a PowerFlex system's hosts are
  its SDCs on the arrays list and its page.
