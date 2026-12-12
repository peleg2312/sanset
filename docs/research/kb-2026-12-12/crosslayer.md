# Crosslayer: new "why slow / at risk" causes (team crosslayer, 2026-12-12)

Checked against existing-causes.md, docs/checks.md, metrics.txt, harvest.txt and a grep of docs/ and internal/.
Syslog items need `victorialogs.enabled` (off by default) and only a new pattern in the events regexp, with no source call.
vCenter items need the optional vCenter source. On kuparashit-only sites they show "no data".

## Candidates, best first

### 1. host-thinprov-space (slow + risk)
- problem: The array's thin pool behind a datastore is at its soft threshold or out of space. ESXi logs it, and the VMs on that LUN freeze on writes, mostly during snapshot consolidation.
- signal: ESXi syslog for one of the VM's devices in the last 24 h: vob `esx.problem.scsi.device.thinprov.atquota`, or sense `0x6 0x38 0x7` (soft threshold) = warn, `0x7 0x27 0x7` (space allocation failed, write protect) = bad. This is ruled before the array rules. Today these lines fall into "other failed commands", and no cause names them. path-dead/queue-full do not match them.
- data: EXISTING (ESXi syslog in VictoriaLogs; add the vob id and the two sense triples to the events filter)
- verdict: "The array pool behind datastore DS01 (LUN naa.…) is out of thin space: ESXi logged 'space allocation failed' 14 times. Writes are blocked, so the VM freezes."
- fix: Free or add pool space on the array (delete old snapshots, run UNMAP, expand the pool), then retry consolidation.
- source: https://knowledge.broadcom.com/external/article/407220/various-vms-freezing-primarily-during-sn.html ; https://knowledge.broadcom.com/external/article/343252/space-utilization-on-thinprovisioned-dev.html ; https://helpcenter.veeam.com/docs/mp/kb/esx.problem.scsi.device.thinprov.atquota.html

### 2. pmax-srp-full (slow + risk)
- problem: Above 95% effective used, PowerMax switches from asynchronous to synchronous allocation, so host writes wait for new space. Past the Reserved Capacity (default 10%), SnapVX snapshots fail and XCOPY/Storage vMotion stall.
- signal: SRP used/usable ≥ 95% = bad (writes); ≥ 90% = warn (risk only). Slow-cause form: group writes slow, reads normal, SRP ≥ 95%, ruled before `pmax-write-pending`. Risk form: used ≥ (100 − RC)% means "snapshots and clones will fail". The capacity page shows runway, but no VM-page cause connects a slow group's writes to a full SRP.
- data: EXISTING `sanset_powermax_srp_used_bytes` / `sanset_powermax_srp_capacity_bytes`; SAME-CALL for exact EUC % and RC % (`srp_capacity` effective-used and reserved-capacity fields of the hourly `/sloprovisioning/symmetrix/{id}/srp/{srp}` GET; confirm names on site)
- verdict: "PowerMax 0457 pool SRP_1 is 96% full: the array now allocates space while each write waits. Group SG_APP01's writes are slow because of it."
- fix: Free space (expire snapshots, delete unused TDEVs, run UNMAP) or add capacity. Stop new migrations and clones until it is under 90%.
- source: https://www.dell.com/support/kbdoc/en-us/000190439/powermax-and-vmax-all-flash-storage-resource-pool-srp-effective-used-capacity-threshold-alert

### 3. na-space-full (slow)
- problem: An ONTAP aggregate over 90% physically used (or a volume nearly full under heavy writes) makes WAFL hunt for free blocks. Consistency points run long and write latency climbs, even with the disks and CPU not saturated.
- signal: LUN writes slow, and aggregate `aggr_space_used/aggr_space_total` ≥ 90% (bad; warn 85%) or volume `volume_size_used/volume_size` ≥ 97%. Ruled before `na-back-to-back-cp`/`na-cp-time` and gives them the reason. Today the full aggregate is only a qualifier inside `na-back-to-back-cp`. The capacity "too small" list has no VM-page link, and `na-ems-space` needs an EMS event.
- data: EXISTING (Harvest `aggr_space_used`, `aggr_space_total`, `volume_size_used`, `volume_size`)
- verdict: "Aggregate aggr1_n02 is 92% full: ONTAP writes slow down when free space is low. LUN /vol/app/lun0 writes 9 ms."
- fix: Get the aggregate under 85% (move volumes, delete snapshots, add disks). Grow the volume, or turn autosize on.
- source: https://kb.netapp.com/on-prem/ontap/Perf/Perf-KBs/Performance_impact_due_to_low_aggregate_free_space ; https://kb.netapp.com/on-prem/ontap/Perf/Perf-KBs/High_write_latency_due_to_volume_nearly_full_during_heavy_write_workload

### 4. host-vm-snapshot (slow + risk)
- problem: The VM runs on a VMware snapshot (delta disk). VMFS I/O drops sharply from the first snapshot and worse with each level. Old snapshots grow until the datastore fills, and deleting them stuns the VM.
- signal: Any virtual disk backing file matches `-\d{6}\.vmdk` (running on a delta). Chain depth = highest suffix. Risk warn: age > 72 h or depth ≥ 3; bad: age > 7 d or depth ≥ 8. Slow form: VM slow, SAN clean, on a delta: named before `host-guest`. No existing cause or check reads VM snapshots (the 12-10 ideas list had it as "weakest: no source"; the source exists).
- data: EXISTING for presence and depth (vCenter source already reads each disk's backing `FileName`, inventory.go). SAME-CALL for age: add VM property `snapshot` (createTime of the rootSnapshotList) to the vCenter property filter, or the Aria stat key "Disk Space|Snapshot|Age (Days)" in the stats query (the hourly statkeys call already lists keys).
- verdict: "VM app01 has been running on a snapshot for 19 days (3 levels deep). VMware disk I/O is slower on snapshots, and deleting it will pause the VM."
- fix: Delete or consolidate snapshots in a quiet hour. Find the backup job that left them behind.
- source: https://knowledge.broadcom.com/external/article/318825 ; https://blogs.vmware.com/performance/2021/06/performance-best-practices-for-vmware-snapshots.html ; https://knowledge.broadcom.com/external/article/368423/incorrect-snapshot-age-metric-causing-fa.html

### 5. host-ds-full (risk)
- problem: A VMFS datastore near full blocks thin VMDK growth, snapshot growth and VM power-on (swap file). VMs pause with "no more space for virtual disk".
- signal: datastore free < 10% = warn, < 5% or < 200 MB = bad. More urgent when a VM on it runs on a snapshot (#4) or has thin disks. Capacity today states "vSphere free space is not in the export" and only shows array-written bytes. vCenter's `summary.freeSpace` is read but no rule uses it.
- data: EXISTING (vCenter `summary.capacity`, `summary.freeSpace`, inventory.go dsProps)
- verdict: "Datastore DS_PROD_07 has 3% free (41 GB). Thin disks or snapshots that grow will pause VMs on it, including app01."
- fix: Expand the LUN and datastore, Storage vMotion VMs off it, delete snapshots.
- source: https://knowledge.broadcom.com/external/article?articleNumber=318856

### 6. na-takeover (slow + risk)
- problem: An ONTAP node took over its partner (failure or maintenance). It now serves both nodes' LUNs, so data-processing latency rises on it. While it lasts there is no HA for either node.
- signal: LUN slow, its owning node is in takeover (or is the partner of a node taken over) within the window, and that node's headroom or CPU warn/bad. Ruled before `na-node`/`na-cpu-*`, which it explains. Risk form (no slowness): "node X has no HA partner now". The takeover is detected today (docs/definition-changes.md, incident signal), but no diagnosis cause names it.
- data: EXISTING (node takeover state already stored for definition changes; Harvest headroom)
- verdict: "ONTAP node cl1-02 took over cl1-01 at 02:14 and serves both nodes' LUNs. Its CPU is past its optimal point. There is no HA until giveback."
- fix: Fix the partner and give back. Keep each node of a pair under ~50% so takeover fits.
- source: https://docs.netapp.com/us-en/active-iq-unified-manager-912/performance-checker/task_respond_to_performance_incident_caused_by_ha_takeover.html ; https://kb.netapp.com/on-prem/ontap/OHW/OHW-KBs/Node_experience_high_latency_or_appears_unresponsive_after_taking_over_its_partner

### 7. host-ats-miscompare (slow + risk)
- problem: Under heavy array load the VMFS ATS heartbeat times out and is retried, and the host reads its own heartbeat as a miscompare. It drops the datastore ("lost access to volume"), and VMs hang for seconds.
- signal: ESXi syslog "ATS Miscompare detected between test and set HB images" for one of the VM's datastores: 1 in 24 h = warn, 3 or more or on 2+ hosts = bad. Separate from `path-dead-events` (paths stay up). Today only the resulting "lost access" line is caught, not why.
- data: EXISTING (ESXi syslog; add the phrase to the events filter)
- verdict: "Host esx12 logged 4 ATS heartbeat miscompares on DS01 today and dropped it each time. VMs on it hang for seconds."
- fix: Check array latency at those moments. Apply the array vendor's advice (ATS-for-heartbeat setting `VMFS3.UseATSForHBOnVMFS5`, firmware fix).
- source: https://knowledge.broadcom.com/external/article/326437/esxi-host-loses-connectivity-to-a-vmfs-d.html ; https://kb.netapp.com/data-mgmt/OTV/VSC_Kbs/VMware_Atomic_Test_and_Set_heartbeats_impact_connectivity_to_storage ; https://cormachogan.com/2015/04/17/heads-up-ats-miscompare-detected-between-test-and-set-hb-images/

### 8. host-sioc-unmanaged (slow)
- problem: SIOC sees latency on a datastore from a workload vSphere does not control (another vCenter, OpenShift, a physical host on the same array pool or group). SIOC then throttles this cluster's VMs, so they lose out to the outsider.
- signal: ESXi syslog vob `esx.problem.iorm.nonviworkload` for the VM's datastore in 24 h. SANset adds the cross-layer half: from the topology, name the other consumers of the same PowerMax SG/SRP, ONTAP aggregate or PowerFlex pool (OCP PVs, other vCenters) and the one whose IOPS rose (contention list). No existing cause reads SIOC.
- data: EXISTING (syslog + topology + contention)
- verdict: "SIOC on DS_DB01 is throttling this cluster's VMs because something outside vSphere loads the same pool: OpenShift cluster ocp2 PVs on SRP_1 (IOPS ×3)."
- fix: Separate the non-vSphere workload onto another pool or group, or turn SIOC off on datastores whose array pool is shared.
- source: https://knowledge.broadcom.com/external/article/323072/unmanaged-workload-is-detected-on-datast.html ; https://helpcenter.veeam.com/docs/mp/kb/esx.problem.iorm.nonviworkload.html

### 9. recurring-window (slow, "every night")
- problem: Backups, AV scans, snapshot schedules and batch jobs start at the same minute every day, so the same objects are slow in the same hour every night. The seasonal normal (anomaly.md) learns that hour as "normal" and stops flagging it.
- signal: For the VM's group, port or director: latency over `slow_ms` (or busy over its limit) in the same clock hour on ≥ 5 of the last 7 days, and below it in the hours around it. The rule names the hour band and the top 3 objects whose IOPS/MB/s rise at that hour on those days (contention ranking over the 7 days). Shown even when the anomaly score says "normal". Fingerprints say "now busy 01:00-04:00" per object but do not tie it to the victim.
- data: EXISTING (latency and busy series already stored; one 7-day `range` read per object at VM-page open, cached)
- verdict: "Slow 01:00-02:30 on 6 of the last 7 nights. In that hour backup proxy bkp01 and SG_SQL_DUMP triple their MB/s on the same array ports."
- fix: Stagger job start times, move backup traffic to other ports or directors, or cap it with a host I/O limit or QoS.
- source: https://knowledge.broadcom.com/external/article/394232/at-specific-times-daily-esxi-hosts-suffe.html ; https://kb.netapp.com/on-prem/ontap/Perf/Perf-KBs/Tape_NDMP_or_backup_jobs_can_cause_latency_or_utilization_due_to_too_few_disks

### 10. host-vm-storm (slow)
- problem: Many VMs on the same datastore or group do the same thing at once (scheduled AV scan, patch night, boot or logon storm). Each one is small, so "who is hurting" (top-5 single neighbours, 50 IOPS each) misses the crowd.
- signal: In one 5-min step, ≥ 20 VMs sharing the VM's datastore, group or pool each rise ≥ 2x their own normal. Together they account for ≥ 50% of the shared object's IOPS rise. Ruled before `pmax-group-load`/`na-lun-load`, which it explains. Names the count, the shared start minute and the top folders or name prefixes.
- data: EXISTING (`sanset_vm_read_iops`, `sanset_vm_write_iops`, topology VM→datastore→device)
- verdict: "142 VMs on SG_VDI_03 jumped together at 12:00 (each ×3, together 80% of the group's rise): a scheduled job such as an AV scan or patching."
- fix: Randomize scan and patch start times (AV "randomize scan start"), use AV offload/VDI mode, spread the VMs over more groups.
- source: https://knowledge.broadcom.com/external/article/177893/best-practice-for-client-scheduled-scans.html ; https://forum.eset.com/topic/239-staggering-eset-scheduled-scans/

### 11. host-io-shape (slow, explained)
- problem: The VM's latency rose because its own I/O changed shape, not because the SAN got worse. Examples: average I/O size went from 8 KB to 256 KB (backup, reindex, large sequential copy), or the mix flipped to writes. Bigger transfers take longer per I/O at every layer.
- signal: VM slow, VM IOPS not up (< 1.3x), average I/O size (kbps/iops) ≥ 4x its normal and ≥ 64 KB, or write share up ≥ 30 points. No component bad. Ruled before `host-guest`. Contention's `self` only looks at IOPS and MB/s growth, and `pmax-group` only adds "large I/O" at group level.
- data: EXISTING (`sanset_vm_read_kbps`, `sanset_vm_write_kbps`, `sanset_vm_read_iops`, `sanset_vm_write_iops`)
- verdict: "VM app01's I/O size went from 8 KB to 240 KB at 22:00 (IOPS flat). Its 12 ms is the time to move larger blocks, and no SAN part is at fault."
- fix: None on the SAN if expected (backup or batch). Otherwise ask the app owner what started, or move the job out of business hours.
- source: https://community.hpe.com/t5/around-the-storage-block/busting-the-myth-of-storage-block-size/ba-p/6995434 ; https://community.hpe.com/t5/around-the-storage-block/an-explanation-of-iops-and-latency/ba-p/6986617

### 12. host-ds-extents (risk)
- problem: A VMFS datastore spans several LUNs (extents). If one extent goes offline (lost path, array pool full), VMs and hostd on the whole datastore hang. Extents on different arrays double the exposure.
- signal: datastore with > 1 extent = note; extents on different arrays or pools = warn; an extent on a pool that is ≥ 90% full or with dead paths = bad. Maintenance impact counts the datastore's LUNs but does not flag spanning as a design risk.
- data: EXISTING (vCenter datastore `info` VMFS extents, inventory.go)
- verdict: "Datastore DS_OLD_02 spans 3 LUNs on 2 arrays (0457, 0612). Losing any one of them takes the whole datastore, and VM app01 with it."
- fix: Storage vMotion the VMs to a single-LUN datastore and retire the spanned one.
- source: https://knowledge.broadcom.com/external/article/323044/vmfs-extent-offline-causing-vms-and-host.html ; https://knowledge.broadcom.com/external/article/433984/multiple-virtual-machines-are-inaccessib.html

## Rejected
- I/O size or read/write mix change as an object list: already in fingerprints (docs/fingerprints.md). Only the VM-page cause (#11) is new.
- Time-of-day saturation of ports and directors: headroom uses the busiest daily p95 (headroom.md), and anomaly.md compares against the same hour of the week. Only the recurrence verdict (#9) is new.
- Latency vs queue depth (Little's law): outstanding I/O, IOPS and ECT per path are already read (path-latency.md "I/Os piling up"); host-queue and host-lun-qdepth cover the VM and LUN queues. A consistency check would mostly find Aria roll-up artefacts, so it is too noisy.
- Too many VMs per datastore / DSNRO: the symptom (device queue full) is `host-lun-qdepth`. A VM count alone has no agreed threshold, so it is too noisy.
- Thin pool overcommit as a ratio: already shown (SRP Subscribed; ONTAP "too small"). The impact is in #1 to #3.
- Firmware/driver interop: interop.md, hba_mixed_cluster/ucs.
- Single point of failure on a path (one director, one FI, one fabric): checks host_one_fabric, hba_one_director, vm_one_fabric, failure-pairs.md.
- Clock skew: production-risks.md (newest-sample age, leader clock). Switch clock: switch-health.md.
- Stale metrics masking problems: freshness.md (data age with source lag), `sanset_aria_adapter_collecting`, gaps.md.
- Array port imbalance across hosts: port-one-of-n, array_port_fan_in, mp_paths_uneven, fi-pc-imbalance. A rebalance plan is already on the 12-10 list.
- Runway and rising-error predictions: capacity.md runway, headroom "limit in days", optics.md trend, decay.md.
- "Device performance has deteriorated" ESXi log line: it only restates latency that Aria already gives, so it adds nothing.
- SCSI aborts (ABTS): read per path from SAN Analytics (`sanset_mds_path_errors_total`) and shown on Path latency.
- VMFS6 auto-UNMAP / guest UNMAP storms: no stored counter shows UNMAP rate (Aria and Unisphere categories read have none), so it is not observable without a new call.
- PowerFlex reservation conflicts (IO_FAULT_RESERVATION_CONFLICT): a PowerFlex team topic.
