# VM diagnosis: why is it slow

`GET /api/vms/{vc}/{name}/diagnosis` backs the "Why is it slow" panel on the VM page.
It walks every step of the VM's path (VM and host, switch ports, SAN Analytics
flows, PowerMax, PowerFlex, NetApp), checks each one over the last 15 minutes and
at its worst in the last 24 hours, and gives one verdict with a stable cause code
(`Verdict.Case`) and what to check next.

## The panel

- **Verdict** at the top: the cause in one line, one or two sentences of why, and
  "What to check next" folded.
- **One line per step that is off**, in path order: a mark, the step and the
  single finding that matters. Every fine step folds into one line ("6 other
  steps fine: ...") that opens them. Steps the VM's path does not touch are left out.
- **Numbers** under each step, behind its chevron: every port, group, volume or
  LUN with its value now, its normal, its 24-hour peak and its limit.
- "What SANset cannot see here", folded.
- **Where the time goes** under the verdict (`Verdict.Where`, `WhereText`, `Budget`, `Evidence`;
  `internal/api/diagnose_where.go`): the one place the time is lost (host, fabric, array front end,
  array CPU, array cache, array back end, replication, a limit set on purpose, the workload itself),
  a bar that splits the VM's latency into host, fabric (SAN Analytics ECT minus DAL where measured)
  and array parts, the array part split by the array's own numbers (ONTAP delay centers; PowerMax
  SRDF/S, SRDF/A pacing, host I/O limit delay, read hits against misses), the part the verdict names
  in red, and "The numbers behind it" folded (the VM's latency, then the bad and warn checks of the
  step it names). Every cause code has a place in `caseWhere`; TestDemoDiagnosis checks each demo
  cause has a place and evidence.
- **Layer at fault** under the bar (`Diagnosis.Layers`, docs/latency-budget.md): the same split as host
  (ESXi KAVG), path (SAN Analytics ECT - DAL), array (its response time, or DAL when higher) and
  unexplained, from the one formula (`splitLayers`), with the layer that holds most of it: "Layer at fault:
  array (4.1 of 5.3 ms)". A layer with no number is "not measured" and the gap stays "unexplained"; the bar
  shows it as its own grey part instead of adding it to the host. The VM page draws the same split over time.

**Reads count.** A VM is slow when its write latency or its read latency is
past the slow mark (5 ms and 2x its 4-week normal). Writes land in the array's
cache (PowerMax cache, ONTAP NVRAM, PowerFlex SDS), so a slow back end (busy
disks, a rebuild, a cold FabricPool tier) often shows in reads first. When only
reads are slow, the storage group step compares PowerMax read response time
instead of write.

## Steps and what each reads

| Step | Source | Checks (warn / bad) |
|---|---|---|
| VM and ESXi host | Aria | write latency now, normal (4-week median), 24 h peak; VM minus array (bad when the VM is slow, at least 2 ms and half its latency is added before the array); outstanding I/O 32 / 64; CPU ready 5 / 10 %; other VMs on the host that are slow (bad at 2 or more and 30 %); this host against the other hosts on the same storage (bad when a peer outlier, docs/outliers.md) |
| UCS fabric interconnect | UCS (`sanset_ucs_*`) and the MDS port each FI uplink lands on | per FI on the VM's paths, the uplinks or SAN port-channel its vHBAs are pinned to: uplinks down (warn when some, bad when all or when the ones left are at 70 % or more); utilisation from UCS counters 70 / 90 %; errors in the last hour (CRC, discards, link failures) 1 / 10; at the MDS end utilisation 70 / 90 % (with its 24 h peak), TxWait 1 / 10 %, CRC errors in the last hour 1 / 10; open UCS faults on those ports (major or critical bad, minor warn) |
| Switch ports, host side and array side | MDS | utilisation 70 / 90 %; TxWait 1 / 10 % of time at zero B2B credits; credits at zero (shown); credit loss in 24 h, any; timeout discards in 24 h, any; CRC errors in 24 h 1 / 100 |
| SAN Analytics flows | MDS analytics | ECT against its 7-day normal; DAL (array share); ECT minus DAL (between host and array) |
| PowerMax front end | Unisphere FEDirector, FEPort | director busy 60 / 80 %; queue depth used 50 / 80 %; port busy 50 / 70 % |
| PowerMax storage group | Unisphere StorageGroup, RDFS | write response (slow at 5 ms and 2× normal); IOPS against normal (1.8× = the workload grew); time over the host I/O limit 5 / 25 %; SRDF/S write time when the group is in a synchronous or Metro RDF group (bad at 2× normal and 1 ms, or half of a slow group's write response) |
| PowerMax pool | Unisphere SRP, Array | response time, bad at 2× normal and 3 ms; cache write pending 50 / 70 % of cache; noisy neighbours (other groups at 2× normal IOPS and 2,000 more) |
| PowerMax storage group, inside | Unisphere StorageGroup (same call) | read cache hits (bad 20 points under normal, warn 10, or under 40 % with no normal); read miss response time (bad at 2× normal and 2 ms); delay the host I/O limit adds per I/O (warn 1 ms); SRDF/A write pacing delay (bad 1 ms and 30 % of the write response, warn 0.5 ms); group write pending, % of its limit 70 / 90; VAAI XCOPY MB/s (bad 200 and 5× normal); compressed data %, SnapVX snapshots, SRDF/A lag (shown); slowest device of the group (bad at 2× the group and 5 ms, at most 3 or a fifth of the devices; needs `unisphere.device_metrics`) |
| PowerMax back end and cache | Unisphere BEDirector, DiskGroup (one call each per array), Array | busiest back-end director % busy 55 / 75, its share of compressed requests (shown); slowest disk group's response time (bad at 2× normal and 2 ms); write-pending limit hits in the worst 5 minutes 1 / 10; write pending % of the array's limit 60 / 80 |
| PowerMax SRDF directors | Unisphere RDFDirector (one call per array with SRDF/S or Metro) | % busy 60 / 80, I/O service time (shown); listed when a group of the VM is in SRDF/S or Metro |
| PowerMax front-end port, I/O size | Unisphere FEPort `AvgIOSize` (same call) | shown |
| PowerFlex volume | PowerFlex gateway | write latency against normal, read latency against normal, IOPS |
| PowerFlex pool | PowerFlex gateway | rebuild traffic (bad from 10 MB/s), rebalance traffic 50 / 100 MB/s, data not fully protected (any), IOPS against normal |
| PowerFlex disks | PowerFlex gateway (SDS devices) | slowest disk per SDS, write latency 5 / 15 ms |
| NetApp LUN | Harvest (`lun_*`), matched by the serial inside the NAA (`600a0980…`) | write latency against normal, read latency, IOPS against normal, I/O through the partner node 5 / 20 %, queue full, misaligned writes (`lun_write_partial_blocks`) 10 / 30 % |
| Where ONTAP spends the time | Harvest workload detail (`qos_detail_*`) | latency per delay center; bad when the top one is at least 1 ms and 40 % |
| NetApp node and aggregate | Harvest headroom and `fcp` | CPU and aggregate headroom used 85 / 100 % of the optimal point (`current_utilization` / `optimal_point_utilization`; past 100 % with the latency still under 90 % of the optimal point's it stays a warning: the curve has not bent), latency as a % of the optimal point's latency 100 / 150 %, the daily EWMA (`ewma_daily{metric="utilization"}` / `{metric="optimal_point_utilization"}`) to tell a spike from a trend (docs/netapp-pressure.md); busiest FC target port: utilisation 70 / 90 %, over its command limit (`fcp_threshold_full`) 1 / 10 per second |
| Inside the NetApp node | Harvest default SystemNode, WAFL, Disk, FcpPort, Volume, SnapMirror (`internal/api/diagnose_ontap_deep.go`) | per owning node: CPU busy 75 / 90 %; the CPU domain that grew most over its 4-week normal (`node_cpu_domain_busy{metric}`; bad when the CPU is 90 % busy or past its headroom and the domain grew 10 points), grouped as kahuna (serialized), WAFL (`wafl_*`, `exempt`: incl. efficiency scanners), protocol (`nwk_*`, `protocol`, `target`, `ssan_*`: front end), RAID (`raid*`, `xor*`, `storage`: back end); kahuna 50 / 80 %; back-to-back CPs 2 / 10 % of all CPs, with the share of CP time flushing to disk; deferred back-to-back CPs 5 / 20 %; CPs started by a full NVLog (warn: half the CPs or more at 2× their 4-week normal rate; bad when the node is also in CPs 70 % of the time); time in CPs 70 / 90 % against its 4-week normal (CP types by label: docs/netapp-pressure.md); FC port link errors (CRC, invalid words, loss of sync/signal, link failures) in the worst poll of the last hour 1 / 5. Per aggregate: disk busy average 50 / 70 %, busiest disk 60 / 80 % (one slow disk when at 2× the average). SnapMirror transfers running from the LUN's volume or its aggregate. Other volumes on the aggregate at 2× their normal IOPS and 2,000 more |
| ESXi HBAs on the host | Aria `storageAdapter:<vmhba>` (`sanset_esx_hba_*`, already pulled) | each FC HBA's latency (worse of read and write) against the fastest other HBA carrying I/O (20 IOPS or more): warn at 3 ms and 2x, bad at 5 ms and 3x; every HBA at 5 ms or more: warn on each, "beyond the HBAs"; the HBA's path (FI, port-channel, MDS port, array ports) as its subtitle |
| VM configuration (vCenter) | vcenter source only (`internal/sources/vcenter/vmconf.go`, docs/vcenter.md "VM configuration"); left out with a "not collected" line for a vCenter read through Aria or kuparashit | snapshot delta disks 1 / 3 deep, or on a snapshot 72 h of the last 7 days (bad); memory read back from the swap file 256 KB/s / 1 MB/s (with swapped and ballooned MB); disk IOPS limit used 80 / 90 % (the VM's IOPS against the summed limits when every disk is capped, else each capped disk's own IOPS where per-disk IOPS are stored); each datastore's free space under 10 % / 5 % (or under 200 MB) |
| ESXi latency per LUN, added checks | Aria `disk:<naa>` (`sanset_esx_lun_*`), queue depth `sanset_esx_lun_queue_depth` (hourly) | what the LUN is (datastore name or RDM); device queue depth (DQLEN): bad at 32 or less with QAVG 2 ms (warn 1 ms); the LUN against the VM's other LUNs (DAVG + KAVG): bad at 10 ms and 4x their median |
| Switch ports, host side, added | MDS `sanset_mds_port_rxwait_total` | RxWait 1 / 10 % (the switch holding receive credits back from the FI), shown only where the release reports it |
| FI or host-side port-channel members | MDS `sanset_mds_port_utilization_ratio` of the members (topology `port_channel_members`, or `SwitchPCMembers` of the path) | busiest member against the median of the others: warn at 50 % and 3x, bad at 70 % and 3x |
| SAN Analytics flows, added | the cached flow set (flows page) | on each of the VM's flows, the other host with the most IOPS to the same array port and its share: bad at 50 % and 5x this host's, when the flow loses time between host and array or the array-side port is at 70 % |
| Switch ports, timeout discards | MDS `sanset_mds_port_timeout_discards_total` (already stored) | timeout discards in the last hour (sum of plausible 15-minute steps): warn 1, bad 50; the note names the FI or array port on the link |
| Switch ports, link resets, FEC, DIRL | MDS `sanset_mds_port_link_resets_total`, `_link_failures_total`, `_fec_corrected_total`, `_fec_uncorrected_total` (same counter answers, no new command), `sanset_mds_port_dirl_rate_percent` (`show fpm ingress-rate-limit status` in the 5-minute counter call, only on 8.5(1)+ switches whose config turns DIRL on); on the port and its port-channel members, the worst member named | link resets + failures in the last hour warn 1, bad 2 (warn at most with credit loss on the link); FEC corrected blocks in the last hour against the 7-day hourly median: bad at 1,000 and 10x or any uncorrected, warn at 3x; DIRL lowest rate in the hour, bad under 100 % (now, or lifted since) |
| SAN Analytics flows, per path | MDS `sanset_mds_path_errors_total`, `_timed_ios_total`, `_ect_us_total{op="write"}`, `_write_host_delay_us_total`, `_write_array_delay_us_total`, `_write_seqs_total` (ITL rows summed per path, already stored), filtered to the VM's switches and its flows' initiator and target FCIDs, 30-minute rates | aborted or failed I/Os per 15 minutes on each flow's path: warn 1, bad 5; write data wait on the host side per write sequence: bad at 1 ms and 50 % of the write completion time when above the array's wait (NX-OS 9.2(2)+, 64G analytics; no row where the switch does not fill it); the array's wait to ask for data, shown |

**I/O size and read share.** The PowerMax group, NetApp LUN and PowerFlex volume steps also show the average
I/O size and the share of reads, from numbers already pulled (no new calls): `HostMBs / HostIOs` and
`HostReads / HostWrites` (Unisphere StorageGroup), `lun_read_data + lun_write_data` over `lun_read_ops +
lun_write_ops` (Harvest), read and write bytes over IOPS (PowerFlex). When the object is slow and its average
I/O is 64 KB or more, the step warns and the verdict adds one line: "Its I/O is large: latency per I/O is
higher". The LUN page and a storage group's LUN list show the same numbers.

TxWait is counted in 2.5 µs ticks; `increase()` over 15 minutes × 2.5 µs / 900 s gives the percent.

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

## How the verdict is reached

The rules above run in that order, but the first one that fires is no longer
the answer by itself. Every rule that fires is a **candidate**, and all of them
are weighed (`internal/api/diagnose_rank.go`). The first rule that fires is the
fallback when nothing else decides.

1. **Candidates.** Each candidate keeps its code, step, title, detail and next
   steps. It counts only on measured evidence: a check on its own step past its
   warn or bad limit (`candLabels` names the check each code rests on). A
   candidate with no such check is dropped (Ruled out: "no check on its own
   step is past its limit"); the first rule is kept, with low confidence.
2. **Same finding, said twice.** A broad finding gives way to a precise one of
   the same place (`caseCoarse`): `pmax-group`, `na-lun`, `na-lun-nodetail`,
   `pf-volume` and `vast-volume` when any other array finding fired; `pmax-pool`
   when the drives or back-end directors are named; `pmax-srdf-sync` when the
   SRDF directors are; `na-node` and `na-aggr` when a CPU domain or the disks
   are; `na-cp-time` when a finer CP finding fired; `na-cp-deferred-b2b`
   when real back-to-back CPs did; `host-davg` when the array or fabric is; `fab-between` when a switch or
   FI port is; `pmax-fe-port` when `port-one-of-n` is; `pf-degraded` beside
   `pf-rebuild`; `pf-rebuild` and `pf-rebalance` beside `pf-rebuild-unthrottled`; `fi-fault` beside the uplink finding; `host-peer-outlier`
   beside `host-wide`. Its evidence joins the precise one.
3. **Was it there before?** A candidate whose number is no higher than its
   4-week normal (within 20 %) was like that before the VM slowed. It is ruled
   out when a fresh candidate with bad evidence (not downstream of it) is
   there; alone, it stays with low confidence. A flat series (step 6) only
   lowers the confidence: a port at line rate cannot rise past 100 %.
4. **Share.** The milliseconds of the VM's latency the candidate's place
   carries, from the time budget (`budget`, "Where the time goes"): the host
   part, the fabric part (plus the host part: the HBA, FI and the link to the
   switch sit in it), the array part, and the array's own split where it has
   one (the "unexplained" part counts for host and fabric findings: explains up to). ONTAP delay centers place only the delay-center codes (`na-disk`,
   `na-throttle`, ...); PowerMax's split places the host I/O limit, SRDF and
   read misses; any other finding gets the array's whole or unsplit part. Two
   findings in one place both get that part: a share is "explains up to".
   `host-cpu` has no measured share (Aria's disk latency does not hold the
   CPU wait) and is listed as a contributor when its check is bad.
5. **Cause or side effect.** `caseDeps` is the dependency table, upstream to
   downstream along the I/O path and inside the arrays:

   | Upstream | Downstream (side effects) | Why |
   |---|---|---|
   | `pmax-xcopy`, `pmax-group-load` | FE queue, director, port, `port-*`, BE director, write pending, WP limit, group WP, read miss, hot device | the extra I/O fills front end, cache and back end |
   | `pmax-fe-director` | `pmax-fe-port`, `pmax-fe-queue`, `port-*` | a busy director slows its ports and queues |
   | `pmax-drives` | BE director, compression, write pending, WP limit, group WP, pool, read miss | slow drives keep the back end busy and the cache full |
   | `pmax-be-director`, `pmax-compression` | write pending, WP limit, group WP, pool | slow destage piles writes up in cache |
   | `pmax-rdf-director`, `pmax-srdf-sync`, `pmax-srdfa-pacing` | write pending, WP limit, group WP | writes wait in cache for the remote array |
   | `fab-noisy-neighbour` | `port-*`, `pmax-fe-port`, `fab-slow-drain-array`, `fab-overload` | another host fills the array port |
   | `fab-slow-drain-*`, `fab-credit-loss`, `fab-overload` | `fab-timeout-drops` | frames that wait too long for credits are dropped |
   | `fab-crc`, `fab-credit-loss`, `fab-timeout-drops`, `fab-slow-drain-*`, `fab-overload`, `fi-port-errors` | `fab-path-aborts` | dropped or corrupt frames end in aborted I/Os |
   | `fab-slow-drain-host`, `fab-rxwait-host`, `host-hba-one`, `fi-uplink-busy`, `fi-pc-imbalance`, `fi-uplink-down` | `fab-write-host-delay` | a congested or slow host side sends write data late |
   | `fab-timeout-drops`, `fab-path-aborts`, `fab-write-host-delay` | `host-queue`, `host-kavg`, `host-lun-one`, `port-one-of-n` | I/O retried or waiting in the fabric fills the host's queues |
   | `fab-credit-loss`, `fab-crc`, `fab-fec-degrading` | `fab-link-reset` | the link is reset to recover from lost credits or bad bits |
   | `fab-link-reset`, `fab-fec-degrading` | `fab-path-aborts`, `fab-timeout-drops`, `path-dead-events`, `host-scsi-aborts` | frames lost on the link end in aborted I/Os |
   | `fab-slow-drain-host`, `fab-slow-drain-array` | `fab-dirl-active` | the switch rate-limits the port of the slow device |
   | `fab-link-reset`, `fab-fec-degrading`, `fab-dirl-active` | `host-queue`, `host-kavg`, `host-lun-one`, `port-one-of-n`, `fab-write-host-delay` | I/O retried or held back on the link fills the host's queues |
   | `na-slow-disk`, `na-disks-busy`, `na-ems-disk`, `na-ems-aggregate` | back-to-back CP, deferred back-to-back, CP time, `na-suspend`, `na-disk`, `na-aggr`, `na-nvlog` | slow disks make CPs late |
   | `na-snapmirror-transfer`, `na-neighbour` | `na-cpu-*`, disks busy, aggregate, node, `na-data`, `na-disk`, every CP finding | the transfer or neighbour loads CPU and disks |
   | `na-lun-load` | node, `na-cpu-*`, aggregate, disks busy, NVLog-full CPs | the LUN's own extra I/O |
   | `na-cp-nvlog-full` | back-to-back, deferred back-to-back, CP time, `na-suspend`, `na-nvlog` | writes come in faster than CPs finish |
   | `na-aggr` | back-to-back, deferred back-to-back, CP time, `na-suspend` | an aggregate past its optimal point writes each CP late |
   | `na-cpu-wafl`, `na-cpu-raid`, `na-cpu-kahuna` | CP time, deferred back-to-back | a busy CPU builds each CP slowly |
   | back-to-back, deferred back-to-back, CP time | `na-suspend`, `na-nvlog` | writes wait while CPs run into each other |
   | `na-takeover` | `na-node`, `na-cpu-*`, every CP finding, `na-suspend`, `na-nvlog`, `na-data`, `na-frontend`, `na-fcp-port`, `na-indirect`, disks busy, `na-aggr`, `path-dead-events`, `port-one-of-n` | one node carries both nodes' work, and the paths through the taken-over node are gone |
   | `na-aggr-full` | every CP finding, `na-aggr`, disks busy, `na-suspend`, `na-disk` | with little free space each CP reads before it writes and runs long |
   | `pmax-srp-full` | write pending, WP limit, group WP, pool | writes wait for space allocation and pile up in cache |
   | `pf-sdc-disconnected` | `pf-sds-network`, `pf-pool-load`, `host-queue`, `host-kavg` | I/O sent on a stale map fails and is retried |
   | `ocp-path-lost`, `ocp-no-multipath`, `ocp-node-fenced` | `ocp-node-over-device` on the same node | the node's I/O to the PV runs on fewer paths, or none (PV page) |
   | `pf-volume-limit` | `host-queue`, `host-kavg`, `host-wide`, `host-lun-one`, `host-davg` | I/O held back at the cap waits in the host's queues |
   | `pf-rebuild-unthrottled` | `pf-disk`, `pf-pool-load`, `pf-sds-network`, `pf-degraded` | the unthrottled rebuild keeps the disks and SDS network busy |
   | `pf-sds-maintenance` | `pf-disk`, `pf-pool-load`, `pf-sds-network`, `pf-rebalance`, `pf-rebuild`, `pf-degraded`, `pf-rebuild-unthrottled` | the SDSs left carry the data of the one in maintenance |
   | `pf-rebuild`, `pf-degraded`, `pf-rebalance` | `pf-disk`, `pf-pool-load`, `pf-sds-network` | rebuild traffic uses the disks and SDS network |
   | `fab-crc` | `fab-credit-loss`, `path-dead-events` | bit errors lose frames and credits |
   | any fabric or FI fault | `host-queue`, `host-kavg`, `host-lun-one`, `host-hba-one`, `port-one-of-n` | I/O waiting in the fabric fills the host's queues |
   | `host-hba-one` | slow drain and RxWait on its port, `port-one-of-n` | one slow HBA shows on its own path |
   | `host-psp-not-rr` | `port-one-of-n`, `pmax-fe-port`, `host-hba-one`, `fab-overload` | one path carries all the I/O |
   | `path-dead-events` | `port-one-of-n`, `pmax-fe-port`, `host-hba-one`, `host-queue`, `host-kavg` | the paths left carry it all |
   | any array finding | `host-queue`, `host-queue-full`, `host-kavg`, `host-lun-one`, `host-wide` | queues fill because the array is slow; the host's other VMs share it |
   | `host-queue-full` | `host-queue`, `host-kavg` | refused commands queue in the host |
   | `host-thinprov-space`, `host-reservation-conflict`, `host-vmfs-heartbeat` | `host-scsi-aborts`, `host-queue`, `host-kavg`, `host-wide`, `host-peer-outlier`, `host-lun-one`, `host-davg` | refused or unanswered commands are retried and time out in the host |
   | `path-dead-events`, `host-queue-full`, any array or fabric finding | `host-scsi-aborts` | commands time out while paths fail or the array answers slowly |
   | `host-scsi-aborts` | `host-queue`, `host-kavg`, `host-wide`, `host-peer-outlier`, `host-lun-one`, `host-davg` | aborted commands wait for their timeout and are retried |
   | `host-lun-qdepth` | `host-kavg`, `host-queue` | a small device queue |
   | `fi-uplink-down` | `fi-uplink-busy`, `fi-pc-imbalance` | the uplinks left carry the load |
   | any fabric fault, `host-psp-not-rr` | `host-wide`, `host-peer-outlier` | every VM behind that path waits |
   | `host-vm-snapshot` | `host-queue`, `host-kavg` | ESXi queues the delta disk's I/O |
   | `host-vm-swap` | `host-wide`, `host-peer-outlier`, `host-queue` | a host short of memory swaps its VMs to the same datastores |
   | `host-vm-snapshot` | `host-ds-full` | the snapshot's delta files fill the datastore |

   When both ends fire, the downstream gets Role `side-effect` with `Of` the
   upstream, and is never the verdict, unless its series rose at least 3
   minutes before the upstream's (then it stays a candidate and its Timing
   says so).
6. **Timing.** When more than one candidate is left, SANset reads when they
   rose: one range query for the VM's own latency and one per candidate, at
   most 3 (2 hours at 1-minute steps, `timingQ`: PowerMax FE and BE
   directors, ports, drives, pool, write pending, SRDF directors, the group's
   XCOPY, IOPS, pacing, limit and write response, the VM's outstanding I/O and
   CPU ready, MDS TxWait, credit loss and utilisation). A rise is a clear step
   (change point explaining half the variance, 1.3x up); its time is where
   the series first passes the middle of the step. ONTAP, PowerFlex, FI and
   ESXi codes have no timing query yet: "no timing data", and the dependency
   table decides alone.
7. **The top.** Among candidates that are neither ruled out nor side effects,
   the largest share wins; candidates within 80 % of it tie, and the first in
   rule order wins the tie (a catch-all only when nothing precise ties). When
   the top is not the first rule that fired, the detail starts with why ("The
   array's front end ... , but that follows from this (it rose 6 min after
   it).").
8. **Roles.** The top is `cause`. Another candidate with a real share (15 %
   of the VM's latency or 1 ms) and bad evidence, or warn evidence carrying
   25 % (or a workload finding), is `contributor`. The rest go to Ruled out:
   "off, but carries little of the VM's latency".
9. **Confidence** (Verdict.Confidence is the top's): **high** ("Sure") = bad
   evidence, half the latency or more, and timing that agrees (rose before or
   with the VM) or no rival; **low** ("Possible") = a catch-all, a candidate
   as high as its normal, a cause with a rival of similar share (within 20 %),
   or no evidence of its own; **medium** ("Likely") otherwise, and a high
   whose series did not rise with the VM's drops to medium. A side effect is
   high when its timing confirms it (rose after its upstream), else medium.
10. **Ruled out and missing.** RuledOut lists every step with data where
    nothing is off, with its worst numbers ("Switch ports, array side: 4
    checked; utilisation at most 52% (limit 90%), ..."), and every candidate
    dropped, with why. Missing lists what would decide: the catch-all's blind
    spot, steps with no samples, NotCollected, and "which rose first" when the
    top has no timing.

The panel shows the confidence in plain words under the verdict, then "Also
contributing" and "Side effects (not the cause)" with share and timing, then
"Ruled out" and "Missing to be sure" folded.

## Home: root causes for the whole estate

Home groups slow storage the same way, cheaply, for every object at once (`internal/api/rootcause.go`):
a PowerMax array whose FE directors are past their "bad" % busy, a PowerFlex pool (rebuilding or not), an
ONTAP aggregate, slow-drain or busy host ports, then lone slow storage groups (one row per array when it has
three or more). One row each. A slow VM goes under the first cause on its path in that order, else the host
side. VM counts per row come from the topology, so rows stay while Aria is down.
A slow VM with a device on no array SANset knows (an array it does not read, or one whose
inventory has not come in yet, such as a Unisphere down since the collector started) gets no
cause rather than "host side": the storage SANset cannot see is not ruled out.
Slow groups whose reads stay under the slow line also go to one row per array with write pending at 70 % or
more, or per SRDF/S RDF group whose write time is 1 ms or more and half the group's write time (no 28-day
normal estate-wide). These rows take their groups, so they do not show again as lone groups.

## PowerMax: inside the array

PowerMax measures its own response time, so "the array is slow" says nothing about where. The deeper checks
split it by the parts of the array Unisphere reports on (`internal/api/diagnose_pmax_deep.go`):

| Where | What says so | Plain why |
|---|---|---|
| Front end (`array-front-end`) | FE director % busy, queue depth used | the directors that take the I/O in are busy, or their queues are full |
| Cache (`array-cache`) | write pending % of cache, limit hits, group write pending | writes land in cache; near a limit (array or per device) PowerMax holds new writes back |
| Back end (`array-back-end`) | back-end director % busy, drive response time, read hit % and read miss time | reads that miss the cache and writes being destaged go through the back-end directors to the drives |
| Processors (`array-cpu`) | back-end directors busy with most requests compressed | compression and decompression take the directors' time |
| Replication (`replication`) | SRDF/S write time, SRDF director % busy, SRDF/A write pacing delay | a synchronous write waits for the remote array; SRDF/A only slows writes when pacing kicks in |
| Limit (`limit`) | time over the host I/O limit, delay it adds per I/O | a setting holds the I/O back on purpose |
| Workload (`workload`) | IOPS against normal, VAAI XCOPY | the group is asked for more (or copies inside the array) |
| One device (`array`) | slowest device against the group | one hot LUN hides in the group's average |

The latency budget splits the PowerMax part where a number allows: slow reads into cache hits and misses
(`% read miss × read miss response time`), writes into the host I/O limit's delay, SRDF/A pacing, SRDF/S and the rest.
Order: the FE director, then its queues; the back-end directors (compression first when it is the load) and the
drives before the pool (more precise); array write pending over its % before limit hits in bursts, a group at its
own limit and busy SRDF directors, then SRDF/S; then pacing, XCOPY, read misses and a hot device before "the
workload grew" and "the group alone" (read misses and a hot device give way to an IOPS rise and to a larger
host-side delay). Not read on purpose: RDF ports (another call per array; the SRDF directors carry the same
signal), and SnapVX copy cost (Unisphere has no performance number for it: the snapshot count is shown).

## Research behind the causes

- PowerMax: high write response with high write pending points at the back end;
  low write pending with slow writes points at the front end (FA CPU), and
  short bursts can saturate it for a second or two
  ([Dell community](https://www.dell.com/community/en/conversations/symmetrix/write-times-and-write-pending-correlation/647f0a23f4ccf8a8defbb665)).
  Host I/O limits delay I/O on purpose. SRDF/S adds the remote write to every write.
  Both write pending and SRDF/S slow writes only: reads come from cache or local
  disk, so slow writes with normal reads point at them.
- PowerFlex: rebuild and rebalance compete with application I/O
  ([KB 000059280](https://www.dell.com/support/kbdoc/en-qa/000059280/vxflex-rebuild-and-rebalance-impacting-front-end-io-workload));
  excessive data role switching causes latency
  ([KB 000450312](https://www.dell.com/support/kbdoc/ru-tm/000450312/excessive-data-role-switching-causes-io-latency-and-errors));
  writes are mirrored SDS to SDS and reads are not, so slow writes with normal
  reads point at the SDS-to-SDS network
  ([KB 000223654](https://www.dell.com/support/kbdoc/en-ie/000223654/powerflex-write-performance-issues)).
  Per-SDC volume limits (`pf-volume-limit`: goscaleio `MappedSdcInfo` limitIops / limitBwInMbps,
  [Dell Terraform docs](https://dell.github.io/terraform-docs/docs/storage/platforms/powerflex/product_guide/resources/sdc_volumes_mapping/));
  rebuild/rebalance I/O priority left at unlimited after upgrades (`pf-rebuild-unthrottled`,
  [KB 000186547](https://www.dell.com/support/kbdoc/en-qa/000186547/powerflex-performance-settings-that-should-be-set-before-and-after-rcm-upgrades));
  instant vs protected maintenance (`pf-sds-maintenance`,
  [Dell infohub](https://www.dell.com/en-us/infohub/articles/dell-powerflex-maintenance-modes)).
  Research notes: docs/research/kb-2026-12-12/dell.md (candidates 3 to 5).
- ONTAP: every delay center and what it means
  ([NetApp KB](https://kb.netapp.com/on-prem/ontap/Perf/Perf-KBs/What_are_the_Delay_Centers_from_different_performance_monitoring_tools)),
  QoS limits ([KB](https://kb.netapp.com/on-prem/ontap/Perf/Perf-KBs/QoS_Limits_causing_high_volume_latency)),
  network delay in FC SANs ([KB](https://kb.netapp.com/on-prem/ontap/Perf/Perf-KBs/Network_latency_in_a_Fibre_Channel_SAN_environment)),
  FC port counters and LUN alignment in Harvest
  ([ONTAP metrics](https://netapp.github.io/harvest/26.02/ontap-metrics): `fcp_threshold_full`, `fcp_util_percent`, `lun_write_partial_blocks`).
- MDS fabric: TxWait counts 2.5 µs at zero transmit credits (slow drain), RxWait
  shows congestion spreading, fast flash arrays can over-utilise links
  ([Cisco](https://www.cisco.com/c/en/us/td/docs/dcn/whitepapers/identifying-san-congestion-victims-with-cisco-mds-rxwait-counter.html)).
- Array state: a node
  after a takeover serves its partner's load
  ([NetApp KB](https://kb.netapp.com/on-prem/ontap/OHW/OHW-KBs/Node_experience_high_latency_or_appears_unresponsive_after_taking_over_its_partner));
  a nearly full aggregate makes CPs long
  ([NetApp KB](https://kb.netapp.com/on-prem/ontap/Perf/Perf-KBs/Performance_impact_due_to_low_aggregate_free_space));
  a PowerMax SRP past 95 % allocates synchronously
  ([Dell KB 000190439](https://www.dell.com/support/kbdoc/en-us/000190439/powermax-and-vmax-all-flash-storage-resource-pool-srp-effective-used-capacity-threshold-alert));
  an ESXi SDC that lost the MDM fails I/O after an SDS change
  ([Dell KB 000193693](https://dell.com/support/kbdoc/en-ws/000193693/powerflex-esxi-sdc-loses-connectivity-after-mdm-failover)).
  Timeout discards are frames dropped after the congestion-drop (500 ms) or no-credit-drop timeout; Cisco's edge
  sample alerts at 50 ([Cisco white paper](https://cisco.com/c/en/us/td/docs/dcn/whitepapers/monitoring-and-alerting-in-san-fabric-with-mds9000-and-ndfc.html)).
  SAN Analytics counts aborts and failures per ITL
  ([flow metrics](https://www.cisco.com/c/en/us/td/docs/switches/datacenter/mds9000/sw/8_x/config/san_analytics/cisco-mds9000-san-analytics-telemetry-streaming-config-guide-8x/flow-metrics-appendix.html),
  [fnic aborts FAQ](https://www.cisco.com/c/en/us/support/docs/storage-networking/fiber-channel/214516-faq-fnic-aborts.html)),
  and on 9.2(2)+ splits a write into the array's wait to ask for data and the host's wait to send it: high ECT with
  normal DAL and a high host delay is not the array
  ([Cisco blog](https://blogs.cisco.com/datacenter/cisco-mds-64g-san-analytics-architecture-evolution),
  [BRKDCN-3645](https://www.ciscolive.com/c/dam/r/ciscolive/global-event/docs/2023/pdf/BRKDCN-3645.pdf)).
  Link resets (OLS, NOS, LRR) lose the frames in flight and are counted in `show interface counters detailed`; Cisco's
  sample alerts on link resets and link, sync and signal loss rising
  ([Cisco white paper](https://cisco.com/c/en/us/td/docs/dcn/whitepapers/monitoring-and-alerting-in-san-fabric-with-mds9000-and-ndfc.html),
  [MDS congestion counters](https://www.cisco.com/c/en/us/support/docs/storage-networking/mds-9000-nx-os-san-os-software/226524-understanding-mds-congestion-counters.html)).
  On 32G/64G links FEC corrections rise before CRC errors
  ([SFP troubleshooting](https://www.cisco.com/c/en/us/support/docs/storage-networking/mds-9000-fabricware-software/212910-troubleshoot-small-form-factor-pluggable.html)).
  DIRL (8.5(1)+) rate-limits a port it judges congested, the whole port, so on an FI uplink every host behind it
  ([NX-API fpm](https://developer.cisco.com/cisco-mds-9000-series-nx-api-reference/latest/fpm),
  [Cisco blog](https://blogs.cisco.com/datacenter/san-congestion-innovation-with-cisco-dirl/)).
  Research notes: cisco.md 3, 5, 9 of 2026-12-12 (docs/research/kb-2026-12-12/cisco.md).
- ESXi: DAVG (device), KAVG and QAVG (queued in the kernel), queue depth
  ([Broadcom KB 1008205](https://knowledge.broadcom.com/external/article?legacyId=1008205)).
- VM configuration (research notes vmware.md 1, 4, 5, 11 and crosslayer.md 4, 5 of 2026-12-12): snapshots
  ([Broadcom KB 318825](https://knowledge.broadcom.com/external/article/318825/best-practices-for-using-vmware-snapshots.html)),
  per-disk IOPS limits no longer shown in the vSphere 8 client
  ([William Lam](https://williamlam.com/2023/06/vsphere-ui-behavior-change-for-vm-disk-i-o-shares-limits-in-vsphere-8-x.html),
  [StorageIOAllocationInfo](https://developer.broadcom.com/xapis/virtual-infrastructure-json-api/8.0.3/data-structures/StorageIOAllocationInfo/)),
  memory swapping ([vSphere monitoring](https://docs.vmware.com/en/VMware-vSphere/8.0/vsphere-monitoring-performance/GUID-6DEE1DAB-50E2-4906-9564-2F5B02876A5A.html)),
  a full datastore ([Broadcom KB 318352](https://knowledge.broadcom.com/external/article?articleNumber=318352)).
- ESXi log, host side: SCSI aborts and resets
  ([KB 446792](https://knowledge.broadcom.com/external/article/446792/high-storage-latency-and-scsi-io-aborts.html)),
  thin pool out of space ([KB 391999](https://knowledge.broadcom.com/external/article/391999/vms-freeze-due-to-out-of-space-issue-wit.html),
  [KB 343252](https://knowledge.broadcom.com/external/article/343252/space-utilization-on-thinprovisioned-dev.html)),
  ATS heartbeat miscompares ([KB 326437](https://knowledge.broadcom.com/external/article/326437/esxi-host-loses-connectivity-to-a-vmfs-d.html)),
  reservation conflicts ([KB 323126](https://knowledge.broadcom.com/external/article/323126/resolving-scsi-reservation-conflicts.html)).
- OpenShift PVs (`ocp-*`, [research/kb-2026-12-12/ocp.md](research/kb-2026-12-12/ocp.md) #1, #2, #3, #5, #13): node-side
  diskstats and udev ids from node-exporter ([diskstats_linux.go](https://github.com/prometheus/node_exporter/blob/master/collector/diskstats_linux.go)),
  DM-MPIO on RHCOS required by Dell CSM and Trident ([CSM PowerMax prerequisites](https://dell.github.io/csm-docs/docs/getting-started/installation/openshift/powermax/prerequisite),
  [Trident worker node prep](https://docs.netapp.com/us-en/trident/trident-use/worker-node-prep.html)),
  [multipath troubleshooting](https://docs.redhat.com/en/documentation/Red_Hat_Enterprise_Linux/8/html/configuring_device_mapper_multipath/troubleshooting-dm-multipath),
  stale attachments and force detach ([Red Hat 3568581](https://access.redhat.com/node/3568581),
  [Trident force detach](https://docs.netapp.com/us-en/trident/trident-reco/force-detach.html)),
  fencing taints ([CSM resiliency](https://dell.github.io/csm-docs/v2/resiliency/design)).

## Inside the 5 minutes (VM page chart)
Aria gives a VM 5-minute averages, and an average hides a 20-second stall. The VM page's disk chart (latency, IOPS,
throughput) draws, besides the average ("average of 5 min"), the worst 20-second sample of each 5 minutes where the
site's Aria keeps one ("worst 20 s in each 5 min (Aria)", a dashed line with the space down to the average shaded;
docs/sources.md, "Peaks"). Without peak keys a grey note says "this Aria keeps no peak values; showing 5-min averages".

The "Array, every 1 min" toggle (latency) overlays the VM's devices as the arrays measure them, at each source's own
pace: NetApp LUNs through Harvest every minute, PowerMax devices (their storage group when the device has no numbers
of its own) and PowerFlex volumes every 5 minutes, plus the SAN fabric's exchange completion time (MDS SAN Analytics)
of the flows between the host's HBAs and the device's array ports where the switches measure them.
`GET /api/vms/{vc}/{name}/arrayview?range=6h` reads only VictoriaMetrics: at most 6 devices, the 4 slowest returned,
step = the source's resolution when the range is 6 h or less. Each device is a chip under the chart to turn on or off.

## What it cannot see

- Which virtual disk of the VM is slow: Aria's per-virtual-disk metrics (`virtualDisk:<scsiX:Y>|...`) are instanced metrics
  off in Aria's default policy, and neither Aria nor the kuparashit export maps a virtual disk to its datastore or RDM. The
  per-LUN step on the host stands in: one of the VM's LUNs far slower than its others names that LUN (`host-lun-one`).
- Per-path I/O latency: Aria has per HBA and per LUN, not per path. One slow HBA names its path (`host-hba-one`).
- ESXi KAVG is the latency budget's host layer where it is read (docs/latency-budget.md); without it the host
  side stays in "unexplained".
- ESXi DAVG/KAVG/QAVG: read from Aria per LUN where its policy collects host disk instance metrics
  (`sanset_esx_lun_*`, off by default in Aria). Then the step "ESXi latency on <host> (Aria)" shows them, and a slow
  VM with high KAVG or QAVG is put on the host (queues, case `host-kavg`), a high DAVG on the storage side
  (fabric or array, case `host-davg`), once nothing on the SAN was named. Without them the host is judged by the
  VM-minus-array gap, its outstanding I/O, CPU ready and the other VMs on the host.
- PowerMax per-device latency: the storage group stands in (the device page
  reads one device on demand). Write pending is per array, SRDF/S time per RDF group.
- PowerFlex SDC-SDS network, SDS CPU and role switching: not in the REST API.
- ONTAP delay centers need Harvest's WorkloadDetailVolume template; without it node
  and aggregate headroom stand in. Harvest 25.02 and later no longer ship it (NetApp
  dropped it as costly), but the collector still reads it. The chart brings its own
  copy (`sanset_workload_detail_volume.yaml`, at the perf interval). With a Harvest of
  your own, copy the `restperf-workload-detail-volume.yaml` block of
  `deploy/helm/sanset/templates/harvest.yaml` to `conf/restperf/9.12.0/sanset_workload_detail_volume.yaml`
  and add `WorkloadDetailVolume: sanset_workload_detail_volume.yaml` to the RestPerf objects.
  Harvest exports it as `qos_detail_resource_latency{resource=...}`.
- SAN Analytics on switches without the feature: the flows step is left out.
- Latency per vHBA inside the FI: UCS keeps no such counter; the FI step judges the
  uplinks (state, load, errors, faults). On UCS Central 2.0 and later, which keeps no
  port counters, load and errors come from the MDS port each uplink lands on (the panel
  says so).

## Inputs

- Unisphere `systems/{id}/ports` (hourly) maps a zoned target WWPN to its FE port id, in `pmax_ports`.
- Unisphere Array category, one call per array per cycle: `PercentCacheWP` and `WPCount`
  (`sanset_powermax_array_percent_cache_wp`, `sanset_powermax_array_wp_count`). RDFS category, one call per
  array with a synchronous or Metro RDF group: `ResponseTime` per RDF group (`sanset_powermax_rdfs_response_time`).
  Key names are site assumptions in the probe's field check; the first of a few alternatives present wins
  (`internal/sources/unisphere/writepend.go`). Best effort: a failed call never fails the cycle. The group's
  RDF group and mode come from the hourly replication read (`sanset_powermax_srdf_state`).
  Write pending limits are fixed for now (50 / 70 %), not on the Settings screen.
- PowerMax inside the array (`internal/sources/unisphere/deep.go`, names checked against PyU4V 10.5
  `performance_category_map.py`, docs/vendor/powermax-performance.md): StorageGroup `PercentReadHit` (else
  `HostReadHits / HostReads`), `ReadMissResponseTime`, `AvgQOSDelayPerIO`, `AvgWritePacedDelay`, `WPCount`,
  `MaxWPThreshold`, `VAAIXCopyMB`, `PercentCompressedTracks` (same call; `sanset_powermax_storage_group_*`);
  Array `SystemWPEvents`, `DeviceWPEvents`, `SystemMaxWPLimit` (same call); FEPort `AvgIOSize` (same call);
  BEDirector `PercentBusy`, `Reqs`, `CompressedReqs` and DiskGroup `ResponseTime`, `ReadResponseTime`, `PercentBusy`
  (one call each per array per cycle); RDFDirector `PercentBusy`, `AvgIOServiceTime` (one call per array with
  SRDF/S or Metro). A category refused with a 4xx is not asked again on that array for a day. The probe's field
  check lists the names each answer sent. All-only names (`PercentReadHit`, `ReadMissResponseTime`,
  `MaxWPThreshold`, `VAAIXCopyMB`, `CompressedReqs`) are missing while a slow array is read KPI-only; their checks
  are then left out.
- MDS: "transmit B2B credit transitions to zero" (`sanset_mds_port_tx_credit_zero_total`).
- Unisphere FEPort, FEDirector, StorageGroup and SRP categories (`PercentBusy`,
  `QueueDepthUtilization`, `WriteResponseTime`, `HostIOs`,
  `HostIOLimitPercentTimeExceeded`, `ResponseTime`).
- Aria: `virtualDisk|vDiskOIO` and `cpu|readyPct` (`sanset_vm_outstanding_io`, `sanset_vm_cpu_ready_pct`).
- Aria, ESXi hosts (docs/vendor/aria.md): per HBA `storageAdapter:<vmhba>|totalReadLatency_average`, `totalWriteLatency_average`,
  `numberRead/WriteAveraged_average`, `queueLatency_average` (`sanset_esx_hba_*`); per LUN `disk:<naa>|deviceLatency_average`,
  `kernelLatency_average`, `queueLatency_average`, `totalLatency_average` (`sanset_esx_lun_*`) and, once an hour in the same
  stats queries, `disk:<naa>|maxQueueDepth_average` (`sanset_esx_lun_queue_depth`, re-sent every cycle; only when the host
  lists it). No new call: the host stats queries stay at 100 hosts each (13 per Aria at site scale, with or without the key).
- MDS: `sanset_mds_port_rxwait_total` (already pulled; NX-OS 9.3(2)+ on 64G ports, 9.4(5) in plain show interface, absent on
  8.x), member port utilisation of port-channels, and SAN Analytics per-initiator IOPS from the flows set (no new query to a switch).
- MDS link causes (round 2, new fields and one command): `sanset_mds_port_link_resets_total` (OLS + NOS + LRR in and
  out), `_link_failures_total` (link failures, loss of sync, loss of signal), `_fec_corrected_total`,
  `_fec_uncorrected_total`, all from the counter answers already read every 5 minutes (keys matched loosely per release:
  `sanset probe` lists them; site capture still needed), and `sanset_mds_port_dirl_rate_percent` /
  `sanset_mds_dirl_limited_ports` from `show fpm ingress-rate-limit status`, joined into the 5-minute counter call only
  on switches at NX-OS 8.5(1)+ whose newest config copy turns DIRL on (docs/mds.md, "DIRL state").
- PowerFlex: pool rebuild, rebalance and degraded capacity, and per-SDS disk write latency (devices and SDSs read hourly).
- PowerFlex settings and maintenance (`diagnose_pflex_risk.go`): the mapping limits of the VM's volumes on its host
  (topology `pflex_maps.limit_iops` / `limit_mbps` via `PFLimitsOnHost`, hourly Volume list), the pools' `rebuildIoPriorityPolicy` and
  `rebalanceIoPriorityPolicy` (`pflex_pool_more`, same hourly pool list), the pools' SDSs with `maintenanceState` and
  `maintenanceType` (`pflex_sds_more`, `pflex_sds_mtype`, same hourly Sds list): two SQLite reads; one query
  (`sanset_powerflex_volume_{read,write}_bytes_per_second`, 15-minute average) only when a mapping has a limit.
- Unisphere StorageGroup `HostMBs`, `HostReads`, `HostWrites` and Harvest `lun_read_ops`, `lun_write_ops`,
  `lun_read_data`, `lun_write_data` (I/O size): site assumptions, in the probe's field check. When a name differs,
  the size or read share is not shown.
- vCenter direct (vcenter source, docs/vcenter.md "VM configuration"): `sanset_vcenter_vmconf_vms{vc}` (the vCenter's
  VM configuration is read: without it the step is left out), `sanset_vm_snapshot_depth`, `count_over_time` of it over
  7 days (5-minute cycles: time on a snapshot),
  `sanset_vm_mem_swapin_mbps`, `_swapped_mb`, `_balloon_mb`, and `sanset_datastore_free_bytes`,
  `_capacity_bytes` of the VM's datastores. Seven instant reads of the VM's own series and datastores.
- ESXi syslog (only with events on, docs/events.md): vmkernel NMP lines with `H:0x.. D:0x.. P:0x..` and
  `naa.` / `vmhbaN:C:T:L`, vobd `pathstate.dead`, `redundancy`, `apd`, `permanentloss`, "Lost access to volume".
  The step "ESXi log (syslog)" shows per device QUEUE FULL, dead paths, APD/PDL and other failed commands.
  Host-side lines (docs/events.md): aborts and resets (`H:0x5`, `H:0x8`, "state in doubt", "Power-on Reset",
  "Cancelled from device layer"), thin pool sense `0x6 0x38 0x7` / `0x7 0x27 0x7` and vob `thinprov.atquota`,
  VMFS heartbeat ("ATS Miscompare", "HB at offset ... timed out", `vmfs.heartbeat.*`, sense `0xe 0x1d 0x0`), and
  `D:0x18` reservation conflicts; the step shows each only when logged. Raw-device sharing (`luns.rdm_vm_count`,
  topology) excludes guest-cluster disks from reservation conflicts.
- UCS (docs/ucs.md): `sanset_ucs_fc_port_rx_bytes_total`, `_tx_bytes_total`, the error counters
  (`crc_errors`, `rx_discards`, `tx_discards`, `link_failures`), `sanset_ucs_fc_uplink_speed_gbps`,
  `sanset_ucs_fault`; uplink state, port-channel and pinning from the topology; the MDS end from
  `sanset_mds_port_*` of the port the uplinks' pWWN logged in on.
- Harvest, in the same VictoriaMetrics: `lun_labels`, `lun_avg_write_latency`,
  `lun_avg_read_latency`, `lun_total_ops`, `lun_remote_ops`, `lun_queue_full`,
  `lun_write_partial_blocks`, `fcp_util_percent`, `fcp_threshold_full`,
  `qos_detail_resource_latency`, `volume_labels`, `headroom_cpu_*`, `headroom_aggr_*`.
- Harvest, inside the node (all in Harvest's default templates, docs/vendor/harvest.md "Inside the node"):
  `node_cpu_busy` (or KeyPerf's `node_avg_processor_busy`), `node_cpu_domain_busy{metric}` now and its 4-week
  median, `wafl_cp_count{metric}`, `wafl_total_cp_util`, `wafl_cp_phase_times{metric="P2_FLUSH"}` per owning
  node; `fcp_invalid_crc`, `fcp_invalid_transmission_word`, `fcp_link_failure`, `fcp_loss_of_sync`,
  `fcp_loss_of_signal` (one query, worst poll of the hour); `aggr_disk_busy`, `aggr_disk_max_busy` and
  `volume_total_ops` (now and 4-week median) per aggregate; `snapmirror_labels{relationship_status="transferring"}`.
  Ten queries per diagnosis with NetApp LUNs, all filtered to the VM's clusters, nodes and aggregates.
- Array state (`internal/api/diagnose_arrays.go`, no new call to any source): `node_labels{state, ha_partner}` of the
  LUNs' nodes, then of their partners, and Harvest's `node_new_status` (the reads takeover.go makes, filtered to those
  nodes); `aggr_space_used`, `aggr_space_total` of the LUNs' aggregates; `sanset_powermax_srp_used_bytes`,
  `_capacity_bytes` of the VM's arrays; the host's SDC state from the topology (`pflex_sdcs`). Five more queries with
  NetApp LUNs (one more read round for the partners), two with PowerMax groups, one SQLite read with PowerFlex volumes.
  sansim fault modes (internal/sim/faults_arrays.go): `ontap-takeover` (ntap-01-02 taken over in ontap-rest's node
  list, Harvest `health_ha_alerts` on ntap-01-01), `ontap-aggr-full` (aggr1_01 at 93 %), `unisphere-srp-full` (the
  first array's SRP_1 at 96 %), `powerflex-sdc-disconnected` (the first ESXi SDC of the first system); the state only,
  so combine them with `-day bad` for slow VMs there.
  sansim fault modes for the PowerFlex settings causes (internal/sim/dellrisk.go): `powerflex-volume-limit` (system 0's
  volume 1: every mapping limitIops 1000, the volume at 97 % of 1000 x its mappings, 8 ms), `powerflex-rebuild-unthrottled`
  (the bad day's rebuilding 4.x system: rebuild policy unlimited; with `-day bad`), `powerflex-sds-maintenance`
  (system 0's SDS in maintenance in instant maintenance; with `-day bad`), and for the checks `powerflex-rebuild-disabled`
  and `unisphere-metro-bias` (internal/sim/metro.go).

- OpenShift PV page (`internal/api/diagnose_ocp.go`, docs/openshift.md "Node paths and latency"): topology
  `ocp_node_luns`, `ocp_node_attached`, `ocp_node_fenced` (one SQLite read each, filtered to the PV and its
  cluster) and, per device of the PV under multipath, two queries `last_over_time(sanset_ocp_node_dev_await_ms|_iops
  {instance=<cluster>,naa=<device>}[15m])`. The array side is the page's own latency numbers. Site assumptions:
  node-exporter's `instance` label is the node name (or a `node` label is set), and it sees /run/udev (serial and
  path labels). sansim fault modes (internal/sim/faults_ocp_nodes.go, on ocp-1): `ocp-node-over-device`,
  `ocp-path-lost`, `ocp-no-multipath`, `ocp-node-fenced`, `ocp-attach-stale`.

## Demo VMs (`internal/demo`)

One VM per cause. A case VM keeps its own name (`app-1373`, `exch-mbx240`, ...):
nothing on the pages names the cause. The map from case to VM is private to the
demo: `Estate.Scenarios` (VM, `Cause`, `Key`, story) and `Estate.ScenarioVM(key)`,
which tests and the AI evaluation suite use. The case volumes and pools are
numbered too (`vol_esx_31` and up, `SP_02` and up, `vol_etl_01`). The original
five keep their names: ora-prod-db71, sql-prd-01, web-017, vdi-a-0014 and the
slow-drain host's VM.

| Case (`Scenario.Key`) | Cause |
|---|---|
| pmax-fe-director | `pmax-fe-director` (ora-prod-db71: RMAN backup on SG_ORA_RAC) |
| pmax-io-limit | `pmax-io-limit` (sql-prd-01) |
| host-guest | `host-guest` (web-017) |
| clean | healthy, one HBA logged out (vdi-a-0014, no redundancy) |
| fab-slow-drain-host | `fab-slow-drain-host`: TxWait 17 % on every member of the FI's F port-channel toward the host (NPV: a UCS domain of its own) |
| fab-credit-loss | `fab-credit-loss`: credit loss on one member of the FI's F port-channel |
| fi-port-errors#mds | `fi-port-errors`: 420 CRC errors an hour at the MDS end of one FI uplink (Rx -11.6 dBm); in NPV that link is an FI uplink |
| fab-rxwait-host | `fab-rxwait-host`: RxWait 12 % on every member of the FI's F port-channel |
| fab-overload | `fab-overload`: the switch port facing a NetApp LIF pair of the case's own (lif_fc_a21/b21) at 95 % with TxWait |
| fab-crc | `fab-crc`: 420 CRC errors on the switch port facing a NetApp LIF of the case's own (lif_fc_a22), Rx under its warning level |
| pmax-group#large-io | `pmax-group` with 256 KB I/O (the large-I/O line) |
| host-peer-outlier | `host-peer-outlier`: two VMs left on the host, both slow, the other hosts on the group fine |
| na-fab-slow-drain | `fab-slow-drain-array` on a NetApp LIF port |
| fi-uplink-down | `fi-uplink-down`: FI-B port-channel 20 on 6 of 8, two uplinks down, a major UCS fault, the 6 left at 82 % |
| fi-uplink-busy | `fi-uplink-busy`: FI-A uplinks at 92-94 % |
| fi-port-errors | `fi-port-errors`: 420 CRC errors an hour on one FI-B uplink, at the FI end |
| fi-fault | `fi-fault`: a major UCS fault on one FI-A uplink, counters clean |
| pmax-fe-queue, pmax-be-director, pmax-compression, pmax-drives, pmax-wp-limit, pmax-rdf-director | the array-wide PowerMax causes, each on an array of its own |
| pmax-sg-write-pending, pmax-srdfa-pacing, pmax-xcopy, pmax-read-miss, pmax-hot-device | the group PowerMax causes; read-miss is slow on reads only, hot-device's slow device is the VM's own datastore device |
| fi-pc-imbalance | `fi-pc-imbalance`: FI-B port-channel, one MDS member at about 80 %, the other seven at 11 % |
| host-hba-one | `host-hba-one`: vmhba3 at 25x vmhba2 |
| host-lun-qdepth | `host-lun-qdepth`: its datastore LUN at queue depth 16, QAVG 6 ms |
| host-lun-one | `host-lun-one`: an RDM at 40 ms DAVG, its datastore 1-3 ms |
| fab-noisy-neighbour | `fab-noisy-neighbour`: a VM on another host does enough I/O that its HBA's flow carries twice what every other flow on the array port does together; the VM's flows lose 5 ms |
| host-vm-snapshot | `host-vm-snapshot`: 3 delta disks, on a snapshot about 5 days (vCenter read directly: vcsa-prod-03, as the next two) |
| host-vm-swap | `host-vm-swap`: 3.2 MB/s read back from the swap file, 5 GB swapped, 1.5 GB ballooned |
| host-ds-full | `host-ds-full`: its datastore 97 % full, no other case VM on it |
| na-takeover | `na-takeover`: LUN on ntap-01-31, its HA partner ntap-01-32 taken over since the incident |
| na-aggr-full | `na-aggr-full`: aggr1_33 (ntap-01-33) 93 % full, the volume's time in WAFL suspends (`na-suspend` a side effect) |
| pmax-srp-full | `pmax-srp-full`: its array's SRP at 96 %, group writes slow, reads normal |
| pf-sdc-disconnected | `pf-sdc-disconnected`: its host's SDC Disconnected, its PowerFlex volume slow |
| pf-volume-limit | `pf-volume-limit`: its volume's mapping caps its host at the volume's usual IOPS, the volume runs at it (the pf-volume case's host now has room) |
| pf-rebuild-unthrottled | `pf-rebuild-unthrottled`: its pool rebuilds at 220 MB/s with rebuild I/O priority `unlimited` |
| pf-sds-maintenance | `pf-sds-maintenance`: an SDS of its pool (PD-M) in instant maintenance, its volume slow |
| fab-timeout-drops | `fab-timeout-drops`: 60 timeout discards an hour on the host's fabric A switch port (toward its FI), no TxWait |
| fab-path-aborts | `fab-path-aborts`: 18 aborted I/Os per 15 minutes on its fabric A HBA's first path, its other paths clean |
| fab-write-host-delay | `fab-write-host-delay`: on one fabric A path the host takes 4.5 ms to send write data after XFER_RDY; the path loses 5 ms outside the array |
| fab-dirl-active | `fab-dirl-active`: DIRL holds the host's FI port-channel (fabric A) at 40 %, TxWait clean; a UCS domain of its own (two more domains are kept in the full estate) |
| fab-link-reset | `fab-link-reset`: one member of the host's FI port-channel re-initialises 6 times an hour, no credit loss, no CRC |
| fab-fec-degrading | `fab-fec-degrading`: one member of the host's FI port-channel corrects 24,000 FEC blocks an hour against a usual 600 and fails 3, no CRC |
| host-scsi-aborts, host-thinprov-space, host-vmfs-heartbeat, host-reservation-conflict | the ESXi log causes, each on a host of its own (cases_esxlog.go) |
| ocp-node-over-device, ocp-path-lost, ocp-no-multipath, ocp-node-fenced, ocp-attach-stale | not VMs: one PowerMax PV each on ocp-prod-01, on workers 21, 22, 23, 24 and 20 that no other PV uses (`Estate.PVScenarios`, cases_ocp.go; its PV page names the cause, TestDemoPVDiagnosis): 18 ms on the node with the array under 1 ms; 2 of 4 paths; 4 sd devices, no multipath; out-of-service taint; still attached to worker-20 for 2 hours while its pod runs on worker-03 |
| &lt;code&gt; | every other code in the table above, with the same key |
| combo-xcopy-feq | cause `pmax-xcopy`; side effect `pmax-fe-queue` (FE director queues fill 8 min after the copies start) |
| combo-drives | cause `pmax-drives`; side effects `pmax-be-director` (+6 min), `pmax-write-pending` (+10 min) |
| combo-rdf-wp | cause `pmax-rdf-director` (SRDF/S, writes only); side effect `pmax-write-pending` (+8 min) |
| combo-decoy-offpath | cause `pmax-group`; decoys `pmax-fe-port`, `pmax-fe-director`: a port of another director on the same array at +62 %, not on the VM's paths |
| combo-fast-warning | `clean`: back-end directors at 88 % on its array, the VM at its normal; decoy `pmax-be-director` |
| combo-array-hostq | cause `pmax-group`; side effect `host-queue` (outstanding I/O 96 piles up 4 min later) |
| combo-iolimit-drain | cause `pmax-io-limit` (group 4.4 ms, host I/O limit 76 %: about 4.75 ms of QOS delay, 60 % of the VM's 7.6 ms); also `fab-slow-drain-host` (TxWait 8 % on every member of the FI's port-channel; the 2.5 ms, 30 %, the array does not account for), same start. The drain stays under 70 % of the limit's share and over 25 % of the VM's latency at any moment of the week (demo `TestComboIOLimitDrainShares`) |
| combo-na-disk-cp | cause `na-slow-disk`; side effect `na-back-to-back-cp` (+8 min), node ntap-01-21 |
| combo-na-sm-wafl | cause `na-snapmirror-transfer`; side effect `na-cpu-wafl` (+6 min), node ntap-01-22 |
| combo-na-neighbour | cause `na-neighbour` (vol_etl_03 +9,000 IOPS); side effect `na-disks-busy` (+5 min), node ntap-01-23 |
| combo-na-disks-cp-head | cause `na-disks-busy` (every disk of aggr1_28 busy; its headroom past the optimal point agrees and folds into it); side effect `na-back-to-back-cp` (+8 min), node ntap-01-28 |
| combo-cpu-naqos | cause `na-throttle` (QoS delay center 75 %); also `host-cpu` (CPU ready 14 %) |
| combo-decoy-timing | cause `na-slow-disk`; decoy `na-cpu-wafl`: node CPU in WAFL busy all week (its normal as high as now), node ntap-01-24 |

`internal/api/demo_test.go` (TestDemoDiagnosis) builds the demo at site scale
(36,180 VMs) and checks every VM gets its cause.

The combined cases (`Scenario.Combo`, internal/demo/cases_combo.go) are the ground truth for
several causes at once and for side effects: `Scenario.Also` must be listed as
contributors, `SideEffects` with Role `side-effect` and never as the case,
`Decoys` never as the case or a contributor. A side effect's series rises minutes
after its cause and the VM's latency; a timing decoy's was already high before.
`internal/api/diag_accuracy_test.go` (TestDiagAccuracy) scores them, every other
scenario and 2,000 sampled VMs: docs/diagnosis-accuracy.md.

## Host and fabric: the culprit

Once the verdict is chosen, `refineVerdict` (internal/api/diagnose_hostfab_refine.go) rewrites its words with the
exact culprit, from series SANset already stores (read in diagnose_hostfab_more.go, only for a slow VM):

- Port-channel errors and imbalance: the member (credit loss, CRC, TxWait, receive light against the other members),
  and its FI uplink when known. Credit-loss recoveries rank above the CRC errors of the same optic.
- Host queues, slow drain, QUEUE FULL, an FI uplink down: the VM of the host whose IOPS, MB/s or worst 20 seconds rose
  to 3x its last hours and its usual at this hour (a nightly job that runs every day is never named).
- Dead paths: the zone change on the path in the last 3 hours, and the WWPN to put back.
- Log causes: the device in full (naa, datastore, array object), the time it began ("since 19:05"), the platform's fix;
  reservation conflicts list the hosts that see the LUN and log none (the holder is among them).
- CPU and memory limits on the VM, with the host not short.
ESXi fixes go through vCenter or PowerCLI only, never esxcli. A detective game hides all of it with the verdict.
