# NetApp components, LUN volumes that fill, HA takeover load

What SANset shows about ONTAP disks, aggregates, nodes and HA pairs, and VAST
thin space, and where each number comes from. Code: `internal/api/netapp_box.go`,
`netapp_volfill.go`, `netapp_ha.go`, `netapp_aggr.go`, `capacity_netapp.go`;
UI: `web/src/pages/ArrayNetApp.tsx`. Unknown is shown as "not read", never as
healthy or 0; JSON carries `null`.

## Disks, spares, aggregates, RAID (array page Nodes tab, node and aggregate pages)

| Shown | From (Harvest) | From (direct ONTAP REST) |
|---|---|---|
| Spares per node and disk type, broken disks | `disk_labels` (`container_type` spare/broken, `node`, `owner_node`, `type`; Rest `disk.yaml`) | `GET /api/storage/disks` (below) |
| Aggregate state (online/offline/restricted) | `aggr_labels{state}` (Rest `aggr.yaml`) | `/api/storage/aggregates` `state` (already read) |
| RAID state (normal/reconstructing/degraded) | `aggr_labels{raid_status}`: **not in stock Harvest** (site template only; check on site) | from the disks: an aggregate with a `reconstructing` disk is "reconstructing", else "normal" |
| RAID type, disk type | `aggr_labels{raid_type,type}` where present | `block_storage.primary.raid_type,disk_type` (extra fields on the existing aggregates GET) |
| HA partner, model, serial | `node_labels{ha_partner,model,serial}` (Rest `node.yaml`) | `ha.partners.name,model,serial_number` (already read) |
| Takeover not possible | `health_ha_alerts{takeover_possible}` (Harvest Health plugin; only emitted for a node whose takeover is not possible) | - |

Stock Harvest's `disk_labels` has no disk `state` and no aggregate, so with
Harvest alone RAID state is "not read" (the EMS `raid.*` events, docs/ems.md,
still raise a rebuild). ADP partitions (`container_type` shared) are listed
but not judged as spares. Rules feeding the health score (category
components): `ontap_spares` (node with 0 spares of a type it uses), `ontap_disk`
(broken disk), `ontap_aggr` (aggregate not online), `ontap_raid` (reconstructing
or degraded), `ontap_ha` (takeover not possible).

## HA takeover load (node page, maintenance impact, array page)

For each HA pair: the 7-day peak of each node's headroom
(`headroom_cpu_current_utilization / headroom_cpu_optimal_point_utilization`,
else `node_cpu_busy`), and the peak of their sum at the same time. "If node X
fails over, partner Y carries A% + B% = C% at peak". Over 100% critical, over
85% warning. The array page lists each pair as rolling-upgrade "ready", "not
ready" or "not known" (no headroom read). One range query per cluster
(7 d, 15 min step), cached 15 min, only when a page asks.

## LUN volumes that fill (Capacity search kind `volume`, check `ontap_lun_volume_full`)

Volumes that hold a LUN (topology `ontap_luns`): used % of `volume_size_total`
(else `volume_size`), autosize mode and maximum, snapshot used vs reserve
(spill only when a reserve is set), days to full from `deriv(volume_size_used[7d])`,
and whether the aggregate's free space lets autosize reach its maximum.
Critical: 90% used with no room to grow, or full within 7 days. Warning: 85%,
or full within 30 days, or snapshots spilling past an 80%-used volume.
Health check `ontap_lun_volume_full` (storage, critical) lists the critical ones.

## Subscribed and overcommit (Capacity pool rows, aggregate page)

ONTAP: subscribed = sum of `volume_size` per aggregate; overcommit % = subscribed / `aggr_space_total`.
Thick volumes from `volume_guarantee_footprint` (stock Harvest; `space_guarantee` label is a
site-template or direct-read extra, check on site). Data reduction:
`aggr_logical_used_wo_snapshots / aggr_physical_used_wo_snapshots` (Rest `aggr.yaml`); not read -> null.
VAST: subscribed = sum of `sanset_vast_volume_size_bytes`; reduction `sanset_vast_data_reduction_ratio`.
VAST quotas at 85% of the hard limit or more: Capacity search kind `quota` (95% critical).

## Load

VictoriaMetrics (not the arrays): 5 instant queries for components and about 20
for volume space, estate-wide, cached 15 min; one range query per cluster for
HA, on demand. Direct ONTAP REST: one new list, `GET /api/storage/disks`
(`fields=name,state,container_type,type,node.name,home_node.name,aggregates.name,bay,shelf.uid`),
hourly with the inventory, one paged call per cluster (a 404 or refusal turns it off quietly: "not read").
Extra fields on GETs already made: aggregates `block_storage.primary.raid_type,block_storage.primary.disk_type`;
volumes `guarantee.type,space.afs_total`; LUNs `space.guarantee.requested`.

## Demo and sansim

Demo (`ntap-01`, `ntap-02`): broken disk on ntap-01-05, no spare on ntap-01-06,
aggr1_02 rebuilding, the ntap-01-03/04 pair at 118% together, aggr3_01 at 134%
subscribed, three LUN volumes filling (`vol_sql_log_fill`, `vol_vmfs_gold_fill`,
`vol_ora_redo_fill`). sansim: `-fault netapp-health` (docs/simulation.md).
