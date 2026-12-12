# ONTAP REST, read directly (source type `ontap-rest`)

SANset can read an ONTAP cluster itself instead of (or as well as) through Harvest. The
collector then acts as a light, built-in Harvest: it writes **the same series names and
labels** SANset reads from Harvest (docs/vendor/harvest.md), so every NetApp page, the LUN
list, contention, diagnosis and Ask work unchanged. Each series also carries
`sanset_source="ontap-rest"`, `instance=<source name>` and `datacenter=<site>` (or `sanset`).

Code: `internal/sources/ontaprest`. Config: `type: ontap-rest`, one source per cluster
(cluster management LIF), a read-only user (role `readonly`, application `http`). Options
under `ontap:` (docs/config.md): `prefer`, `inventory_every`, `max_records`, `qos_detail`, `ems`.

Source of the names below: NetApp's ONTAP REST API reference (docs.netapp.com, "ONTAP REST API
reference", per release) and Harvest's own templates for the counter names it reads
(`conf/restperf/9.12.0/*.yaml`, `conf/rest/9.12.0/*.yaml`, `conf/ems/9.6.0/ems.yaml` in
`github.com/netapp/harvest/v2`, pseudo-version 6dd05df83e2e, 2026-12-10). Not yet seen on a
real cluster: the probe (`sanset probe`) checks each one and says which are missing.

## Versions

| ONTAP | What SANset reads | Gaps |
|---|---|---|
| 9.6, 9.7 | inventory lists; performance from the objects' `statistics` blocks where the release has them (volumes 9.7+) | no LUN or FC numbers before 9.8 statistics; no delay centers, headroom, queue full |
| 9.8 - 9.10 | inventory; `statistics` (raw cumulative `iops_raw`, `latency_raw`, `throughput_raw`, node `processor_utilization_raw`) on LUNs, namespaces, volumes, FC interfaces, FC ports, nodes | no `reporting_nodes` on lun-maps (9.10+), no `snapshot_count`, `anti_ransomware.state`, igroup `connectivity_tracking`: dropped one by one when refused (400) and remembered an hour; no delay centers, headroom, `queue_full`, `remote_ops`, partial writes |
| 9.11, 9.12+ | inventory; counter manager tables `/api/cluster/counter/tables/<table>/rows` with `counters.name=` filter (Harvest RestPerf's own source) | none known |
| < 9.6 | nothing (no REST): the probe says so plainly; keep Harvest's ZAPI collectors for it | |

A missing path (404/405/501/redirect, ONTAP "API not found" code 3, "table not found") is
remembered for an hour per server; a table refused falls back to `statistics` and tries the
table again after 6 hours (an upgrade).

## Inventory (hourly; `inventory_every`)

Only the fields used, `max_records` (default 1000) per page following `_links.next`,
`return_timeout=120`. Between inventory reads, every 15 min a count check
(`return_records=false`, 4 calls: volumes, luns, lun-maps, namespaces) reads the inventory
early when a count changed.

| Path | Fields | Series |
|---|---|---|
| `/api/cluster` | `name,uuid,version` | `sanset_ontap_direct_info{version,prefer}` (marker for the Harvest dedupe) |
| `/api/cluster/nodes` | `name,uuid,model,serial_number,state,version.full,ha.partners.name` | `node_labels{ha_partner}` |
| `/api/storage/disks` | `name,state,container_type,type,node.name,home_node.name,aggregates.name,bay,shelf.uid` (one paged list per cluster, hourly; 404 or refused: off, "not read") | `disk_labels` (plus `state`, `aggr`), `aggr_labels{raid_status}` |
| `/api/storage/aggregates` | `name,uuid,home_node.name,node.name,state,space.block_storage.size/used/available,block_storage.primary.raid_type,block_storage.primary.disk_type` | `aggr_space_used/total/available`, `aggr_labels{state,type,raid_type}` |
| `/api/storage/volumes` | `name,uuid,svm.name,aggregates.name,type,style,state,is_svm_root,space.size,space.used,space.available,space.snapshot.reserve_percent,space.snapshot.used,space.snapshot.autodelete_enabled,space.overwrite_reserve,autosize.mode,autosize.maximum,snapshot_count,snapshot_policy.name,anti_ransomware.state,guarantee.type,space.afs_total` | `volume_size`, `_used`, `_total` (afs_total), `_available`, `_snapshot_reserve_percent`, `_snapshots_size_used`, `_overwrite_reserve_total`, `_autosize_maximum_size`, `_snapshot_count`, `volume_labels` |
| `/api/storage/luns` | `name,uuid,svm.name,location.volume.name,location.qtree.name,location.logical_unit,serial_number,os_type,space.size,space.used,status.state,space.guarantee.requested` | `lun_size`, `lun_size_used`, `lun_labels{serial_hex,state,space_reserve}` (serial hex-encoded as Harvest 26.02+ does; Harvest reads the private CLI, the public `serial_number` is the same text) |
| `/api/protocols/san/lun-maps` | `svm.name,lun.name,igroup.name,logical_unit_number,reporting_nodes.name` | `lun_map_labels` |
| `/api/protocols/san/igroups` | `name,svm.name,protocol,os_type,initiators.name,connectivity_tracking.connection_state` | `igroup_labels` |
| `/api/network/fc/interfaces` | `name,uuid,svm.name,wwpn,state,location.home_node.name,location.home_port.name,location.node.name,location.port.name` | `fc_lif_labels` |
| `/api/network/fc/ports` | `name,node.name,state,speed.configured,speed.maximum,speed.negotiated` | (FC port rows of the 9.8 fallback; `link.speed`) |
| `/api/storage/namespaces` | `name,uuid,svm.name,os_type,location.volume.name,location.node.name,status.state,status.read_only,space.size,space.used,subsystem_map.nsid,subsystem_map.subsystem.name` | `namespace_size`, `_size_used`, `namespace_labels` (nsid `00000001h` read as 1) |
| `/api/snapmirror/relationships` | `uuid,source.path,source.svm.name,source.cluster.name,destination.path,destination.svm.name,policy.name,policy.type,state,healthy,lag_time,transfer_schedule.name,transfer.bytes_transferred,transfer.end_time` | `snapmirror_labels`, `snapmirror_lag_time` (ISO 8601 duration), `_last_transfer_size`, `_last_transfer_end_timestamp` |
| `/api/storage/qos/workloads` | `name,svm.name,volume,workload_class` (volume workloads only; only with `qos_detail`) | maps delay-center rows to volumes |

## Performance (every 5 min, deadline 60 % of the interval)

Two reads of cumulative counters; rates from the difference over the local interval, cooked by
the table's counter schema as Harvest RestPerf does (`rate`, `delta`, `raw`, `average` and
`percent` over their denominator; latency 0 below 5 ops/s, Harvest's `latency_io_reqd`). The
first read after a start only sets the base. A counter that went down (reset, takeover) gives
nothing for that row. Schemas are read once (`?fields=counter_schemas`). Fewer LUN rows than
LUNs: the table is read once more (no-gap rule 4).
Array counters (`domain_busy`, `cp_count`, `cp_phase_times`: `values` + `labels`) cook per element and
come out as `{metric="<label>"}`. A `delta` counter is scaled to per minute (×60/interval): Harvest's
RestPerf polls every minute, so its `wafl_cp_count` and FC error counts are per minute and the
diagnosis's thresholds (internal/api/diagnose_ontap_deep.go) mean the same either way. Counters a
release's schema lacks are not asked.

| Table | Counters asked (+ their denominators) | Series |
|---|---|---|
| `lun` | `average_read_latency average_write_latency read_ops write_ops read_data write_data remote_ops queue_full write_partial_blocks` | `lun_avg_read_latency lun_avg_write_latency lun_read_ops lun_write_ops lun_read_data lun_write_data lun_remote_ops lun_queue_full lun_write_partial_blocks lun_total_ops lun_total_data` |
| `namespace` | `read_ops write_ops read_data write_data average_read_latency average_write_latency` | `namespace_*` |
| `volume` | `total_ops total_read_ops total_write_ops bytes_read bytes_written read_latency write_latency average_latency` | `volume_total_ops volume_read_ops volume_write_ops volume_read_data volume_write_data volume_read_latency volume_write_latency volume_avg_latency` (FlexGroup constituents `__0001` skipped) |
| `fcp_lif` | `read_ops write_ops total_ops read_data write_data average_latency average_read_latency average_write_latency` | `fcp_lif_*` |
| `fcp` | `read_data write_data total_ops threshold_full invalid.crc invalid.transmission_word link_failure loss_of_sync loss_of_signal` + `link.speed` (string, read as is) | `fcp_read_data fcp_write_data fcp_total_ops fcp_threshold_full`, and Harvest's Fcp plugin: `fcp_read_percent fcp_write_percent fcp_util_percent` = bytes/s over `link.speed` (larger of the two for util); link errors `fcp_invalid_crc fcp_invalid_transmission_word fcp_link_failure fcp_loss_of_sync fcp_loss_of_signal` (delta counters, per minute) |
| `system:node` | `cpu_busy average_processor_busy_percent domain_busy` (/ `cpu_elapsed_time`) | `node_cpu_busy`, `node_avg_processor_busy`, `node_cpu_domain_busy{metric}` (one per `domain_busy` label: idle, kahuna, wafl_exempt, nwk_exempt, raid, ...) |
| `wafl` | `cp_count cp_phase_times total_cp_util` (/ `total_cp_msecs`, `cpu_elapsed_time`) | `wafl_cp_count{metric}` (delta, per minute), `wafl_cp_phase_times{metric}`, `wafl_total_cp_util` |
| `disk:constituent` | `disk_busy_percent` (/ `base_for_disk_busy`) | no per-disk series (Harvest `export_data: false`); per aggregate from `raid_group` `/<aggr>/<plex>/<rg>`: `aggr_disk_busy` = mean (Harvest's Aggregator averages percents), `aggr_disk_max_busy` = max (Max plugin); node = the aggregate's home node; spares (no raid group) left out |
| `headroom_aggregate`, `headroom_cpu` | `current_utilization` (/ denominator), `current_latency` (/ `current_ops`), `optimal_point.utilization`, `optimal_point.latency`, `optimal_point.confidence_factor` (/ `optimal_point.samples`; the latency is not zeroed under 5 samples a second, as Harvest), `ewma.hourly`, `ewma.daily` (raw arrays) | `headroom_aggr_*` (aggr and disk_type from `DISK_SSD_<aggr>_<uuid>` as Harvest's Headroom plugin), `headroom_cpu_*`: `current_utilization current_latency optimal_point_utilization optimal_point_latency optimal_point_confidence_factor ewma_hourly{metric} ewma_daily{metric}` |
| `qos_volume`, `qos_detail_volume` | `ops`; `service_time wait_time` (`qos_detail`) | `qos_detail_volume_resource_latency{svm,volume,resource}` = Δ(service+wait)/Δops of the workload, µs; `resource` disk, network, cpu_dblade, cpu_nblade, ... (as SANset's diagnosis reads) |

`statistics` fallback (9.7-9.10): `fields=statistics.timestamp,statistics.iops_raw,statistics.latency_raw,statistics.throughput_raw`
on luns, namespaces, volumes, fc/interfaces; `statistics.throughput_raw` and `speed.negotiated` on fc/ports
(Gbit/s, times 1e6 as `link.speed`); `processor_utilization_raw/base` on nodes, written as
`node_avg_processor_busy` (it is KeyPerf's `avg_processor_busy`; 9.8 has no `cpu_busy`, so no
`node_cpu_busy`: the diagnosis falls back to it). Not on 9.7-9.10 (counter manager only):
`node_cpu_domain_busy`, `wafl_*`, `aggr_disk_*`, the `fcp` link error counts. Latency raw is µs summed over
the operations, so Δlatency/Δops is the average.

## EMS events (every 5 min; `ems`)

`/api/support/ems/events?time=>{last}&message.name=LUN.*|wafl.*|...&order_by=time asc` (storage
prefixes only, both cases; first read looks back 1 h). Written as Harvest's EMS collector does:
`ems_events{message,severity,node,svm,volume,lun_path,port,...}` = 1 while it stands, 0 once its
bookend comes (`LUN.offline` → `LUN.online`, `NVMeNS.offline`, `sms.status.out.of.sync`, ...).
Without a bookend an event stands an hour; with one, up to 28 days (Harvest `resolve_after`).

## Dedupe with Harvest (`prefer`)

A cluster read both ways is shown once. Every NetApp query (the ones `metrics.IsHarvestQuery`
knows) is split: the direct half reads `sanset_source="ontap-rest"` for clusters whose marker
`sanset_ontap_direct_info` is fresh (15 min), the Harvest half reads `sanset_source=""` and
`cluster!~` those clusters, with Harvest's own routing. `prefer: harvest` hands a cluster to
Harvest when Harvest has it (any of its label or ops series in 2 h). The NetApp exclude list
(docs/netapp-exclude.md) applies to both halves. Without any `ontap-rest` source nothing changes.
When a direct source stops for more than 15 min its clusters fall back to Harvest by themselves.

## Assumptions a site probe must confirm

- `link.speed` in the `fcp` table: a string in the unit Harvest divides bytes/s by (Harvest's Fcp plugin);
  the 9.8 fallback takes `speed.negotiated` Gbit/s × 1e6. A wrong unit shows as FC port util off by a factor.
- `lun` table row ids and properties: `name` = LUN path, `svm.name` (else the id up to `:`).
- `domain_busy`, `cp_count`, `cp_phase_times` as one-dimensional arrays (`values`, `labels`) in the rows
  answer, with labels as Harvest exports them; `disk:constituent` `raid_group` as `/<aggr>/<plex>/<rg>`.
- `qos_detail_volume` row id `<node>:<workload>.<DELAY_CENTER>` and workload names equal to
  `/api/storage/qos/workloads` `name`.
- EMS `message.name` filter with `|` and `*`, mixed case; parameter names `vserver_name`, `volume_name`, `lun_path`.
- `reporting_nodes` on lun-maps from 9.10; counter tables over REST from 9.11 (9.12 for every table above);
  `statistics` blocks from 9.7/9.8.
- A read-only role may need `/api/cluster/counter/tables` and `/api/support/ems/events` added
  (`security login rest-role create -role sanset-ro -api /api/cluster/counter -access readonly`).

## Load

Calls per cluster: docs/source-load.md (measured with `sansim -ontap-rest all -meter`).
