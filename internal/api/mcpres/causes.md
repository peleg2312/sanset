## Causes, in the order they are ruled in

PowerMax and NetApp latency is measured inside the array, so fabric delay never
shows in it: a slow array puts the cause in the array, and a slow VM with a
normal array puts it in the fabric or the host.

| Code | Cause | Rule |
|---|---|---|
| `pmax-io-limit` | Host I/O limit on a storage group | time over the limit warn or bad |
| `pmax-fe-director` | Front-end director saturated (noisy neighbour named) | a group slow and a director bad |
| `pmax-fe-port` | One front-end port past its limit | a group slow and a port bad, director fine |
| `port-one-of-n` | One of N array target ports (NetApp LIFs, PowerMax front-end ports) busy or slow, the others fine | VM slow; a port at its busy limit, or latency far above its peers (per-port numbers, portperf.go) |
| `port-all-busy` | All N target ports of the array busy or slow | VM slow; every port past its limit |
| `pmax-fe-queue` | A front-end director's queues full while it is not busy: I/O waits in its queue | a group slow, director queue depth used bad, director busy not bad |
| `pmax-compression` | Back-end directors busy compressing and decompressing data | a group slow, back-end director bad and half or more of its requests compressed |
| `pmax-be-director` | Back-end directors saturated: read misses and destaging wait | a group slow, back-end director bad (before the pool: more precise) |
| `pmax-drives` | The drives answer slowly (failing drive, rebuild, full drives) | a group slow, a disk group's response time bad |
| `pmax-srp-full` | The SRP is 95 % full or more: PowerMax allocates space while each new write waits (Dell KB 000190439); past the reserved capacity snapshots and XCOPY fail too | the group's writes slow, SRP space used (`sanset_powermax_srp_used_bytes / _capacity_bytes`) bad (warn 90 %); with several SRPs on the array the least full counts (the group's SRP is not in the topology); before the pool and write-pending rules, which it explains |
| `pmax-pool` | Array back end (pool) slow | a group slow and the SRP bad |
| `pmax-write-pending` | Array cache near its write-pending limit: writes held back | the group's writes slow, its reads normal, write pending bad |
| `pmax-wp-limit` | The array hits its write-pending limit in bursts (the 15-minute % looks fine) | the group's writes slow, its reads normal, write-pending limit hits bad, write pending % not bad |
| `pmax-sg-write-pending` | The group at its own (per-device) write-pending limit while the array has room | the group's writes slow, its reads normal, group write pending bad |
| `pmax-rdf-director` | SRDF/S waits on busy SRDF directors | the group's writes slow, its reads normal, SRDF/S write time bad and an SRDF director of its array bad |
| `pmax-srdf-sync` | SRDF/S (or Metro): each write waits for the remote array | the group's writes slow, its reads normal, SRDF/S write time bad |
| `pmax-srdfa-pacing` | SRDF/A write pacing holds host writes back (SRDF/A alone never slows writes) | the group's writes slow, write pacing delay bad |
| `pmax-xcopy` | The group is copying inside the array (VAAI XCOPY: Storage vMotion, clones) | the group slow, XCOPY bad |
| `pmax-read-miss` | Reads miss the cache and go to the drives | the group's reads slow, read cache hits bad, IOPS not grown, host side not larger |
| `pmax-hot-device` | One or a few devices of the group far slower than the rest (named, and whether they are this VM's) | the group slow, slowest device bad, IOPS not grown, host side not larger |
| `pmax-group-load` | The group's own workload grew | the group slow with IOPS 1.8× normal |
| `pmax-group` | The group alone is slow: snapshots, one hot LUN | the group slow and nothing else; adds "large I/O" when its average I/O is 64 KB or more |
| `host-over-group` | The group is slow, but more of the VM's time is added before the array (guest, ESXi queue, fabric): host side named first, the group too | the group slow and the VM-minus-array gap bad and larger than the group's latency |
| `pf-sdc-disconnected` | The VM's host's PowerFlex client (SDC) is disconnected from the MDM: it does I/O on its last map of the data, so after any SDS change (rebuild, rebalance, maintenance) I/O to moved data fails and is retried, and the next change can drop the datastore | VM slow, on a PowerFlex volume of that system, the host's SDC `mdmConnectionState` Disconnected (topology `pflex_sdcs.state`, hourly); first of the PowerFlex rules |
| `pf-volume-limit` | The volume's mapping sets an IOPS or MB/s limit on the VM's host (mappedSdcInfo limitIops / limitBwInMbps) and the volume runs at it: I/O waits in the host's SDC while PowerFlex is fine (the PowerFlex twin of `pmax-io-limit`) | VM slow, volume latency off normal, volume read + write IOPS or MB/s (15-minute average) at 90 % or more of the host's limit when the volume is mapped to that host alone; mapped to n hosts the total must pass 90 % of n × the limit (past one limit only: warn, "maybe", never the verdict); before `pf-volume` |
| `pf-rebuild-unthrottled` | A rebuild or rebalance runs while the pool's I/O priority policy for it is `unlimited` (left so after an upgrade, Dell KB 000186547): it takes the disks and SDS network from the VMs | `pf-rebuild` or `pf-rebalance` conditions (volume off normal, pool rebuild or rebalance traffic bad) and the pool's `rebuildIoPriorityPolicy` / `rebalanceIoPriorityPolicy` `unlimited` (topology `pflex_pool_more`, hourly pool list); replaces `pf-rebuild` / `pf-rebalance` (same finding, more precise) |
| `pf-sds-maintenance` | An SDS of the volume's pool is in instant maintenance: the other SDSs serve its data alone (one copy) and copy its changes back when it returns | VM slow, volume latency off normal, an SDS giving disks to the volume's pool with `maintenanceState` in maintenance and `maintenanceType` not protected (or not sent) (topology `pflex_sds_more`, `pflex_sds_mtype`, hourly Sds list); explains disk, pool load, SDS network, rebalance and rebuild findings |
| `pf-rebuild` | PowerFlex rebuilding after a failure | volume off normal, pool rebuild traffic bad |
| `pf-degraded` | PowerFlex pool degraded, rebuild due | volume slow, unprotected data |
| `pf-rebalance` | PowerFlex rebalancing | volume slow, rebalance traffic bad |
| `pf-disk` | One slow disk in the pool | volume slow, a disk bad |
| `pf-pool-load` | The pool's workload grew | volume slow, pool IOPS 1.8× |
| `pf-sds-network` | Writes slow, reads normal: the SDS-to-SDS (mirror) network | volume writes slow, reads fine, nothing else |
| `pf-volume` | Volume slow, pool and disks fine: SDC-SDS network, SDS CPU, role switching | volume slow and nothing else |
| `vast-nodes-down` | VAST CNodes or DNodes down, the rest carry the load | VAST volume slow, `sanset_vast_node_up` 0 on some nodes |
| `vast-cluster` | The whole VAST cluster is slow (busy CNodes or DBoxes) | VAST volume slow and cluster write latency off normal |
| `vast-volume` | VAST volume slow, cluster fine: view QoS or the NVMe/TCP network to the CNodes | VAST volume slow and nothing else |
| `na-ems-space`, `na-ems-port`, `na-ems-lun`, `na-ems-aggregate`, `na-ems-disk` | ONTAP logged an EMS event on the LUN, its volume, aggregate or node: volume full, FC port or LIF down, LUN state change, aggregate fault, failed disk ([ems.md](ems.md)) | LUN slow, event error or worse, still active or cleared within the hour (checked before every other ONTAP rule) |
| `na-takeover` | The LUN's node runs alone: its HA partner is taken over (or waits for giveback), or the LUN's own node is taken over and the partner serves it; one node carries both nodes' CPU, NVRAM and port load | LUN slow, the LUN's node or its partner (`node_labels{ha_partner}`) in state `taken_over`, `waiting_for_giveback` or `down`, or Harvest's `node_new_status` 0, in the last 20 min; before the inside-the-node rules, which it explains |
| `na-aggr-full` | The aggregate is 90 % full or more: WAFL finds few free stripes, consistency points read before they write and run long, writes wait | LUN writes slow, `aggr_space_used / aggr_space_total` bad (warn 85 %), and writes wait in WAFL: top delay center suspend or disk, or back-to-back, deferred back-to-back or time in CPs warn, or the aggregate's headroom warn; top none, suspend, disk, data or nvlog; ahead of the CP, disk and aggregate headroom findings |
| `na-fcp-port` | ONTAP FC target port out of command slots (queue full to the hosts) | LUN slow, port over its limit bad |
| `na-misaligned` | Writes not aligned to 4 KB: read-modify-write | LUN slow, misaligned writes bad |
| `na-fcp-link-errors` | Front end: the owning node's FC port has link errors (bad optic, cable or switch port); I/Os time out and are retried | LUN slow, port errors bad, no bad switch port on the path (the fabric rules name it), top delay center none, network or frontend |
| `na-slow-disk` | Back end: one disk of the aggregate far busier than its peers (failing disk); RAID waits for the slowest disk | LUN slow, busiest disk bad and 2× the aggregate's average; top delay center none, disk or suspend |
| `na-snapmirror-transfer` | A SnapMirror update from the LUN's volume or another volume on its aggregate competes for disks and CPU | LUN slow, a transfer running, and disks, CPU, CPs or headroom warn or bad; top delay center none, disk, data or suspend |
| `na-neighbour` | Noisy neighbour: another volume on the aggregate at 2× its normal IOPS and 2,000 more, this LUN's IOPS normal | LUN slow, neighbour found, LUN IOPS not up; top none, disk, data, suspend or frontend |
| `na-back-to-back-cp` | WAFL: back-to-back consistency points, NVRAM fills before the disks drain it; says whether flushing (disks) or write allocation (CPU, full aggregate) takes the CP | LUN slow, back-to-back CPs bad; top none, suspend, disk or nvlog |
| `na-cp-nvlog-full` | WAFL: writes come in faster than CPs finish: most CPs start because NVLog half filled, at 2× their usual rate, and the node is in a CP most of the time | LUN writes slow, NVLog-full check bad; top none, suspend, disk or nvlog |
| `na-cp-deferred-b2b` | WAFL: deferred back-to-back CPs (sysstat `b`): CPs run into each other, one step before writes stop | LUN writes slow, deferred share bad; top none, suspend, disk or nvlog |
| `na-cp-time` | WAFL: the node is in a CP 90 % of the time or more (and above its normal), no slack for a write burst | LUN writes slow, time in CPs bad; top none, suspend, disk or nvlog |
| `na-cpu-kahuna`, `na-cpu-wafl`, `na-cpu-protocol`, `na-cpu-raid` | Node CPU, named by domain: serialized work (kahuna), WAFL and its scanners (dedupe, compression, compaction), protocol (FC/iSCSI commands in), RAID and storage (scrub, reconstruction) | LUN slow; kahuna bad on its own, or CPU bad (busy or headroom) and that domain grew most; top none, data or frontend |
| `na-disks-busy` | Back end: every disk of the aggregate busy | LUN slow, aggregate average disk busy bad; top none, disk or suspend |
| `na-throttle`, `na-qosmin`, `na-disk`, `na-suspend`, `na-nvlog`, `na-cluster`, `na-network`, `na-data`, `na-frontend`, `na-sync`, `na-cloud` | The ONTAP delay center taking most of the LUN's latency: QoS max, other volumes' QoS min, disks, consistency points, NVRAM mirroring, cluster interconnect, network (waiting on host or fabric), WAFL CPU, protocol CPU, SnapMirror Synchronous, FabricPool cloud tier | LUN slow, top delay center bad (`network` with a bad switch port on the path goes to the fabric rules) |
| `na-node` | ONTAP node past its optimal point: CPU utilisation past ONTAP's own knee and its latency past the optimal point's; says spike or trend (daily EWMA) | LUN slow, node headroom bad |
| `na-aggr` | ONTAP aggregate past its optimal point: the aggregate's view of its disks being the limit | LUN slow, aggregate headroom bad |
| `na-indirect` | I/O to the node that does not own the LUN (ALUA paths) | LUN slow, partner I/O bad |
| `na-lun-load` | The LUN's own workload grew | LUN slow, IOPS 1.8× |
| `na-lun` | LUN slow, node and aggregate fine | LUN slow and nothing else |
| `na-lun-nodetail` | LUN slow, Harvest has no delay centers for its volume | LUN slow, no WorkloadDetail data |
| `fab-credit-loss` | Buffer credits lost on a switch port | any credit-loss recovery in 24 h |
| `fi-uplink-down` | The FI port-channel (or uplinks) the vHBAs are pinned to runs on fewer members, or all are down | every uplink of the lane down; or some down and the ones left at 70 % or more (UCS counters or the MDS end) |
| `fi-uplink-busy` | FI uplinks near line rate: too many vHBAs pinned to them | utilisation bad (90 %), from UCS counters or the MDS port they land on |
| `fi-port-errors` | Bit errors on an FI uplink: bad SFP or cable | UCS errors (CRC, discards, link failures) or MDS-end CRC errors, 10 or more in the last hour |
| `fi-fault` | A major or critical UCS fault on an uplink of the lane, counters clean | an open major or critical fault on those ports |
| `fi-server-link` | The blade side of the lane loses frames: VIC vHBA or IOM host port errors, a chassis link (IOM to FI server port) down or counting errors | 10 or more errors in the last hour on the VIC and IOM host port of the VM's blade, every link of the chassis to the FI down, or 10 or more errors on its FI server ports (UCS Manager counters; UCS Central 2.0+ gives states only). The MDS never sees this segment (docs/ucs.md) |
| `fab-overload` | Port near line rate, frames queue for credits | TxWait off and utilisation bad (or utilisation bad alone) |
| `fab-slow-drain-host` | Slow drain toward the host (FI uplink, HBAs) | TxWait off on a host-side port |
| `fab-slow-drain-array` | Slow drain toward the array port | TxWait off on an array-side port |
| `fab-crc` | Bit errors: bad optic or cable | CRC errors bad |
| `fi-pc-imbalance` | One member of the FI's SAN port-channel (its MDS end) carries most of the load: frames hashed to it wait in the FI | busiest member bad (70 % and 3x the others' median), after the other FI and switch-port causes |
| `fab-rxwait-host` | The switch port toward the FI holds receive credits back (RxWait): congestion elsewhere in the switch backs up toward the host | RxWait warn or bad on a host-side port with no TxWait cause named |
| `fab-noisy-neighbour` | Another host drives most of the I/O on the array port this VM uses; the VM's frames queue behind it | flows: the busiest other host bad (50 % of the port's IOPS, 5x this host's) and the flow losing time or the array-side port busy |
| `fab-timeout-drops` | The switch drops frames on a port of the VM's path after waiting past the drop timeout (500 ms congestion-drop, or no-credit-drop): each one is a SCSI timeout and a retry on the host; on the FI uplink the FI or its hosts are the slow drain, on the array side the array port | timeout discards on a host-side or array-side port: warn at 1 in the last hour, bad at 50; a side effect of slow drain, credit loss or over-utilisation on the path |
| `fab-path-aborts` | I/Os on one host-to-array path end in an abort (ABTS) or a failed exchange: the host waits out the SCSI timeout and retries | SAN Analytics path errors (aborts + failures) bad at 5 per 15 minutes on one of the VM's flows (30-minute rate); the note says whether the VM's other paths are clean; a side effect of CRC, credit loss, timeout drops, slow drain or FI port errors |
| `fab-write-host-delay` | Writes wait on the host side: after the array asks for data (XFER_RDY) the host, its HBA or FI takes long to send it, not the array | SAN Analytics write host delay per write sequence at least 1 ms and 50 % of the write completion time, and above the array's own wait; VM slow on writes |
| `fab-link-reset` | A link of the VM's path re-initialises (OLS, NOS, LRR primitives, link failure, loss of sync or signal): the frames in flight are lost and I/Os abort and retry, but the port is back within a second, so the 5-minute up/down poll never sees it | `sanset_mds_port_link_resets_total` + `_link_failures_total` on a host-side or array-side port or its port-channel members: warn at 1 in the last hour, bad at 2, with no credit loss on that link in the hour (credit-loss recoveries reset the link too: `fab-credit-loss`); a side effect of credit loss, CRC or a degrading optic |
| `fab-fec-degrading` | On a 32G/64G link FEC corrects far more bit errors than usual, or fails to correct some: the optic or cable is weakening; CRC errors and aborts come next (a risk; the check shows on VMs that are not slow too) | FEC corrected blocks in the last hour at least 1,000 and 10x the port's 7-day hourly median (warn at 3x), or any uncorrected block; not while the link's CRC check is bad (`fab-crc` names it then) |
| `fab-dirl-active` | DIRL (NX-OS 8.5(1)+) rate-limits a port of the VM's path: with the FIs in NPV mode that is the FI's F port-channel, so every server on that FI slows, not only the slow one; TxWait looks clean because DIRL removed the symptom | the port (or a member) listed by `show fpm ingress-rate-limit status` under 100 % in the last hour (`sanset_mds_port_dirl_rate_percent`), named with its FI and whether it is still limited; a side effect of slow drain on that port |
| `fab-between` | Time lost between host and array that no port shows: on the ISLs where the path crosses one; with host and array on the same switch (no ISLs, every port-channel to an FI), on the FI uplinks or inside the FI | flows: ECT minus DAL bad |
| `pmax-few-devices` | A few devices slow while the group average is normal | flows: DAL bad, no group slow; PowerMax LUNs only (a storage group on the path) |
| `host-psp-not-rr` | The host sends a PowerMax or NetApp LUN's I/O down one path (MRU or FIXED, not Round Robin) ([multipath.md](multipath.md)) | the VM slow, array and fabric fine, a LUN's path policy bad (kuparashit multipath records) |
| `path-dead-events` | Paths to the VM's device dying, or the device all paths down / lost (ESXi syslog, docs/events.md) | a dead or lost path in the last hour, or APD/PDL/lost access in 24 h |
| `lun-masking` | The array stopped presenting the VM's device to one of the host's HBAs: the HBA is zoned and logged in but not in the NetApp igroup on the LUN's maps or the PowerMax initiator group of its masking view, so every path through it is dead | the device presented to another HBA of the host (so the groups are read and complete), and an HBA zoned to the array is not in any of its groups |
| `host-queue-full` | The array answers QUEUE FULL (D:0x28) or BUSY: ESXi throttles the device's queue (ESXi syslog) | 10 or more in the last hour for one of the VM's devices on its host |
| `host-thinprov-space` | The array's thin pool behind the VM's device is out of space: writes that need new space fail and are retried, the VM freezes (ESXi syslog, any array) | sense `0x7 0x27 0x7` (space allocation failed) for one of the VM's devices on its host in 24 h; the soft threshold (`0x6 0x38 0x7`, `thinprov.atquota`) alone is a warning, a risk |
| `host-reservation-conflict` | The array answers RESERVATION CONFLICT (D:0x18): another host holds a SCSI reservation on the VM's device (ESXi syslog) | 10 or more in the last hour for one of the VM's devices on its host; not for a raw device mapped to 2 or more VMs (a guest cluster such as WSFC reserves it by design) |
| `host-vmfs-heartbeat` | VMFS heartbeat I/O to the VM's datastore times out or miscompares (ATS) while the paths stay up: the host drops and regains the datastore, VMs freeze for seconds (ESXi syslog) | 3 or more heartbeat failures (distinct minutes: ATS miscompare, HB timed out, "lost access to volume" with no dead path, APD or PDL on the host within 3 minutes) in 24 h on the VM's datastore, one in the last hour; 1 is a warning |
| `host-scsi-aborts` | ESXi aborts or resets commands to the VM's device (H:0x5, H:0x8, "state in doubt", "Power-on Reset"): each waits for its timeout; the note says where they land (one device, one HBA, the host) (ESXi syslog) | 5 or more in the last hour for one of the VM's devices on its host (warn 2); after `host-queue-full`, `path-dead-events` and any array or fabric cause, of which it is a side effect |
| `host-lun-qdepth` | The LUN's device queue depth is too small: I/O waits in ESXi's queue, before the HBA | queue depth check bad (DQLEN 32 or less, QAVG 2 ms or more); before `host-kavg`, which it explains |
| `host-lun-one` | One of the VM's LUNs (datastore or RDM) is slow, its others fine: below the host, for that LUN only (its array object or its paths) | the LUN at 10 ms and 4x the median of the VM's other LUNs (DAVG + KAVG); before `host-davg` |
| `host-hba-one` | One HBA of the host is slow, the other fine: that HBA's path (the HBA, its FI lane, its switch port) | an HBA at 5 ms and 3x the fastest other HBA carrying I/O; after every switch-port cause (a port at fault is named first) |
| `host-vm-swap` | ESXi swaps the VM's memory to its swap file on the datastore (host short of RAM, or a memory limit): the guest stalls on disk reads of its own RAM, which looks like slow storage (vCenter direct only) | the VM slow, its array measured, memory swapped in from disk 256 KB/s (warn) / 1 MB/s (bad), 15-minute average |
| `host-vm-snapshot` | The VM runs on snapshot delta disks: writes go to growing sparse files, reads may walk the chain; removing them later stuns the VM (vCenter direct only) | the VM slow, its array measured, delta disks 1 (warn) / 3 or more (bad), or on a snapshot 72 h or more of the last 7 days (bad) |
| `host-ds-full` | A datastore of the VM nearly full: thin disks, snapshot deltas and swap files that grow pause the VMs on it (vCenter direct only; the check also shows as a risk on VMs that are not slow) | the VM slow, its array measured, datastore free under 5 % or under 200 MB (warn under 10 %) |
| `host-wide` | Many VMs on the host slow, SAN clean: host HBA, driver, queues | other VMs on the host slow |
| `host-peer-outlier` | The host stands out from the other hosts on the same storage (docs/outliers.md): its HBAs, driver or paths to that array | the host's VMs on a storage group at 3x the other hosts' median, over 5 ms |
| `host-queue` | The VM queues more I/O than its virtual disks take | outstanding I/O warn or bad |
| `vm-iops-limit` | An IOPS limit on one of the VM's virtual disks (vCenter) holds its I/O back | the VM's IOPS at 90 % or more of a disk's limit (`sanset_vm_disk_iops_limit`); before the queue causes |
| `host-cpu` | The VM waits for CPU | CPU ready warn or bad |
| `host-guest` | Inside the host or guest, SAN clean | the VM slow and nothing above |
| `ocp-node-over-device` | OpenShift PV (PV page, not a VM): the PV is slow on its node while its array object is fine; the time is lost in the node's multipath, HBA or iSCSI NIC, or the fabric (the OpenShift twin of `host-over-group`) | the node's dm-multipath device of the PV waits 10 ms or more and 3x the array object's latency (PowerMax device or group, NetApp LUN or namespace) at 20 IOPS or more (`sanset_ocp_node_dev_await_ms`, node-exporter through the cluster's Thanos, 5 min) |
| `ocp-path-lost` | OpenShift PV: a node lost some paths to the PV's LUN and runs on the rest; the next failure takes the PV offline | the node reaches the LUN on fewer sd devices than at least 2 other nodes reach the same target ports, gone for 15 minutes (`node_disk_info` ID_PATH, hourly; topology `ocp_node_luns`); named instead of `ocp-node-over-device` on the same node |
| `ocp-no-multipath` | OpenShift PV: the node uses the PV's LUN through one sd device with no dm-multipath device (multipathd off or `find_multipaths` not `no` on its MachineConfigPool) | 2 or more sd devices of the LUN, no `node_disk_device_mapper_info{uuid="mpath-<wwid>"}`, on a cluster where other nodes have multipath devices (same hourly read) |
| `ocp-node-fenced` | OpenShift PV: a node holding the PV is fenced (`node.kubernetes.io/out-of-service`, Dell CSM podmon taint); its pods are being force-detached | the node's `spec.taints` (hourly nodes list) and the PV in its `status.volumesAttached` or paths |
| `ocp-attach-stale` | OpenShift PV: still attached to a node none of its pods runs on; moving the pod can fail with Multi-Attach | the PV in the node's `status.volumesAttached` with no pod of its claim on that node (`spec.nodeName`), for 30 minutes over two reads |

"A group slow" means bad, or off normal and carrying at least half the VM's
latency. A bad array-side fault (rebuild, slow disk, busy director, queue full)
only needs the volume, LUN or group off normal: it is named even when it carries
less. Before an object has a 4-week normal (the first weeks after install), a storage
group, volume or LUN counts as off normal from 2 ms: arrays answer in about a millisecond,
and without it a rebuild or a slow group at 3-4 ms went unnamed until the normals existed.
The FI causes come right after credit loss and before the other fabric causes: an FI
uplink is one cable into an MDS port, and the FI names where to act (pinning, the
port-channel, the SFP). Like switch ports, they only explain a slow VM whose array
answers normally (the array causes are ruled in first).
`host-wide` never says "the SAN is not" while a step is bad; it names that step; nor while its array has no reading yet (cold start, Unisphere late): `host-wide` and `host-queue` then give way to "its array's latency is not measured yet", which names the slow VMs on the host. Steps that are off but are not the cause show "Off normal"; flows that
point the same way as the verdict show "Agrees". When the VM has HBA paths that
are not logged in or not zoned, the verdict says it has no redundancy.

NetApp over FC uses the same MDS fabric as PowerMax, so every `fab-*` cause
applies to NetApp paths too (the demo has the `na-fab-slow-drain` case, slow drain on
the port facing an ONTAP LIF). ONTAP shows a fabric problem as time in its
`network` delay center; when a switch port on the path is also off, the switch
port is named instead.

No QoS policy: ONTAP keeps a workload per volume (autovol) whether or not a QoS
policy is set, and Harvest's WorkloadDetailVolume reads those, so every delay
center works without QoS. Only `na-throttle` and `na-qosmin` need a policy.

Sites with only PowerFlex or only NetApp: steps without data are left out. With
no switch polled, an HBA without a login is shown as "switches not polled", not
as a fault. PowerFlex goes over IP (SDC to SDS), so its disks have no fabric step.

When the cause is in the array (`pmax-*` but the I/O limit, `pf-*`, `na-*`), the panel adds "Who is hurting"
for the slowest group, volume or LUN on the path: self-inflicted or the neighbour that rose first
(`Diagnosis.Contention`, docs/contention.md).

