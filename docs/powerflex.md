# PowerFlex collector

One source per system (`type: powerflex`, the gateway URL). Login tries the
4.x endpoint (`POST /rest/auth/login`, bearer token) and falls back to the 3.x
gateway (`GET /api/login`, token as basic-auth password). A 401 triggers one
re-login. GET only, plus POST to login and `/api/instances/querySelectedStatistics`.

- Hourly: `System`, `StoragePool`, `Volume` (with `mappedSdcInfo`) and `Sdc`
  instances (4 calls), saved to `collector.inventory_dir/powerflex-<name>.json`.
- Every 5 minutes: one statistics call for all known volume ids (batches of
  2,000) and pools. Volumes that do not answer are asked for once more.
- Metrics: `sanset_powerflex_volume_{read,write}_{iops,bytes_per_second,latency_ms}`
  (labels instance, system, pool, volume, volume_id) and
  `sanset_powerflex_pool_{capacity,used,allocatable}_bytes`.
- Pool capacity is usable, not raw. `maxCapacityInKb` and `capacityInUseInKb`
  count both mirror copies; they are kept as `sanset_powerflex_pool_raw_{capacity,used}_bytes`.
  Usable used = `netCapacityInUseInKb`, usable total = that + `netUnusedCapacityInKb`.
  A gateway without the net fields gets raw / 2.
  The gateway gives rates over a short window and keeps no history, so samples
  carry the collection time and a missed cycle cannot be refilled.
- Topology: `pflex_volumes`, `pflex_maps`. A volume is linked to the device
  ESXi reports as `eui.` + system id + volume id (both orders tried). The LUN
  page shows the volume and its SDCs; the delete check says "in use" when a
  non-ESXi SDC maps it. Issue `powerflex_volume_unmapped` marks reclaim candidates.
  A volume mapped to no SDC that ESXi still uses (datastore, RDM, or hosts see it) is
  `powerflex_unmapped_in_use` instead: a risk on Reclaim and a setup check, never free space. An unmapped volume
  nothing uses is safe: the site does not use PowerFlex replication. Snapshots are restore points: check first.
- Hourly, best effort: one statistics call for `VTree` `netCapacityInUseInKb` gives the space a volume holds
  (only for a volume alone in its VTree). A refused call leaves it unknown.
- Paths: the ESXi SDC reaches PowerFlex over IP. The builder stores one
  `vm_paths` row per VM and device with WWPN "", never one per FC HBA, so
  switch, FI and fabric impact and the single-fabric check leave it out.

## Impact: SDS or gateway down

- Hourly, best effort: `Sds` (protection domain, fault set, state), `Device` (`maxCapacityInKb`),
  `ProtectionDomain` and one pool statistics call (degraded, failed, rebuild traffic, raw size).
  Kept in `pflex_pds`, `pflex_pools`, `pflex_sds`, `pflex_sds_pools` (schema 12).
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

## Assumptions to check on site (`sanset probe -source pflex-dc1`)

`sanset probe` checks each of these keys in its field check table (found / empty / MISSING). See docs/site-day.md.
The probe also asks pool `netCapacityInUseInKb` / `netUnusedCapacityInKb` and VTree net capacity (up to 50 VTrees), for reclaim.

| Assumption | Check |
| --- | --- |
| ESXi device id is `eui.<system id><volume id>` or the reverse | `sanset topology ... -inventory DIR` prints how many volumes matched a host device |
| `userDataSdc*Latency` weight is summed latency in microseconds | compare `sanset_powerflex_volume_read_latency_ms` with the PowerFlex GUI |
| One system per gateway | probe fails with a clear message otherwise |
| `Sds` has `protectionDomainId`, `faultSetId`, `sdsState`; `Device` has `maxCapacityInKb`; pool has `sparePercentage` | the SDS-down impact says "check first: not reported" otherwise |
| `VTree` statistic `netCapacityInUseInKb` exists | Reclaim shows allocated space for PowerFlex volumes; else "–" |
| Pools use the 2-copy mesh mirror, and the gateway returns `netCapacityInUseInKb` and `netUnusedCapacityInKb` (3.6 and 4.6) | compare the Capacity page with the PowerFlex GUI's usable capacity; without the net fields SANset halves raw |
