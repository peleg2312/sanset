# vmware team: new "why is this VM slow / at risk" causes (vSphere 7/8/9)

Checked against existing-causes.md, docs/checks.md, docs/events.md, internal/events (filter and kinds),
internal/sources/vcenter (inventory.go, perf.go, collector.go) and internal/sources/aria (collector.go) on 2026-12-12.

Two facts from the repo change the cost of most ideas below:
- vCenter direct already fetches `config.hardware.device` whole (inventory.go:31). That answer already holds each
  disk's backing file name and `parent` chain (snapshots), `storageIOAllocation` (IOPS limit, shares), `thinProvisioned`,
  `sharing` (multi-writer), and the controller class (PVSCSI or LSI). `setDevices` keeps only file, datastore and RDM.
  Datastore `summary.freeSpace` is read too (inventory.go:702) but goes nowhere. So these are SAME-CALL at zero extra
  bytes: parse, keep, export.
- Syslog already takes in every `Failed: H:` and `Valid sense data` line (events/client.go EventsFilter). Those lines
  become kind `KSense`, but no cause reads `KSense`. Today only D:0x28 (`host-queue-full`), dead paths, APD, PDL and
  lost access drive a verdict. Adding filter words costs nothing at the sources (syslog is pushed).

---

## 1. host-vm-snapshot: slow (risk variant: host-vm-snapshot-old)
- problem: The VM runs on a snapshot delta disk (or a chain of them). Every read may walk the chain, writes allocate in
  a growing sparse file, and removing the snapshot later stuns the VM. Backup tools often leave snapshots behind.
- signal: any VM disk whose backing file matches `-\d{6}\.vmdk` or has a non-null `backing.parent`. Chain depth is the
  number of parents. Slow: the VM is slow, its array object is normal (or `host-over-group` fires), and a disk is on a
  delta. Bad at depth 3 or more, or snapshot space 25 % of provisioned or more (Aria `diskspace|snapshot`).
  Risk (old): the same delta file name first seen 72 h ago or more (use the topology's existing "first seen", so no age
  call is needed), or depth 32 or more (the hard limit). This differs from `pmax-group` "snapshots", which means
  array SnapVX, not VMware deltas.
- data: SAME-CALL. vCenter `config.hardware.device` (already returned) gives `VirtualDisk.backing.fileName` and
  `.parent`. Aria `diskspace|snapshot` (GB) is one more key in the existing VM stats query, giving 1 series per VM.
  Optional: `runtime.consolidationNeeded` adds one property path to the VM property collector. It sends changes only,
  so the cost is negligible. Sites on kuparashit alone need a vmdk path field in the export (ask).
- verdict: "VM app-db01 runs on a snapshot: 3 delta disks, 410 GB, the oldest seen 9 days ago. Every write goes to the
  delta file; delete or consolidate the snapshots."
- fix: Ask the backup or app owner, then delete the snapshots (Delete All) or Consolidate. Do it at a quiet time,
  because consolidation stuns the VM. Keep at most 2–3 snapshots and none older than 72 h.
- source: https://knowledge.broadcom.com/external/article/318825/best-practices-for-using-vmware-snapshots.html ,
  https://knowledge.broadcom.com/external/article/304570/high-costop-cstp-values-seen-during-virt.html ,
  https://knowledge.broadcom.com/external/article/434690/disk-consolidation-needed-warnings-appea.html ,
  Aria VM metrics (diskspace|snapshot): https://docs.vmware.com/en/VMware-Aria-Operations/8.18/Using-Operations/GUID-1322F5A4-DA1D-481F-BBEA-99B228E96AF2.html

## 2. host-scsi-aborts: slow
- problem: ESXi aborts or resets commands to the VM's device (I/O took too long). The guest sees freezes of
  seconds and retries ("The IO operation at logical block address was retried"). The 5-minute averages often look
  only moderately high.
- signal: in the last hour, 5 or more `failed H:0x5` (abort) or `H:0x8` (reset), "Cancelled from device layer",
  "Power-on Reset occurred on naa…", or "state in doubt", on one of the VM's devices on its host. Where the aborts
  land names the culprit. On one device with other devices on the same HBA clean: that LUN or the array side. On
  every device behind one vmhba: the HBA, its driver or firmware, or its fabric lane. On all HBAs: the host. Ruled
  after `host-queue-full` (D:0x28) and `path-dead-events` (dead paths), which it is not.
- data: EXISTING (syslog `KSense` lines with H:0x5 or H:0x8 are already stored in VictoriaLogs). Add "state in doubt"
  and "Power-on Reset" to EventsFilter; this puts no load on any source. For sites without syslog: SAME-CALL Aria
  `virtualDisk|commandsAborted_summation` and `virtualDisk|busResets_summation` (bad when above 0 in 2 of the last
  3 buckets). That is 2 more keys in the existing VM stats query.
- verdict: "ESXi aborted 37 commands to naa.6000…1a2b in the last hour (only this LUN, only on esx-r07-15). I/O to it
  hangs until timeout; look at this LUN on PowerMax 0457."
- fix: One LUN: open an array case with the naa and the array serial. One vmhba: check the driver and firmware
  against the compatibility guide (nfnic, lpfc, qlnativefc) and check the switch port. Sustained aborts are never
  normal.
- source: https://knowledge.broadcom.com/external/article/446792/high-storage-latency-and-scsi-io-aborts.html ,
  https://knowledge.broadcom.com/external/article/447206/oracle-rac-node-eviction-on-esxi-due-to.html ,
  https://knowledge.broadcom.com/external/article/448229/windows-event-alert-the-io-operation-at.html

## 3. host-thinprov-space: risk (slow when hit)
- problem: The thin LUN's backing pool on the array is near or out of space. ESXi gets a soft-threshold warning,
  then "space allocation failed". VMs freeze, and snapshot consolidations hang.
- signal: sense `0x6 0x38 0x7` (THIN PROVISIONING SOFT THRESHOLD REACHED) on the VM's device in 24 h gives risk.
  `P:0x8` or sense `0x7 0x27 0x7` (out of space, write protect) gives bad: the VM is stopped or will be. This covers
  every array type from the host side. ONTAP's own `na-ems-space` covers only ONTAP and only when Harvest EMS is read.
- data: EXISTING (lines with "Valid sense data" are already ingested). Add "thinprov" / "THINPROV_ATQUOTA" to the
  filter.
- verdict: "The array reports the pool behind naa.6000…77 out of space (ESXi esx-r02-04, 14:02). VMs on datastore
  DS-PMAX-12 can freeze on any new write."
- fix: Grow the pool or SRP on the array, or free space (old snapshots, dead VMs, UNMAP). Do not delete files on the
  datastore without a backup.
- source: https://knowledge.broadcom.com/external/article/391999/vms-freeze-due-to-out-of-space-issue-wit.html ,
  https://knowledge.broadcom.com/external/article/407220/various-vms-freezing-primarily-during-sn.html ,
  https://knowledge.broadcom.com/external/article/343252/space-utilization-on-thinprovisioned-dev.html

## 4. host-vm-iops-limit: slow
- problem: A VM disk has an IOPS limit (set by API or PowerCLI, or left over from vSphere 7). ESXi holds the I/O in
  its own queue, so the VM sees high latency while the array is idle. The vSphere 8 client no longer shows
  per-disk limits, so admins cannot see it. The gameday "queue-jam" teaches exactly this, but no cause names it.
- signal: `storageIOAllocation.limit` above 0 on a disk of the VM, and the VM's IOPS (`sanset_vm_read_iops` plus write)
  at 90 % or more of the summed limits of its disks in 2 of the last 3 buckets, with VM latency bad and the array
  normal. It replaces the vaguer `host-queue` when it fires.
- data: SAME-CALL. `VirtualDisk.storageIOAllocation.limit` and `.shares` are already in the `config.hardware.device`
  answer.
- verdict: "app-web03's disk scsi0:1 is capped at 500 IOPS in vCenter and runs at 498. ESXi holds its I/O back; the
  array is idle."
- fix: Remove or raise the limit (PowerCLI `Set-VMResourceConfiguration -DiskLimitIOPerSecond -1`, or a storage
  policy).
- source: https://williamlam.com/2023/06/vsphere-ui-behavior-change-for-vm-disk-i-o-shares-limits-in-vsphere-8-x.html ,
  https://knowledge.broadcom.com/external/article/414103/iops-limits-visible-in-thirdparty-report.html ,
  https://developer.broadcom.com/xapis/virtual-infrastructure-json-api/8.0.3/data-structures/StorageIOAllocationInfo/

## 5. host-vm-swap: slow
- problem: The host is short of memory, or the VM has a memory limit. ESXi swaps the VM's memory to its .vswp file on
  the datastore, so the guest stalls on disk reads of its own RAM. This looks like "slow storage" from inside the
  guest.
- signal: Aria `mem|swapinRate_average` at 1 MB/s or more, or `cpu|swapwaitPct` at 2 % or more, in 2 of the last 3
  buckets. Context: `sanset_vm_mem_balloon_mb` above 0 means the host is under memory pressure. Today only
  `host-cpu` (ready) covers the guest side; memory is not a cause at all.
- data: EXISTING (vCenter direct already stores `sanset_vm_mem_swapped_mb` and `_balloon_mb`; swapped MB rising from
  one bucket to the next is a weaker rule usable now). SAME-CALL: Aria `mem|swapinRate_average` and `cpu|swapwaitPct`
  are 2 keys in the existing VM query, and vCenter `mem.swapinRate.average` is one more counter id in the same
  QueryPerf.
- verdict: "app-erp02 waits for its own memory: ESXi swaps it from disk at 6 MB/s (swap wait 9 %). The host
  esx-r11-02 is short of RAM, or the VM has a memory limit."
- fix: Remove the VM's memory limit or reservation mismatch, vMotion it to a host with free RAM, or add RAM. Check
  the balloon value of the host's other VMs.
- source: https://docs.vmware.com/en/VMware-vSphere/8.0/vsphere-monitoring-performance/GUID-6DEE1DAB-50E2-4906-9564-2F5B02876A5A.html ,
  https://knowledge.broadcom.com/external/article/326270/ ,
  Aria keys (mem|swapinRate_average, cpu|swapwaitPct): https://docs.vmware.com/en/VMware-Aria-Operations/8.18/Using-Operations/GUID-1322F5A4-DA1D-481F-BBEA-99B228E96AF2.html

## 6. host-vmfs-heartbeat: risk (slow while it lasts)
- problem: VMFS heartbeat I/O fails or times out: "ATS Miscompare detected between test and set HB images", sense
  `0xe 0x1d 0x0` on Cmd 0x89, or `esx.problem.vmfs.heartbeat.timedout`. The host drops and regains the datastore
  ("Lost access to volume" then "recovered"), and VMs hang for seconds. On ESXi 8 the ATS heartbeat is on by
  default, and some arrays answer false miscompares under load.
- signal: in 24 h, any ATS miscompare, or 3 or more heartbeat timeouts or recoveries, on a datastore the VM uses, with
  no dead path in the same minute. This separates it from `path-dead-events`: the paths are fine, but the lock or
  heartbeat I/O fails.
- data: EXISTING (the 0xe 0x1d sense line is already ingested). Add "ATS Miscompare", "heartbeat" and
  "HB at offset" to the filter.
- verdict: "Datastore DS-NTAP-07 lost and regained access 6 times today on 4 hosts after ATS heartbeat miscompares;
  the paths stayed up. VMs on it froze for seconds each time."
- fix: Ask the array vendor. Where they approve (IBM SVC requires it), set `/VMFS3/UseATSForHBOnVMFS5` to 0 on every
  host that shares the datastore (no reboot needed). Otherwise check array latency at those times.
- source: https://knowledge.broadcom.com/external/article/326437/esxi-host-loses-connectivity-to-a-vmfs-d.html ,
  https://knowledge.broadcom.com/external/article/439361/frequent-vmfs-heartbeat-recovered-events.html ,
  https://knowledge.broadcom.com/external/article/450487/high-storage-latency-and-ats-miscompare.html

## 7. host-unmap-storm: slow
- problem: ESXi (VMFS6 auto-reclaim, or a guest's trim passed through) sends more UNMAP (0x42) than the array
  handles. Other I/O slows, UNMAPs get aborted, and in the worst case the host PSODs.
- signal: 10 or more failed or aborted lines with opcode `0x42` in an hour on the VM's device (syslog), with latency
  "deteriorated" lines on the same device. NetApp: `lun_unmap_reqs` at 30 % or more of the LUN's ops and the LUN
  slow. Ruled before `pmax-group` and `na-lun`, which only say "the LUN alone is slow".
- data: EXISTING (Cmd 0x42 failures are already in the `Failed: H:` lines; 0x42 is not in the Noise list).
  SAME-CALL for ONTAP: the `unmap_reqs` counter in the trimmed Harvest LUN template, or the ontaprest lun call. It is
  one more field (Harvest exports `lun_unmap_reqs`).
- verdict: "ESXi floods naa.6000…c3 with space reclaim (UNMAP): 240 cancelled in the last hour on esx-r03-09. Reclaim
  competes with app-db07's writes."
- fix: Set the datastore's space reclamation to fixed at a low rate, or to priority none, during business hours (KB
  391805). Check the array's UNMAP guidance and the driver and firmware.
- source: https://knowledge.broadcom.com/external/article/405254/esxi-host-psod-triggered-on-excessive-un.html ,
  https://knowledge.broadcom.com/external/article/391805/how-to-throttle-the-unmap-requests-on-da.html ,
  https://netapp.github.io/harvest/26.02/ontap-metrics

## 8. host-vm-costop: slow
- problem: The VM has more vCPUs than it can get scheduled together. Its vCPUs are held (co-stop) so they stay in
  step, and I/O completions and app threads wait. Snapshot operations make it worse.
- signal: Aria `cpu|costopPct` at 3 % or more (per-VM average) in 2 of the last 3 buckets, with CPU ready under the
  `host-cpu` limit. Today `host-cpu` reads ready only, so a wide VM with low ready but high co-stop gets
  "host or guest".
- data: SAME-CALL: Aria `cpu|costopPct` (on by default), 1 key in the existing VM query. With vCenter direct:
  `cpu.costop.summation`, one counter id in the same QueryPerf.
- verdict: "app-sql04 (16 vCPU) loses 7 % of its time to co-stop on esx-r05-01: it has more vCPUs than the host can run
  at once."
- fix: Cut the vCPUs to what the VM uses, or move it to a host with more free cores. Remove old snapshots (they raise
  co-stop).
- source: https://knowledge.broadcom.com/external/article/326296/determining-if-multiple-virtual-cpus-are.html ,
  https://knowledge.broadcom.com/external/article/304570/high-costop-cstp-values-seen-during-virt.html

## 9. host-sioc-throttle: slow
- problem: Storage I/O Control is on for the datastore. When datastore latency passes its threshold, SIOC cuts every
  host's device queue depth for that LUN, so I/O waits in ESXi (KAVG/QAVG), split by shares. An "unmanaged workload"
  (another cluster or a non-vSphere host on the same LUN) makes SIOC throttle the VMs harder.
- signal: the datastore has SIOC enabled, and the host's current device queue depth (`disk|maxQueueDepth_average`) is
  under the configured LUN queue depth (kuparashit or `sanset_esx_lun_queue_depth`), with QAVG at 2 ms or more. Or a
  vob `esx.problem.iorm.nonviworkload` on the datastore in 24 h. This differs from `host-lun-qdepth`: the configured
  depth is fine, and SIOC lowers it at run time.
- data: NEW-CALL light: one more property path, `iormConfiguration`, in the existing datastore property collector.
  It sends changes only, about 0 bytes per cycle after the first read. EXISTING: queue depth (hourly today; a 5-minute
  read of the same key is SAME-CALL). Add "iorm" to the syslog filter.
- verdict: "Storage I/O Control is throttling DS-PMAX-03: esx-r07-15's queue to it cut from 64 to 12, I/O waits 9 ms in
  ESXi. Other VMs on the datastore have more shares."
- fix: Find the busy VM on the datastore (shares and limits), check for an unmanaged workload on the LUN, or raise the
  congestion threshold. Do not turn SIOC off without checking the array.
- source: https://knowledge.broadcom.com/external/article/311249/troubleshooting-storage-io-control.html ,
  https://docs.vmware.com/en/VMware-vSphere/8.0/vsphere-resource-management/GUID-7686FEC3-1FAC-4DA7-B698-B808C44E5E96.html ,
  https://knowledge.broadcom.com/external/article/323063/setting-the-congestion-threshold-value-f.html

## 10. host-vm-vscsi-queue: slow (makes `host-queue` exact)
- problem: Busy disks sit on an LSI Logic controller (device queue 32, adapter 128), or on one PVSCSI controller with
  default queues (64 per disk, 254 per adapter). The guest queues I/O before ESXi ever sees it.
- signal: `sanset_vm_outstanding_io` per disk at 90 % or more of its controller's per-disk depth (LSI 32, PVSCSI 64),
  or the sum on one controller at 90 % of the adapter depth, with the array normal. It names the controller type and
  the disks sharing it. `host-queue` today says only "queues more than its disks take".
- data: SAME-CALL. The controller class (ParaVirtualSCSIController or VirtualLsiLogicSASController) is already
  switched on in `setDevices`; keep the class name, not just "scsi".
- verdict: "app-ora01's 4 busy disks share one LSI Logic SAS controller (32 I/Os per disk): 31 waiting per disk inside
  the guest. Move them to PVSCSI controllers."
- fix: Use PVSCSI and spread busy disks across up to 4 controllers. For heavy I/O raise the PVSCSI queues
  (RequestRingPages=32, MaxQueueDepth=254) and the HBA LUN queue to match.
- source: https://knowledge.broadcom.com/external/article/343323/largescale-workloads-with-intensive-io-p.html ,
  https://knowledge.broadcom.com/external/article/431220/high-workload-windows-vms-report-pvscsia.html

## 11. host-datastore-full: risk
- problem: A VMFS datastore nearly full. Thin disks and snapshot deltas grow until the datastore fills, and then the
  VM stops ("There is no more space for virtual disk"). VMs with snapshots fill it fastest.
- signal: datastore free under 5 % (or under 10 % with a VM on it running on snapshots, from candidate 1) and a VM on
  it with thin disks or deltas. The array-side rules miss it: the LUN can be thick and healthy while VMFS is full.
- data: EXISTING. vCenter direct already reads datastore `summary.freeSpace` (inventory.go:702); it is just not
  exported or stored. SAME-CALL: `backing.thinProvisioned` from `config.hardware.device`.
- verdict: "Datastore DS-NTAP-11 is 97 % full (60 GB left) and app-file02 has 3 thin disks and a snapshot on it. When
  it fills, the VM stops."
- fix: Storage vMotion VMs away, delete old snapshots, or grow the LUN and VMFS.
- source: https://knowledge.broadcom.com/external/article?articleNumber=318352 ,
  https://knowledge.broadcom.com/external/article/433984/multiple-virtual-machines-are-inaccessib.html

## 12. host-alua-flap: slow
- problem: The array keeps changing ALUA states (controller failover, LUN trespass, NetApp or PowerMax non-disruptive
  operations gone wrong). ESXi gets "asymmetric access state changed" and "in transition" and retries; I/O stalls
  without any path going dead.
- signal: 10 or more sense `0x6 0x2a 0x6` (state changed) or `0x2 0x4 0xa` (transition) in an hour on the VM's device,
  no dead path. This differs from `na-indirect`, which is steady I/O on the wrong node, and from `path-dead-events`.
- data: EXISTING (lines with "Valid sense data" are already ingested).
- verdict: "naa.600a…19's paths changed owner 42 times in the last hour (ALUA state changes from the array). Each
  change pauses I/O."
- fix: Ask the storage team for controller failovers or LIF moves at those times. Check the SATP and PSP rule for the
  array (mp_satp check) and that no host forces trespass (ANO paths in use).
- source: https://knowledge.broadcom.com/external/article/390956/storage-keep-asymmetric-access-state-cha.html ,
  https://knowledge.broadcom.com/external/article/345174 ,
  https://knowledge.broadcom.com/external/article/323089/trespassing-of-luns-on-the-array-when-us.html

## 13. host-latency-spike-log: slow (spikes under the 5-minute average)
- problem: The device latency doubles or more for seconds. 5-minute averages, and even 20-second peaks, can
  smooth it, but the guest feels it. vmkernel logs "performance has deteriorated. I/O latency increased from average
  value of X microseconds to Y".
- signal: 3 or more such lines in an hour on the VM's device with Y at 50 ms or more. This is used as a precise
  corroboration that names the device and time when the metric rules show only "warn". No existing cause reads
  sub-sample spikes.
- data: EXISTING source (syslog). Add "performance has deteriorated" to the filter.
- verdict: "naa.6000…8f spiked from 0.9 ms to 412 ms 5 times in the last hour (ESXi log), hidden in the 5-minute
  averages."
- fix: Look at the array and fabric at the logged times (the VM page links them).
- source: https://knowledge.broadcom.com/external/article/318927/performance-has-deteriorated-messages-in.html

## 14. host-reservation-conflict: slow / risk
- problem: SCSI-2 or persistent reservation conflicts (D:0x18) on a LUN. A host or a cluster node holds a
  reservation, and other hosts retry. VMs hang, and the datastore can go inaccessible. This is common after a
  PowerPath or MSCS misconfiguration, or with a non-ATS array.
- signal: 10 or more `D:0x18` in an hour on a device the VM uses, and the device is NOT a shared RDM of a cluster
  (excluded when any VM controller has `sharedBus` physical or a disk has `sharing` multiWriter on that device, because
  WSFC conflicts are expected there).
- data: EXISTING (D:0x18 lines are already ingested). SAME-CALL for the exclusion (`sharedBus` and `sharing` are in
  `config.hardware.device`).
- verdict: "naa.6000…2d returns reservation conflicts to esx-r09-03 (58 in the last hour); another host holds a SCSI
  reservation on it."
- fix: Find the holder (`esxcli storage core device` reservation info, array logs), and check the multipath plugin and
  ATS support for the array.
- source: https://knowledge.broadcom.com/external/article/323126/resolving-scsi-reservation-conflicts.html ,
  https://knowledge.broadcom.com/external/article/416798/vms-become-hung-and-datastores-become-in.html ,
  https://knowledge.broadcom.com/external/article/444265/datastore-visibility-inconsistency-acros.html

---

## Rejected
- vMotion load: goes over the vMotion network, not the SAN. Storage vMotion and clones are already `pmax-xcopy`.
- Disk shares alone: they act only under SIOC contention (folded into 9).
- Latency sensitivity "High": it is a CPU scheduling setting and does not slow storage. Not worth a cause.
- NUMA placement: not a storage cause; needs per-VM NUMA stats that are not cheap.
- HBA driver or firmware bugs (lpfc, qlnativefc, nfnic): already `hba_mixed_cluster`, `hba_mixed_ucs` and the
  interop packs. The symptoms land in 2 (aborts).
- Snapshot stun times: they are only in each VM's vmware.log, which is not sent to syslog by default. Not observable.
- Consolidation-needed as its own cause: folded into 1 (same delta disks, one property path).
- VAAI off (XCOPY or ATS unsupported, so the host copies): needs an `esxcli` VAAI status per device, which
  kuparashit does not export (ask). Low value next to `pmax-xcopy`.
- Path thrashing on active/passive arrays: PowerMax and ONTAP are active/active or ALUA; covered by 12.
- Host-level `disk|busResets` and `commandsAborted`: duplicate 2, and they cost per-device series on 2,540 hosts.
- Memory compression (`mem|compressed`): a weak signal; swap-in rate (5) is what hurts.
- ILLEGAL REQUEST noise (0x85, 0x4d, 0x1a): already filtered as noise; harmless.

## Open questions for the site
- Does Aria on site have `cpu|costopPct`, `cpu|swapwaitPct` and `diskspace|snapshot` enabled? (The docs say on by
  default; `cpu|costop_summation` and `mem|vmmemctl_average` are off by default.)
- Do the kuparashit VM exports carry vmdk file names and IOPS limits? If not, candidates 1, 4, 10, 11 and 14 need
  vCenter direct.
- Do per-disk IOPS limits set by SPBM storage policies (IO filter) show in `storageIOAllocation.limit`? Unconfirmed.
