# Dell team: new "why is this VM slow / at risk" causes (PowerMax, PowerFlex)

Checked against existing-causes.md, docs/checks.md, docs/replication.md, docs/powerflex.md, docs/vendor/powermax-performance.md,
docs/vendor/powerflex.md and the code (grep in internal/sources/unisphere, internal/sources/powerflex, internal/topology, internal/api).
Field names are from vendor code: PyU4V `utils/performance_category_map.py` and unit-test data (master),
goscaleio `types/v1/types.go` (main). Best first. Cost order kept: EXISTING > SAME-CALL > NEW-CALL.

## 1. pmax-srp-full — slow + risk
- problem: When a PowerMax SRP gets past 95% full, the array allocates space synchronously, so new writes wait; past the reserved-capacity line, snapshots fail and XCOPY (Storage vMotion, clones) stalls.
- signal: group writes slow AND SRP used / usable >= 95% -> slow cause (writes only; reads normal). Risk without slowness: used >= 100 - `reserved_cap_percent` (default 10, so 90%) -> warn; >= 95% -> bad. Separate from `pmax-pool` (SRP response time) and from Capacity's days-to-full (a trend, not a VM cause). Dell's number is "Effective Used Capacity"; usable used is the closest SANset has (say so in the text).
- data: EXISTING `sanset_powermax_srp_used_bytes`, `sanset_powermax_srp_capacity_bytes`; SAME-CALL `reserved_cap_percent` in `GET .../sloprovisioning/symmetrix/{id}/srp/{srp}` (hourly, already called; field is in testdata/srp.json but not read).
- verdict: "Array 0457 pool SRP_1 is 96% full: PowerMax now finds space for each new write while the host waits. Snapshots and Storage vMotion inside this array may also fail."
- fix: free space (expired snapshots, reclaim, UNMAP), move data out, add capacity; keep the SRP under the reserved-capacity line.
- source: https://www.dell.com/support/kbdoc/en-us/000190439/powermax-and-vmax-all-flash-storage-resource-pool-srp-effective-used-capacity-threshold-alert ; https://www.dell.com/support/kbdoc/en-ly/000066341/vmax3-storage-resource-pool-srp-threshold-alert

## 2. pmax-metro-bias — risk
- problem: An SRDF/Metro pair in ActiveBias has no witness protecting it: if the bias (R1) array fails, the other side goes Not Ready and every VM on those devices loses its disks, even though ESXi sees paths to both arrays.
- signal: the VM's device is in an SRDF/Metro group whose state is `ActiveBias` -> warn; group had `witness: true` before and now ActiveBias (witness lost) -> bad. Today replication.go:416 and docs/replication.md count ActiveBias as healthy, so nothing shows.
- data: EXISTING `sanset_powermax_srdf_state` (label `state`, mode metro); SAME-CALL `witness` in `GET .../replication/symmetrix/{id}/rdf_group/{n}` (already read hourly, present in testdata rdf_group_10.json). Optional SAME-CALL on 10.x Metro DR: `metro_witness_state`.
- verdict: "SRDF/Metro group 20 (arrays 0457 and 0458) runs on bias, no witness: if array 0457 fails, this VM's disks on 0458 go offline too."
- fix: restore the array or virtual witness (vWitness) connectivity; check the witness RDF groups; avoid bias-only in production.
- source: https://www.dell.com/support/manuals/en-us/powermax-2000/esd_p_srdf_intro/srdfmetro?guid=guid-d3e40000-f7dc-431f-a0d2-d4173e2b6284&lang=en-us ; https://www.dell.com/support/kbdoc/000209777

## 3. pf-volume-limit — slow
- problem: A PowerFlex volume has a per-SDC IOPS or bandwidth limit set on its mapping; the VM hits the cap and its I/O queues in the SDC while PowerFlex looks healthy (the PowerFlex twin of `pmax-io-limit`).
- signal: mapping of the VM's host SDC has `limitIops` > 0 or `limitBwInMbps` > 0, and the volume's IOPS (or MB/s) is >= 90% of that limit in 2 of the last 3 samples while latency is off normal. With several SDCs mapped the volume number is a sum: then require volume IOPS >= 90% x limit x mapped SDCs, or say "maybe". Before `pf-volume`.
- data: SAME-CALL `mappedSdcInfo[].limitIops`, `limitBwInMbps` in the hourly `GET /api/types/Volume/instances` (already fetched, in testdata/Volume.json, not decoded); EXISTING `sanset_powerflex_volume_{read,write}_iops`, `..._bytes_per_second`.
- verdict: "PowerFlex volume ds-sql-07 is capped at 5,000 IOPS for host esx-112 and runs at 4,980: the VM waits for the cap, not for the storage."
- fix: raise or remove the limit on the volume-to-SDC mapping (0 = unlimited), or spread the load over more volumes.
- source: https://dell.github.io/terraform-docs/docs/storage/platforms/powerflex/product_guide/resources/sdc_volumes_mapping/ ; goscaleio `types.go` (MappedSdcInfo limitIops / limitBwInMbps)

## 4. pf-rebuild-unthrottled (and pf-rebuild-disabled) — slow / risk
- problem: Pool I/O priority for rebuild or rebalance left at "unlimited" (Dell has it set so for upgrades and to be put back after), so any rebuild or rebalance takes the disks from the VMs; or rebuild/rebalance turned off and never turned back on, so a failed disk is never healed.
- signal: slow: `pf-rebuild` or `pf-rebalance` matched AND the pool's `rebuildIoPriorityPolicy` / `rebalanceIoPriorityPolicy` = `unlimited` -> name it in the verdict (refines those two causes). Risk: `rebuildEnabled` = false or `rebalanceEnabled` = false on the VM's pool -> bad (rebuild) / warn (rebalance).
- data: SAME-CALL `rebuildIoPriorityPolicy`, `rebalanceIoPriorityPolicy`, `rebuildEnabled`, `rebalanceEnabled`, `protectedMaintenanceModeIoPriorityPolicy` in the hourly `GET /api/types/StoragePool/instances` (3.x/4.x; on 5.x probe whether they exist).
- verdict: "PowerFlex pool SP1 is rebuilding with no limit on rebuild I/O (policy 'unlimited'): the rebuild competes with this VM for every disk." / "Rebuild is turned off on pool SP1: a failed disk will leave data with one copy until it is turned on."
- fix: set rebuild to "limit concurrent I/O" (1 per drive) and rebalance to "favor application I/O" (engineering defaults); turn rebuild and rebalance back on.
- source: https://www.dell.com/support/kbdoc/en-qa/000186547/powerflex-performance-settings-that-should-be-set-before-and-after-rcm-upgrades ; https://www.dell.com/support/kbdoc/en-qa/000059280/vxflex-rebuild-and-rebalance-impacting-front-end-io-workload

## 5. pf-sds-maintenance — risk (slow while entering)
- problem: An SDS in Instant Maintenance Mode leaves its data with one copy (another failure = data unavailable); Protected Maintenance entry runs a many-to-many rebalance; maintenance transitions can trigger an MDM role-switch storm with minutes of latency and I/O errors.
- signal: an SDS of the VM's protection domain has `maintenanceState` not `NoMaintenance`: IMM -> bad risk; PMM -> note (two copies kept); state "Maintenance Aborted By System" -> warn. Slow: volume off normal within 30 min of an SDS entering/leaving maintenance and pool rebalance traffic or several pools slow at once. Today collector.go:205 treats "maintenance" as healthy and the impact page does not count it.
- data: SAME-CALL `maintenanceState`, `maintenanceType` in the hourly `Sds` list (goscaleio Sds struct); hourly is coarse, so also re-read on the 5-min cycle only when the pool shows degraded/rebalance (1 GET).
- verdict: "SDS pflex-03/sds-07 is in instant maintenance: this VM's data on pool SP1 has one copy until it returns. Do not take another SDS of PD1 down."
- fix: keep IMM windows short (about 30 min); prefer PMM; wait for SDS_MAINTENANCE_MODE_STARTED before powering off; upgrade to 4.5.6+ for the role-switch fix.
- source: https://www.dell.com/en-us/infohub/articles/dell-powerflex-maintenance-modes ; https://www.dell.com/support/kbdoc/ar-jo/000450312/excessive-data-role-switching-causes-io-latency-and-errors

## 6. pf-pool-critical — risk (then slow)
- problem: Past the pool's critical capacity threshold (default 90%) PowerFlex stops rebalancing; thin volumes allocate at write time, one device can reach 100% and I/O stops.
- signal: pool usable used / usable total >= `capacityAlertCriticalThreshold` (default 90) -> bad; >= `capacityAlertHighThreshold` (default 80) -> warn. Separate from Capacity's runway (trend, not on the VM page) and from `pf-pool-load`.
- data: EXISTING `sanset_powerflex_pool_used_bytes`, `sanset_powerflex_pool_capacity_bytes`; SAME-CALL `capacityAlertHighThreshold`, `capacityAlertCriticalThreshold`, `capacityUsageState` in the StoragePool list.
- verdict: "PowerFlex pool SP2 is 92% full, past its 90% critical line: rebalancing has stopped and new writes to thin volumes can fail."
- fix: delete snapshots, move volumes, add devices; do not just raise the threshold.
- source: https://www.dell.com/support/kbdoc/en-us/000025301/exceeded-critical-capacity-threshold-impact

## 7. pf-sdc-disconnected — risk
- problem: The VM's ESXi SDC is disconnected from the MDM: it keeps doing I/O on its last map, but after any SDS change (failure, maintenance, rebalance) it cannot learn where data moved and returns I/O errors (datastore lost).
- signal: the SDC of the VM's host has `mdmConnectionState` = Disconnected -> bad. Already stored and shown in the SDC table, never a VM cause.
- data: EXISTING `pflex_sdcs.state` (from `mdmConnectionState`, hourly Sdc list).
- verdict: "Host esx-112's PowerFlex client is cut off from the MDM: I/O works now, but the next SDS change on pflex-01 can drop this VM's datastore."
- fix: check the SDC's MDM IP list (`IoctlMdmIPStr`, at most 8 IPs on 3.5/3.6), the data network and VLANs; reconnect before any PowerFlex maintenance.
- source: https://dell.com/support/kbdoc/en-ws/000193693/powerflex-esxi-sdc-loses-connectivity-after-mdm-failover ; https://www.dell.com/support/kbdoc/en-nz/000202229/io-errors-received-after-sdc-failed-to-reconnect-with-a-decoupled-sds

## 8. pf-device-error — risk
- problem: A PowerFlex disk in an error or warning state that MDM did not handle counts as a hidden first failure: the next SDS loss puts the whole system in DATA FAILURE (3.6.x before 3.6.4).
- signal: any Device of the VM's pool with `errorState` not None/empty, or `deviceState` not Normal -> bad. Before `pf-degraded` (which needs degraded bytes).
- data: SAME-CALL `errorState`, `deviceState` in the hourly `Device` list (already read for `maxCapacityInKb`; goscaleio Device struct).
- verdict: "Disk /dev/sdc on sds-04 (pool SP1) is in error state: one more SDS failure in PD1 can make this VM's volume unavailable."
- fix: replace or clear the device error (`scli --clear_sds_device_error`) after checking it; upgrade 3.6.x to 3.6.4+.
- source: https://www.dell.com/support/kbdoc/en-in/000221806/data-unavailable-from-a-single-sds-decouple-event ; https://www.dell.com/support/kbdoc/it-it/000387366/powerflex-single-slow-device-may-cause-du

## 9. pf-mdm-degraded — risk
- problem: The MDM cluster is degraded (a manager or tiebreaker down): PowerFlex raises CLUSTER_DEGRADED ("data not fully protected"); one more MDM loss can leave no primary and stop I/O.
- signal: System `mdmClusterState` not `ClusteredNormal` -> bad for every VM on that system. Gateway-down impact exists (`pfgateway`, management only), this one does not.
- data: SAME-CALL `mdmClusterState` (and `mdmMode`) in `GET /api/types/System/instances` (already read hourly; on 3.x/4.x the System struct has it per goscaleio; vendor notes say 5.x needs `queryMdmCluster`).
- verdict: "PowerFlex pflex-01 runs with a degraded MDM cluster: losing one more MDM node stops I/O to this VM's volume."
- fix: bring the failed MDM/tiebreaker back; no SDS maintenance until it is ClusteredNormal.
- source: https://www.dell.com/support/kbdoc/en-sr/000184617/powerflex-top-dh-recommended-actions ; https://www.dell.com/support/kbdoc/en-ph/000193828/inability-to-elect-the-primary-mdm-causing-du

## 10. pf-pool-unbalanced — risk
- problem: Over half of a pool's capacity sits on one SDS or fault set, or spare is smaller than the largest fault unit: after that unit fails PowerFlex cannot rebuild and data stays single-copy.
- signal: largest SDS (or fault set) capacity in the pool > 50% of pool raw (STORAGE_POOL_UNBALANCED) -> warn; spare (raw x `sparePercentage`) < largest SDS/fault set capacity -> bad. The impact page checks spare only when you ask "take X down"; this puts it on the VM page.
- data: EXISTING `pflex_sds_pools`, Device `maxCapacityInKb`, pool `sparePercentage`, `sanset_powerflex_pool_raw_capacity_bytes` (all hourly, already stored).
- verdict: "Pool SP1 cannot rebuild after losing sds-02: spare is 10% (24 TB), sds-02 holds 31 TB. This VM's volume would stay on one copy."
- fix: raise spare percentage to at least the largest fault unit, add SDSs/devices to balance.
- source: https://www.dell.com/support/kbdoc/en-sr/000184617/powerflex-top-dh-recommended-actions

## 11. pmax-rdp-full — risk
- problem: Replication Data Pointer (snapshot metadata) space fills up; at 100% SnapVX snapshots fail, so this VM's restore points and backups stop being taken.
- signal: array `meta_data_usage.replication_cache_used_percent` >= 80 -> warn, >= 95 -> bad, on an array where the VM's group has snapshots (`sanset_powermax_sg_snapshots` > 0) or a snapshot policy.
- data: SAME-CALL if read from `GET .../system/symmetrix/{id}` (PyU4V sample has `meta_data_usage`); SANset's daily array details call is `/sloprovisioning/symmetrix/{id}` (advisories.md), so likely NEW-CALL: 1 GET per array per hour (24/hour). Probe whether the sloprovisioning answer carries it.
- verdict: "Array 0457 snapshot metadata space is 93% used: new snapshots of SG_SQL_PROD will fail soon."
- fix: terminate old/unused snapshots, reduce snapshot policies; open an SR (Dell can resize).
- source: https://www.dell.com/support/kbdoc/000025002/powermax-vmax-all-flash-vmax3-replication-data-pointer-rdp-space-is-reaching-capacity-thresholds?lang=en

## 12. pmax-alert — slow / risk
- problem: Unisphere raises array alerts SANset never reads (FE port offline, director failed, drive failure, SRP/RDP thresholds, SRDF link down); the VM page cannot name them the way `na-ems-*` names ONTAP events.
- signal: an alert of severity warning or worse, raised within 1 h or still active, whose object is on the VM's path (FE port, director, SG, SRP, RDF group of its devices) -> checked before the other PowerMax rules, like EMS.
- data: NEW-CALL `GET /univmax/restapi/{ver}/system/alert?array=<id>&severity=...&created_date_milliseconds=>T` (PyU4V `get_alert_ids`) per Unisphere server every 5 min (5 calls) + `GET .../system/alert/{id}` per NEW id only (cache ids). Read only.
- verdict: "Unisphere alert 12:04: port FA-1D:5 on array 0457 went offline. This VM's host lost that path; the others carry its I/O."
- fix: per alert (replace SFP, check director, free space ...).
- source: PyU4V `system.py` get_alert_ids / get_alert_details ; https://www.dell.com/support/kbdoc/000025002 (alert texts)

## 13. pmax-fe-port-down — slow / risk
- problem: A PowerMax FE port in the VM's port group is offline or its director is not Online, or the port negotiated below its max speed (bad SFP/cable, switch port speed): the other ports carry the load or the path runs at half speed.
- signal: port detail `port_status` not ON or `director_status` not Online -> risk (path lost on the array side; host-side `path-dead-events` may be quiet if the zone still logs in); FEPort `SpeedGBs` < `MaxSpeedGBs` -> warn, and slow when that port's busy is the highest of its peers. After `port-one-of-n`.
- data: SAME-CALL `port_status`, `director_status`, `max_speed` in the hourly `.../director/{dir}/port/{port}` detail (feports.go reads it, fields ignored); SAME-CALL `SpeedGBs` (KPI) and `MaxSpeedGBs` (All) in the FEPort category already polled. Meaning of SpeedGBs (link speed vs throughput) not documented by Dell: confirm with probe before using.
- verdict: "Array port FA-2D:6 runs at 16 Gb/s, built for 32: half the bandwidth on one of this VM's 4 paths."
- fix: check SFP and switch port speed settings; reseat or replace optics; bring the port online.
- source: PyU4V performance_category_map FEPORT; PyU4V unit data port_details (port_status, director_status, max_speed)

## 14. pmax-eds-director — slow
- problem: The EDS (data services) emulation sits between front end and back end on every I/O; when its directors are saturated every group on the array slows with FE and BE directors fine.
- signal: groups slow, EDSDirector `PercentBusy` >= 70% (bad 85%) and above normal, FE/BE director not bad. Before `pmax-group`.
- data: NEW-CALL `GET /univmax/rest/v1/systems/{id}/performance-categories/EDSDirector` (KPI: PercentBusy), 1 per array per 5 min (24 calls) — or only on demand when a VM is slow with FE/BE fine (cheaper).
- verdict: "Array 0457's data services directors are 88% busy: every group there waits, ports and drives are fine."
- fix: Dell SR; look for heavy data reduction, SnapVX, or XCOPY load; spread workloads across arrays.
- source: PyU4V performance_category_map EDSDIRECTOR; https://www.dell.com/community/PowerMax/What-is-emulation-in-terms-of-vmax-powermax/m-p/8117304

## Rejected
- FE director per-core busy (`PercentBusyLogicalCore_0/1`, FEDirector KPI, same call): real metric but Dell documents no meaning or threshold; revisit after a site probe.
- FA syscall load (`SyscallCount`, `AvgTimePerSyscall`): only community anecdotes (management hosts on shared FAs), no threshold: too noisy.
- PowerFlex oscillating failure counters (sdc_sds disconnections, long IOs): CLI only (scli), no REST call: not observable.
- PowerFlex `NET_LONG_RCV_GRP_PROCESS` after ToR reboot (writes slow, reads fine): already `pf-sds-network`; counter is CLI only.
- Single slow PowerFlex device that MDM does not fail: already `pf-disk`.
- SnapVX cost per snapshot / linked-target copy: no performance metric in any Unisphere category (vendor notes); only counts.
- PowerMaxOS 10.2.0.1 SnapVX DPM bug, PowerFlex 3.6.x device-warning bug: version bugs, belong in the advisory pack (advisories.md), not causes.
- SRDF/A cycle and suspended states, snapshot sprawl: already in replication.md rules.
- Host I/O limit, write pending, compression, FE queue, XCOPY, read miss: already covered (pmax-* list).
- PowerFlex SDS decoupled / SDS state bad: already in impact (SDSStateBad, mdm_conn).
- Unisphere anomaly detection: off by default, 15-day seasonality; SANset's own normals do this.
