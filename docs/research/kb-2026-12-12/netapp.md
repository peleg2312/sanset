# Team netapp: new "slow / at risk" causes (ONTAP 9.12+ SAN, Harvest, ONTAP REST; VAST at the end)

Checked against existing-causes.md, docs/checks.md, docs/capacity.md, docs/replication.md, docs/ems.md,
docs/netapp-pressure.md, docs/nvme-paths.md, docs/maintenance-impact.md and `grep` of internal/ (2026-12-12).
Harvest facts read from Harvest main (Go module v2.0.0-20261210120430-6dd05df83e2e): `conf/rest/default.yaml`
turns on `Health`, `Disk`, `Node`; `conf/restperf/default.yaml` turns on `NicCommon`, `ISCSI`. So "EXISTING (Harvest
default, not read yet)" = the series is already in the Harvest database SANset reads; no call is added anywhere.

## Candidates, best first

### 1. na-ha-no-takeover (risk)
- problem: Storage failover between the HA partners is off or "takeover not possible" (HA interconnect down, NVRAM log
  not synchronized); if the LUN's node fails now, the partner cannot take its disks and the LUNs go offline.
- signal: `health_ha_alerts{node, takeover_possible="false", partner, state_description}` = 1 for 15 min or more on the
  LUN's owning node or its partner (Harvest only emits a series when takeover is not possible). ONTAP-REST: node
  `ha.enabled=false`, or `ha.interconnect.state` not up, or `ha.takeover.state` = not_possible. Not a latency cause and
  not the existing takeover signal (that is a takeover that already happened); nothing today looks at "HA armed".
- data: EXISTING (Harvest default Rest `Health` plugin: `health_ha_alerts`, not read yet) | SAME-CALL for ontap-rest:
  add `ha.enabled,ha.takeover.state,ha.interconnect.state` to `/api/cluster/nodes` (hourly; also good to read every 15 min with the count check).
- verdict: "NetApp node ntap-01-01 cannot be taken over by ntap-01-02 (HA interconnect error). If ntap-01-01 fails, LUN X goes offline."
- fix: `storage failover show -instance`; fix the interconnect / NVRAM sync (NetApp "Takeover not possible resolution guide"); do not patch or reboot either node until it says "possible".
- source: https://kb.netapp.com/on-prem/ontap/Ontap_OS/OS-KBs/Takeover_not_possible_resolution_guide ,
  https://kb.netapp.com/on-prem/ontap/OHW/OHW-KBs/Takeover_not_possible_due_to_storage_failover_interconnect_error ,
  https://kb.netapp.com/on-prem/ontap/Ontap_OS/OS-KBs/Takeover_not_possible__NVRAM_log_not_synchronized ,
  https://docs.netapp.com/us-en/ontap-restapi-9131/get-cluster-nodes-.html

### 2. na-takeover-alone (slow)
- problem: The LUN's node is serving its own and its failed partner's workload after a takeover (or is waiting for
  giveback), so CPU and NVRAM are shared by twice the load.
- signal: LUN slow, and in the last 20 min the LUN's node or its HA partner has `node_labels{state=~"taken_over|waiting_for_giveback"}`
  or `node_new_status` 0. Checked before `na-node`/`na-cpu-*`/`na-back-to-back-cp`, which it explains (they still show as detail).
  Today the takeover is only an incident/history entry (internal/api/takeover.go), never the VM's verdict.
- data: EXISTING (`node_labels{state,ha_partner}`, `node_new_status`, already read by takeover.go).
- verdict: "NetApp node ntap-01-02 runs alone: its partner ntap-01-01 is taken over since 14:10. It carries both nodes' load."
- fix: Find why the partner went down, giveback when healthy (`storage failover show-giveback`); move or throttle bulk jobs until then.
- source: https://kb.netapp.com/on-prem/ontap/OHW/OHW-KBs/Node_experience_high_latency_or_appears_unresponsive_after_taking_over_its_partner ,
  https://docs.netapp.com/us-en/active-iq-unified-manager/performance-checker/task_respond_to_performance_incident_caused_by_ha_takeover.html

### 3. na-ha-overcommit (risk)
- problem: Each node of the HA pair is fine alone, but together they use more than one node can give, so a takeover
  (failure, ONTAP upgrade, reboot) makes every LUN of the pair slow.
- signal: per HA pair, busy-hour (7-day p95 of 1-hour means) `headroom_cpu_current_utilization / _optimal_point_utilization`
  of node A + node B: warn ≥ 85 %, bad ≥ 100 % (fallback `node_cpu_busy` A+B: warn 80, bad 100; NetApp's own rule
  of thumb is each node under 50 %). Also fill the NetApp-node "Maintenance impact: take over this node" page with this number
  (today it moves LIFs/LUNs only, no CPU survivor check). Not `na-node` (that is one node past its knee now).
- data: EXISTING (`headroom_cpu_*`, `node_cpu_busy`, `node_labels{ha_partner}`).
- verdict: "If ntap-01-01 or ntap-01-02 is taken over, the survivor needs 128 % of its optimal CPU at 10:00. LUN X will be slow during any failover or upgrade."
- fix: Move volumes to a less busy pair, cut post-process jobs in the busy hour, or plan upgrades off-peak.
- source: https://kb.netapp.com/on-prem/ontap/Perf/Perf-KBs/CPU_utilization_above_50_percent_before_upgrading_ONTAP ,
  https://docs.netapp.com/us-en/active-iq-unified-manager/performance-checker/reference_understand_and_use_node_failover_planning_page.html

### 4. na-aggr-full (slow)
- problem: The aggregate is over ~90 % used; WAFL finds few free stripes, CPs read to write ("cp reads") and run long, so writes slow.
- signal: LUN writes slow, its aggregate `aggr_space_used / aggr_space_total` ≥ 90 % (warn 85 %), and one of: top delay
  center disk or suspend, CP time / back-to-back CP warn, aggr headroom warn. Named as the reason ahead of `na-back-to-back-cp`,
  `na-cp-time`, `na-aggr`, `na-disks-busy`. Today fullness is only text in their "next steps" and on the capacity page, never measured in the rule.
- data: EXISTING (`aggr_space_used`, `aggr_space_total`; `aggr_space_used_percent` too in Harvest).
- verdict: "NetApp aggregate aggr1_01 is 93 % full; writes to LUN X wait for free space (long consistency points)."
- fix: Free or move volumes until under 85 % (AFF ≤ 90 %), delete old snapshots, add shelves.
- source: https://kb.netapp.com/on-prem/ontap/Perf/Perf-KBs/Performance_impact_due_to_low_aggregate_free_space ,
  https://kb.netapp.com/on-prem/ontap/OHW/OHW-KBs/What_happens_when_an_SSD_aggregate_reaches_high_percentage_of_the_total_capacity

### 5. na-lun-space-alloc-off (risk)
- problem: A thin LUN without "space allocation" goes OFFLINE when its volume or aggregate fills (every VM on the
  datastore stops) instead of failing writes cleanly; ESXi also cannot UNMAP, so the volume fills faster. Default off for
  LUNs created before 9.15.1 (most of an estate).
- signal: LUN space-allocation disabled AND (thin LUN or volume space-guarantee none) AND its volume or aggregate can fill
  (capacity "too small" row, or aggregate ≥ 80 %, or days-to-full < 30). Info-only when nothing can fill. New: no check reads this flag.
- data: SAME-CALL: ontap-rest `/api/storage/luns` add `space.scsi_thin_provisioning_support_enabled,space.guarantee.requested`;
  Harvest: the stock Rest Lun template already reads `api/private/cli/lun`; add `^space_allocation` and `^space_reserve`
  as instance labels (no new call).
- verdict: "LUN X (datastore DS-12) has space allocation off: if volume vol_ds12 fills, the LUN goes offline for all 46 VMs."
- fix: `lun modify -space-allocation enabled` (LUN must be offline briefly, or at next maintenance), then rescan ESXi; keep volume autosize on.
- source: https://docs.netapp.com/us-en/ontap/san-admin/enable-space-allocation.html ,
  https://kb.netapp.com/on-prem/ontap/da/SAN/SAN-KBs/What_does_the_LUN_option_space_alloc_do ,
  https://kb.netapp.com/on-prem/ontap/da/SAN/SAN-KBs/ONTAP_LUN_offline_due_to_lack_of_space_in_the_volume_or_aggregate

### 6. na-vol-move (slow)
- problem: A volume move is in or stuck at cutover; every volume on the node sees seconds of extra Data latency at cutover,
  and a move of a low-space volume can hang the VMs on its LUNs.
- signal: LUN slow and its volume, or any volume on its node, has `health_volume_move_alerts{movement_state=~"cutover_wait|cutover_pending|failed"}`
  in the last 30 min (ontap-rest: `movement.state` in those values or `replicating` with `movement.percent_complete` ≥ 95).
  Bad when it is the LUN's own volume and the volume has < 5 % free. Today "after a volume move" is only a hint text in `na-indirect`.
- data: EXISTING (Harvest default Health plugin `health_volume_move_alerts`, not read yet) | SAME-CALL ontap-rest: add
  `movement.state,movement.percent_complete,movement.destination_aggregate.name` to `/api/storage/volumes`.
- verdict: "Volume vol_ds12 (LUN X) is moving to aggr2_02 and waiting at cutover; I/O on node ntap-01-01 pauses during cutover."
- fix: Let it finish off-peak or abort; free space in the volume first; use manual cutover in a quiet window.
- source: https://kb.netapp.com/on-prem/ontap/Perf/Perf-KBs/Latency_increases_during_volume_move_cutover_phase ,
  https://kb.netapp.com/on-prem/ontap/da/SAN/SAN-KBs/Vmware_VMs_becomes_inaccessible_or_hangs_during_the_volume_move_operation

### 7. na-nvram-battery (risk)
- problem: An NVRAM/NVMEM battery that is discharged or at end of life makes ONTAP halt the node (or refuse to boot),
  and with HA it forces a takeover: every LUN of the node moves and the pair runs on one node.
- signal: ontap-rest node `nvram.battery_state` in `battery_partially_discharged|battery_fully_discharged|battery_at_end_of_life|battery_near_end_of_life`
  for ≥ 2 h (a learning cycle shows short alerts); or EMS `monitor.nvramLowBattery`, `nvram.battery.*`, `callhome.battery.*`
  error or worse still active. Today ems.md drops battery events ("batteries ... dropped").
- data: SAME-CALL: `nvram.battery_state` on `/api/cluster/nodes` (ontap-rest); widen the existing EMS name filter by 3 prefixes (Harvest and ontap-rest, same read).
- verdict: "NetApp node ntap-01-01's NVRAM battery is low; ONTAP will shut the node down. LUN X moves to the partner."
- fix: Open a NetApp case for a battery FRU; check takeover is possible (cause 1) before it happens.
- source: https://docs.netapp.com/us-en/ontap-restapi-9131/get-cluster-nodes-.html ,
  https://kb.netapp.com/on-prem/ontap/OHW/OHW-KBs/System_shut_down_due_to_NVRAM_battery_is_dangerously_low ,
  https://kb.netapp.com/on-prem/ontap/OHW/OHW-KBs/NVMEM_battery_alerts_during_an_active_learning_cycle_on

### 8. na-disk-single-path (risk)
- problem: Drives the node reaches over one path only (cable, IOM or SAS/NVMe port down): one more fault takes the
  aggregate offline or panics the node.
- signal: any disk owned by the LUN's node (or partner) with `disk_path_count` = 1 for ≥ 1 h while the node's other disks have ≥ 2
  (all 1 = single-path design, warn only). Not `na-ems-disk` (a failed disk); not covered by EMS prefixes reliably.
- data: EXISTING (Harvest default Rest `Disk` template: `disk_path_count{disk,node}`, not read yet) | ontap-rest: NEW-CALL
  `/api/private/cli/disk?fields=path_count` hourly (1 paged call per cluster per hour, ~1 page).
- verdict: "NetApp node ntap-01-01 reaches 24 drives over one path only. One more cable fault takes aggregate aggr1_01 (LUN X) offline."
- fix: Check shelf cabling (`storage disk show -fields path-count`, `system node run -node * storage show disk -p`), replace cable/IOM.
- source: https://kb.netapp.com/on-prem/ontap/OHW/OHW-KBs/SinglePathToDiskShelf_Alert ,
  https://kb.netapp.com/on-prem/ontap/OHW/OHW-KBs/Disk_not_seen_on_all_paths

### 9. na-ip-port-errors (slow) — iSCSI and NVMe/TCP LUNs only
- problem: Packet loss on the ONTAP Ethernet port behind an iSCSI/NVMe-TCP LIF (CRC errors, link flaps, port saturated)
  causes TCP retransmits; ONTAP's own time stays low and the latency lands in the "network" delay center.
- signal: LUN over iSCSI/NVMe-TCP (igroup protocol), slow, top delay center network, and on the LIF's current node/port in the
  last hour: `nic_rx_crc_errors` or `nic_rx_total_errors` > 10, or `nic_link_up_to_downs` > 0, or `nic_util_percent` ≥ 90;
  or `iscsi_lif_protocol_errors` > 0 on its LIF. Today `na-network` is handed to the FC fabric rules; IP LUNs have no port check.
- data: EXISTING (Harvest default RestPerf `NicCommon`, `ISCSI`: `nic_*`, `iscsi_lif_*`, not read yet; `lif_labels{node,port}` already read).
  ontap-rest: NEW-CALL counter table `nic_common` (1 call per cluster per 5 min; ~2 rows per port).
- verdict: "iSCSI LUN X is slow in the network: ONTAP port e0e on ntap-01-01 logged 3,200 CRC errors this hour."
- fix: Replace optic/cable, check switch port, MTU and flow control end to end; move the LIF to a clean port.
- source: https://kb.netapp.com/on-prem/ontap/Perf/Perf-KBs/High_network_latency_in_an_iSCSI_SAN_environment ,
  https://kb.netapp.com/on-prem/ontap/Perf/Perf-KBs/How_to_address_network_latency_in_a_SAN_environment_-_Resolution_Guide ,
  https://kb.netapp.com/on-prem/ontap/da/NAS/NAS-KBs/Why_does_packet_loss_impact_performance

### 10. na-objstore-down (risk; slow on reads)
- problem: FabricPool cannot reach its object store; blocks already tiered cannot be read, so a SAN LUN on a tiered volume
  returns errors or hangs on cold reads (NetApp saw Windows SAN file systems corrupted).
- signal: EMS `object.store.unavailable` (EMERGENCY) or `wafl.ca.*` read-fail active on the node owning a volume with
  `tiering.policy` ≠ none that holds the LUN. Different from `na-cloud` (slow cloud reads): this is "cannot read at all".
- data: SAME-CALL: widen the EMS name filter by `object.store.*`, `wafl.ca.*`; add `tiering.policy` to the volumes call (ontap-rest;
  Harvest Rest volume template: one extra label).
- verdict: "NetApp node ntap-01-01 cannot reach its FabricPool object store; cold data of LUN X cannot be read."
- fix: Restore network/S3 access (intercluster LIFs, certificates, bucket); for SAN datastores use tiering policy `none` or `snapshot-only`.
- source: https://docs.netapp.com/us-en/ontap-ems-9151/object-store-events.html ,
  https://kb.netapp.com/onprem/ontap/os/During_FabricPool_S3_object_store_unavailable_Windows_SAN_host_reported_filesystem_corruption ,
  https://kb.netapp.com/on-prem/ontap/DM/FabricPool/FabricPool-KBs/FabricPool_unavailable_after_node_reboot_or_network_maintenance

### 11. na-smas-mediator (risk) — only if SnapMirror active sync is used
- problem: The ONTAP Mediator is unreachable, unusable or its certificate expired: a site failure no longer fails over
  automatically, and with the relationship also out of sync the LUNs can become unavailable.
- signal: EMS `sm.mediator.unreachable|misconfigured|unusable|*.expired` active (bad), `*.expiring` (warn, 30 days), on a cluster
  where the LUN's volume is in a relationship with policy type `automated_failover`/`automated_failover_duplex`
  (`snapmirror_labels{policy_type}`). replication.md checks sync health only; `sm.mediator.*` is not in ems.md's prefixes.
- data: SAME-CALL: widen the EMS name filter by `sm.mediator.*`, `smbc.*`.
- verdict: "SnapMirror active sync for LUN X has lost its Mediator: a site failure will not fail over by itself."
- fix: Restore Mediator connectivity / renew its certificates (`snapmirror mediator show`).
- source: https://docs.netapp.com/us-en/ontap-ems/sm-mediator-events.html ,
  https://docs.netapp.com/us-en/ontap/snapmirror-active-sync/mediator-troubleshoot-task.html ,
  https://kb.netapp.com/on-prem/ontap/DP/SnapMirror/SnapMirror-KBs/SnapMirror_active_sync_out_of_sync%2C_Mediator_unreachable%2C_LUNs_unavailable

### 12. vast-qos-wait (slow)
- problem: A VAST QoS policy on the view (block subsystem view) holds I/O back: VAST delays I/O past the limit to the next 0.1 s window.
- signal: VAST volume slow, its view's `qos_wait_for_budget_time_avg` ≥ 1 ms and ≥ 30 % of the volume's latency; cluster normal.
  Separates `vast-volume` ("view QoS or the network") into a named QoS cause.
- data: SAME-CALL: add prop `ViewMetrics,qos_wait_for_budget_time_avg` to the per-view `monitors/ad_hoc_query` already made every 5 min;
  view `qos_policy_id` in the hourly views call (one field) to name the policy.
- verdict: "VAST view /blk-ds07 (volume X) is throttled by QoS policy gold-200k: each I/O waits 4.1 ms."
- fix: Raise the policy limits or move the volume to a view with a higher policy.
- source: https://docs.vastdata.com/docs/4-qos-best-practices , https://kb.vastdata.com/documentation/docs/qos-overview-55

## Rejected
- Volume full / autosize at max / snapshot spill / fractional reserve / thick LUN offline: covered (capacity.md "too small", `na-ems-space`).
- Aggregate days-to-full: covered (capacity forecast); the performance side is #4.
- Snapshot count near 1023: covered (replication.md).
- SnapMirror active sync out of sync, SM sync write latency: covered (replication health, `sms.*` EMS, `na-sync`).
- FabricPool slow cold reads: covered (`na-cloud`); outage is #10.
- NVMe ANA states, partner path/ALUA, LUN on non-owning node after takeover or move: covered (nvme-paths.md, `na-indirect`).
- Dedupe, compression, TSSE, compaction, other background scanners: covered (`na-cpu-wafl`, `wafl_exempt`); no cheap running-state label.
- Scrub, RAID reconstruction, disk/media errors, spares low: covered (`na-cpu-raid`, EMS `raid.*`/`disk.*`).
- FC LIF not on home port: FC LIFs do not migrate (harvest.md). iSCSI LIF not home: shows as remote I/O (`na-indirect`) or #9; health_lif_alerts too noisy alone.
- Adaptive QoS, QoS min: covered (`na-throttle`, `na-qosmin`).
- Flash Pool / Flash Cache hit ratio: hybrid FAS only, `flashpool_*`/`ext_cache_obj` cost series; an AFF estate gains nothing (ask Gilad if any FAS hybrid).
- MetroCluster switchover / FCVI: `metrocluster_check` not default in Harvest; no MetroCluster at site known (ask).
- FlexGroup imbalance: SAN LUNs do not live on FlexGroups in 9.12-9.15; not observable per LUN.
- VAST capacity full / nodes down / cluster busy: covered (capacity, `vast-nodes-down`, `vast-cluster`).
