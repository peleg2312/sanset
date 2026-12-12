# OpenShift storage: new "why is this PV slow / at risk" causes (team ocp)

What SANset reads today (docs/openshift.md, internal/sources/ocp): hourly lists of PVs (spec.csi, capacity,
claimRef, phase), pods (spec.volumes claims, status.phase only), nodes (addresses + `csi.volume.kubernetes.io/nodeid`
annotation), storage classes (provisioner, parameters); 5-min `persistentvolumes?limit=1`; optional Thanos every
15 min: `kubelet_volume_stats_used_bytes` / `_capacity_bytes` -> `sanset_pvc_used_bytes` / `sanset_pvc_capacity_bytes`.
Existing OCP checks: `pv_unbound`, `volume_two_owners`, PVC nearly-full / big-and-empty. No `ocp-*` cause codes exist
(grep of internal/ finds only sansim scenarios named ocp-*). No VolumeAttachment, CSINode, events, node taints,
node.status.volumesAttached, pod nodeName/containerStatuses, or node-exporter disk metrics are read.

Key enabler for 1-3: OpenShift's own node-exporter already exports, per node, `node_disk_info{device,wwn,path}`
(udev ID_WWN / ID_PATH) and `node_disk_device_mapper_info{device,name,uuid}` (DM_UUID = `mpath-<wwid>`), plus
`node_disk_*_time_seconds_total`. SANset already talks to the same Thanos querier. ID_PATH names the FC target WWPN
(`...-fc-0x<wwpn>-lun-N`) or the iSCSI portal (`ip-<addr>:3260-iscsi-<iqn>-lun-N`). So the node-side path list and
node-side latency per PV device are one PromQL query away. Check on site: OCP node-exporter must see /run/udev
(wwn/path labels empty otherwise); native NVMe multipath hides per-path devices, so NVMe/TCP path counts are not
visible this way (only the namespace's latency is).

---

## 1. ocp-node-over-device (slow)
- problem: The PV is slow on the node but its PowerMax group / ONTAP LUN / PowerFlex volume is fine: time is lost in the node's multipath/HBA/iSCSI/NIC or the fabric (the OCP twin of `host-over-group`).
- signal: node-side await of the PV's dm (or nvme) device = rate(read_time+write_time)/rate(reads+writes) over 5 min >= 10 ms AND >= 3x the array object's latency (Unisphere SG / Harvest LUN or namespace / PowerFlex volume) AND >= 20 IOPS. Different from existing causes: those only see ESXi-side numbers (Aria/kuparashit); bare-metal or RDM OCP nodes have no ESXi view of the PV at all today.
- data: NEW-CALL (cheap): one Thanos instant query per cluster every 5 min, `node_disk_device_mapper_info{uuid=~"mpath-.*"}` join rate(`node_disk_{read,write}_time_seconds_total`, `..._completed_total`) on dm-* (and nvme*n*): ~1 series per attached PV per node (~3k per cluster, ~300 KB). Or on demand only for the PV/VM page, through the source queue (singleflight, 30 s cache).
- verdict: "PV pvc-x on node worker-12 waits 18 ms; its PowerMax group answers in 0.6 ms. The time is lost between node worker-12 and the array (multipath, HBA or fabric)."
- fix: Check that node's paths (`multipath -ll`), HBA/NIC errors, then the fabric ports of that node (fabric page).
- source: https://github.com/prometheus/node_exporter/blob/master/collector/diskstats_linux.go ; https://docs.redhat.com/en/documentation/Red_Hat_Enterprise_Linux/8/html/configuring_device_mapper_multipath/troubleshooting-dm-multipath

## 2. ocp-path-lost (risk; slow when the survivors are busy)
- problem: A node lost some paths to a PV's LUN (FC path down, iSCSI session dropped to one LIF/port) and runs on the rest; the next failure takes the PV offline.
- signal: per node and WWN, count of sd* in `node_disk_info{wwn}` < the count the same array's LUNs have on the node's peers (cluster mode, usually 4 or 8), or a target WWPN / iSCSI portal from ID_PATH present on peers and missing on this node, for >= 15 min. Distinct from `path-dead-events` (ESXi syslog only) and `host-psp-not-rr` (ESXi policy). For iSCSI, Trident's self-healing retries every 5 min and logs out stale sessions after 7 min, so a gap > 15 min means self-healing could not fix it.
- data: NEW-CALL: Thanos `count by (instance,wwn,path)(node_disk_info{wwn=~"0x6000097.*|0x600a0980.*"})` hourly (~4 paths x attached PVs; ~10-15k series per cluster, ~2 MB). Target WWPN joins to MDS ports SANset already reads.
- verdict: "Node worker-12 reaches device 00A1F (pvc-x) on 2 of 4 paths; target port 50:00:09:73:...:05 is missing. Another failure takes the PV offline."
- fix: Find the missing target port/portal (MDS zoning, cable, LIF down); on iSCSI `iscsiadm -m session` and rescan; for Trident check `iscsiSelfHealingInterval` is not 0.
- source: https://docs.netapp.com/us-en/trident/trident-use/worker-node-prep.html (iSCSI self-healing) ; https://dell.github.io/csm-docs/docs/getting-started/installation/openshift/powermax/prerequisite

## 3. ocp-no-multipath (risk)
- problem: multipathd is not running or `find_multipaths` is not `no` on a node, so a PV's LUN is used through a single sd device even though several paths exist (no failover, no load sharing). Both Dell CSM and Trident require DM-MPIO with `find_multipaths no` on RHCOS via MachineConfig; it is easy to miss on a new MachineConfigPool.
- signal: a WWN with >= 2 sd devices in `node_disk_info` on the node and no `node_disk_device_mapper_info{uuid="mpath-<wwid>"}` for it; or a node with PV pods and zero mpath devices while its peers have them. Not covered: SANset's multipath checks are ESXi only.
- data: NEW-CALL: same query as #2 plus `node_disk_device_mapper_info{uuid=~"mpath-.*"}` (hourly).
- verdict: "Node worker-31 uses device 00A1F (pvc-x) without multipath (one sd device of 4). A path failure or array port maintenance stops this PV."
- fix: Apply the vendor multipath MachineConfig (`99-workers-multipath-conf`, enable multipathd) to that node's pool; drain and reboot node by node.
- source: https://dell.github.io/csm-docs/docs/getting-started/installation/openshift/powermax/prerequisite ; https://docs.netapp.com/us-en/trident/trident-use/worker-node-prep.html

## 4. ocp-storage-op-failing (risk)
- problem: Volume attach or mount keeps failing on a node (CSI driver or array answer), so pods using SAN PVs cannot start or move there; OpenShift's built-in `PodStartupStorageOperationsFailing` fires on the same signal.
- signal: per node + volume_plugin: increase(`storage_operation_duration_seconds_count{status!="success",operation_name=~"volume_attach|volume_mount"}`[15m]) > 0 and no success in the same window. Also take Thanos `ALERTS{alertstate="firing",alertname=~"PodStartupStorageOperationsFailing|KubePersistentVolumeErrors|KubePersistentVolumeInodesFillingUp"}` as-is (one query, tiny). Not covered: nothing in SANset sees kubelet/controller operations.
- data: NEW-CALL: 2 Thanos instant queries per cluster every 15 min (tens of series).
- verdict: "Mounts of csi-powermax volumes fail on node worker-12 (6 failures in 15 min, none succeeded). Pods using PowerMax PVs cannot start there."
- fix: `oc describe pod` / events on that node; check the CSI node pod logs and host registration (initiator group) on the array.
- source: https://github.com/openshift/cluster-storage-operator/blob/master/manifests/12_prometheusrules.yaml ; https://access.redhat.com/node/7122565 ; https://access.redhat.com/node/7024811

## 5. ocp-attach-stale (risk)
- problem: A PV is still attached (masked, mapped) to a node where no pod uses it, often after a node failure or a failed detach; the pod cannot start on its new node (Multi-Attach error), and on vSphere a VM snapshot of the node blocks the detach.
- signal: node.status.volumesAttached lists `kubernetes.io/csi/<driver>^<handle>` on node A while no Running/Pending pod on node A mounts the claim, for > 30 min; or the same RWO handle attached on 2 nodes; or volumesInUse on a NotReady node. Separate from `pv_unbound` (PV phase) and `volume_two_owners` (two PVs, not two nodes).
- data: SAME-CALL: `status.volumesAttached`, `status.volumesInUse`, `status.conditions` in the hourly `/api/v1/nodes` list; `spec.nodeName` in the hourly `/api/v1/pods` list.
- verdict: "PV pvc-x (device 00A1F) is still attached to node worker-07 though its pod runs elsewhere. Moving the pod can fail with Multi-Attach."
- fix: Find the VolumeAttachment, check the CSI controller logs; for a dead node use the `node.kubernetes.io/out-of-service` taint (Trident `enableForceDetach`); on vSphere remove node VM snapshots.
- source: https://access.redhat.com/node/3568581 ; https://access.redhat.com/solutions/7074021 ; https://access.redhat.com/solutions/6906821 ; https://docs.netapp.com/us-en/trident/trident-reco/force-detach.html ; https://docs.redhat.com/en/documentation/openshift_container_platform/4.21/html/storage/ephemeral-storage-csi-vol-detach-non-graceful-shutdown

## 6. ocp-csi-node-down (risk)
- problem: The CSI node plugin (powermax-node, vxflexos-node, trident-node-linux) is not Ready or crash-looping on a node, or the driver is gone from the node's registration: running I/O goes on, but no PV can mount, unmount or expand on that node, and drains hang.
- signal: node hosts pods with PVs of driver D, and either D is missing from the node's `csi.volume.kubernetes.io/nodeid` annotation (already read) or the D node-plugin pod on that node is not Ready / restartCount grew by >= 3 in the hour. Also count nodes per cluster where D is missing (all nodes = controller/operator problem, e.g. Dell KB 000335617, KB 000291125).
- data: EXISTING (nodeid annotation) + SAME-CALL: pods `spec.nodeName`, `status.containerStatuses[].ready/restartCount/state.waiting.reason` in the hourly pods list.
- verdict: "The PowerFlex CSI node plugin is down on node worker-12 (CrashLoopBackOff). 14 PVs there keep running but cannot be remounted or moved."
- fix: Check the node pod logs (SDC module, array login, host registration), restart it; see the Dell KBs.
- source: https://www.dell.com/support/kbdoc/en-ph/000335617/powerflex-node-pods-are-stuck-at-init-0-2 ; https://www.dell.com/support/kbdoc/en-sa/000291125/dell-container-storage-modules-csm-family-powermax-node-pods

## 7. ocp-resize-pending (risk)
- problem: A PV was expanded but the filesystem (or the array device) did not grow: the claim looks bigger than what the app can write, and it fills up while the admin thinks it was fixed.
- signal: PV `spec.capacity` >= 1.05x `sanset_pvc_capacity_bytes` (filesystem size) for > 1 h -> filesystem resize pending (pod restart needed, or NodeExpandVolume failing); or PV size > array device/LUN/volume size -> controller expansion failed on the array. Not covered: capacity pages compare used vs capacity only.
- data: EXISTING (PV capacity in inventory, `sanset_pvc_capacity_bytes`, array device sizes in topology).
- verdict: "Claim db-data was grown to 500 GiB but its filesystem is still 300 GiB (82 % full). Restart the pod or check the resize error."
- fix: `oc describe pvc` (FileSystemResizePending / VolumeResizeFailed); restart the pod or fix the CSI expand error.
- source: https://kubernetes.io/docs/reference/kubernetes-api/config-and-storage-resources/persistent-volume-claim-v1/ ; https://knowledge.broadcom.com/external/article/416149/warning-volumeresizefailed-not-in-file.html

## 8. ocp-full-no-expand (risk)
- problem: A nearly full PVC sits on a storage class with `allowVolumeExpansion` false (or unset), so it cannot be grown online: fixing it means copying data to a new PV under time pressure.
- signal: existing nearly-full rule (>= 90 %) AND its storage class `allowVolumeExpansion != true`. Adds the "cannot grow" fact to an existing capacity finding.
- data: SAME-CALL: `allowVolumeExpansion` in the hourly storageclasses list (field not parsed today).
- verdict: "Claim logs-01 is 94 % full and its storage class powermax-bronze does not allow growing it."
- fix: Set `allowVolumeExpansion: true` on the class (driver supports it), then expand; or migrate.
- source: https://kubernetes.io/docs/concepts/storage/storage-classes/

## 9. ocp-inodes-full (risk)
- problem: The PV runs out of inodes while bytes are free: writes fail with "no space left" and the app looks broken while capacity graphs look fine.
- signal: inodes free / inodes < 10 % (bad < 3 %, same as `KubePersistentVolumeInodesFillingUp`). Not covered: SANset stores bytes only.
- data: NEW-CALL (tiny): 2 more Thanos instant queries in the existing 15-min PVC cycle: `kubelet_volume_stats_inodes_used`, `kubelet_volume_stats_inodes` (same shape as the bytes queries).
- verdict: "Claim cache-01 has used 98 % of its files (inodes) with 60 % of its space free. New files will fail."
- fix: Clean small files, or grow the PV (ext4 adds inodes with size; xfs too) / recreate with more inodes.
- source: https://github.com/openshift/cluster-storage-operator/blob/master/manifests/12_prometheusrules.yaml

## 10. ocp-slow-start-relabel (risk: slow pod restart / failover)
- problem: Pods with fsGroup (and SELinux relabel) on a PV with millions of files walk the whole tree on every start: a restart or failover takes many minutes or fails with "context deadline exceeded".
- signal: pod has `securityContext.fsGroup` with `fsGroupChangePolicy` not `OnRootMismatch` (or no `seLinuxOptions`/RWOP for relabel skip) AND the PV's inodes used >= 1 M. Not covered.
- data: SAME-CALL: pods `spec.securityContext.fsGroup`, `fsGroupChangePolicy`, `seLinuxOptions` in the hourly pods list; inodes from #9 (NEW query).
- verdict: "Pod es-data-2 re-owns and relabels 4.1 M files on claim es-data-2 at every start; a restart or node failover will take minutes."
- fix: Set `fsGroupChangePolicy: OnRootMismatch`; use RWOP / seLinuxMount or the Red Hat relabel workaround.
- source: https://access.redhat.com/node/6221251 ; https://access.redhat.com/solutions/7079407 ; https://docs.redhat.com/fr/documentation/openshift_dedicated/4/html/storage/using_fsgroup_understanding-persistent-storage

## 11. ocp-attach-limit (risk)
- problem: A node is at the CSI driver's attach limit (CSINode allocatable, e.g. PowerMax `maxVolumesPerNode`, vSphere 59): new pods with PVs stay in ContainerCreating there.
- signal: attached volumes of driver D on node (from status.volumesAttached) >= 90 % of CSINode `spec.drivers[D].allocatable.count`.
- data: SAME-CALL for attached count (nodes list); NEW-CALL `/apis/storage.k8s.io/v1/csinodes` hourly (one paged list, ~1 small object per node, < 100 KB per cluster).
- verdict: "Node worker-04 has 58 of 59 vSphere volumes attached. New pods with volumes cannot start there."
- fix: Spread workloads (topology spread), raise the driver's per-node limit where supported, add nodes.
- source: https://access.redhat.com/node/7088407

## 12. ocp-attach-error (risk)
- problem: A VolumeAttachment carries an attach or detach error from the CSI controller (array refused masking, host not registered, wrong initiator group), or is stuck deleting.
- signal: `status.attachError` or `status.detachError` set, or deletionTimestamp older than 10 min. Gives the array's own error text, which #5 lacks.
- data: NEW-CALL: `/apis/storage.k8s.io/v1/volumeattachments` hourly, paged by 500 (~3k objects per cluster, ~2 MB). RBAC: add volumeattachments get/list to sanset-reader.
- verdict: "Attach of PV pvc-x to worker-07 fails: 'host not found in masking view'. The pod waits."
- fix: Fix the array-side host registration / masking; clear the stale VolumeAttachment.
- source: https://access.redhat.com/solutions/6906821 ; https://access.redhat.com/node/3568581

## 13. ocp-node-fenced (risk)
- problem: A node carries `node.kubernetes.io/out-of-service` or a Dell CSM Resiliency (podmon) taint: the array lost I/O to it or it was fenced; pods with SAN PVs are being moved off and may hang.
- signal: node `spec.taints` contains `node.kubernetes.io/out-of-service` or a key with `podmon` / `storage.dell.com`, and the node holds attached PVs. Exact podmon key strings not in Dell's public pages: match by substring, confirm on site.
- data: SAME-CALL: `spec.taints` in the hourly nodes list.
- verdict: "Node worker-07 is fenced (out-of-service); 9 PVs on it are being force-detached."
- fix: Repair the node / its array connectivity; remove the taint only after workloads moved.
- source: https://docs.netapp.com/us-en/trident/trident-reco/force-detach.html ; https://dell.github.io/csm-docs/v2/resiliency/design

## 14. ocp-multipath-queue-forever (risk)
- problem: The node's multipath config queues I/O forever when all paths are gone (NetApp default `queue_if_no_path`, or `no_path_retry queue`): an all-paths-down event hangs pods, unmounts and node drain instead of failing fast; Dell wants `no_path_retry 3`, `dev_loss_tmo 10` for SYMMETRIX.
- signal: rendered worker MachineConfig `/etc/multipath.conf` missing, or `no_path_retry queue`/unset for the array's vendor block, or missing `find_multipaths no`.
- data: NEW-CALL: list `machineconfigpools` (few objects) and GET the pool's current rendered MachineConfig (`status.configuration.name`, ~1 MB) once a day per pool; RBAC for machineconfiguration.openshift.io. Lowest priority (cost and parsing).
- verdict: "Pool worker on ocp-prod-01 queues I/O forever when all paths to a NetApp LUN are lost: pods will hang instead of failing over."
- fix: Apply the vendor multipath MachineConfig values.
- source: https://dell.github.io/csm-docs/docs/getting-started/installation/openshift/powermax/prerequisite ; https://docs.netapp.com/p/host-utilities/linux/6.2/Recommended-Host-Settings.pdf ; https://docs.redhat.com/en/documentation/Red_Hat_Enterprise_Linux/5/html/dm_multipath/queueifnopath_issues

---

## Rejected
- kubelet/kernel I/O errors per PV (`node_filesystem_readonly`, device errors): node-exporter excludes `/var/lib/kubelet/pods/...` mounts by default; kernel log not collected. Not observable without log shipping.
- NVMe/TCP per-path loss on RHCOS: native NVMe multipath hides path devices from diskstats; ANA state is not in any metric. Not observable cheaply (only #1 latency covers it).
- PVs Released/Failed, PV on two clusters: already covered (`pv_unbound`, `volume_two_owners`).
- PVC nearly full / big-and-empty: already covered (capacity-surge.md).
- Node Disk/Memory pressure: ephemeral disk, not the SAN path; too noisy for the VM page.
- CSI volume health (`kubelet_volume_stats_health_status_abnormal`): alpha feature gate, off on OpenShift.
- Trident controller metrics (`trident_operation_duration_milliseconds`): controller-side only, no per-node path info; #4 covers failed operations better.
- VolumeSnapshotContent orphans holding array space: real but a capacity/reclaim item, not slow/risk; needs a new CRD list.
- RHCOS multipath on sysroot fails to boot with < 2 paths (Red Hat 7125223): boot-from-SAN only, not this site's layout as far as known.
- PowerMax Metro non-uniform iSCSI (Dell KB 000291125): shows up as #6 (node pods fail), no separate rule.
