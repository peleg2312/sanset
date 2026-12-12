# VAST Data (VMS REST API)

SANset reads every VAST cluster through its VMS (VAST Management System) REST API,
read only: GET calls plus the sign-in POST. Code: `internal/sources/vast`.

## Config: address and credentials only

```yaml
sources:
  - name: vast-dc1
    type: vast
    url: https://vms.dc1.example
    site: dc1
    username: sanset-ro          # a read-only VMS user (role with view permissions)
    password_file: /secrets/vast-dc1
  - name: vast-dc2
    type: vast
    url: https://vms.dc2.example
    token_file: /secrets/vast-dc2-token   # or an API token (VAST 5.1+), no username
```

Nothing else to set. SANset finds out alone:

| What | How |
|---|---|
| API root | tries `/api/latest`, `/api/v7` ... `/api/v1`, then `/api` (VAST 4.x) and keeps the first that answers `clusters/` |
| Sign-in | API token → header `Authorization: Api-Token <t>`; user → `POST <root>/token/` (JWT `access`/`refresh`, Bearer); refreshes with `token/refresh/`; falls back to basic auth on releases without JWT; a 401 signs in again once, then pauses the source |
| Paging | `page`/`page_size` and `{count,next,results}`; plain arrays from older releases |
| Field selection | `fields=` with only what SANset uses; dropped when the release answers 400 |
| Block mapping | `blockmappings/` (5.x), else the volume's own host list, else `volumes/?block_hosts__id=<id>` per host (at most 300 hosts an hour) |
| Analytics | `monitors/ad_hoc_query` with the props from `GET metrics/`; object ids repeated or comma-joined (older releases); else `monitors/topn`; else the cluster object's live numbers |
| Units | names ending `_ms`/`_us`/`_mb`... are taken as named; otherwise latency medians under 20 are ms (else µs), bandwidth/IOPS under 64 is MB/s (else bytes/s). The probe prints what it decided |

## What SANset reads

Hourly (or when the volume or view list changes): clusters (capacity, data reduction, state,
version, PSNT), CNodes and DNodes (state, box), tenants, VIP pools, views (path, protocols NFS/SMB/S3/block,
used), quotas, block volumes (`id, name, uuid, nguid, size, used, view, tenant, state, mapped_block_host_count`),
block hosts (`name, nqn, tenant, os`) and the volume-to-host mappings.

Every 5 minutes, from the last good end to now (refilled up to 2 h back, samples at the source's
interval end): read/write IOPS, bandwidth and latency for the cluster, each CNode, each view and each
block volume that is mapped to a host. Volumes no host uses are not asked for.

Metrics: `sanset_vast_<cluster|cnode|view|volume>_<read|write>_{iops,bytes_per_second,latency_ms}`,
`sanset_vast_cluster_{physical,physical_used,logical,logical_used}_bytes`, `sanset_vast_data_reduction_ratio`,
`sanset_vast_node_up{kind,node,state}`, `sanset_vast_quota_{used,hard}_bytes`, `sanset_vast_volume_{size,used}_bytes`.
Labels: `instance` (source name), `cluster`, then `cnode`, `view`, `volume`, `volume_id`, `tenant`.

QoS (hourly, one extra call per cluster: `qospolicies/` without `fields=`; 404/405/501/400 = absent until the next
inventory): each view with a policy (`qos_policy_id`, else `qos_policy`, id or name) gets
`sanset_vast_view_qos_max_iops{view,policy,dir}`, `sanset_vast_view_qos_max_mbs{view,policy,dir}` (dir read, write, or
total for a combined limit) and `sanset_vast_view_qos_info{view,policy,mode}` = 1; `sanset_vast_qos_policies` counts the
policies read. `view` is the label the view's volumes carry. Limits are read flat or under `static_limits`, else per TB
(`capacity_limits`, `*_per_tb`): then `mode` holds "capacity" and the max numbers are per TB. Field names unverified on site.

## In SANset

- ESXi sees a VAST volume as `eui.<NGUID>` (NVMe/TCP). SANset links it in every form a host prints:
  plain, RFC 4122 byte-swapped, upper case, or bare hex. Linked volumes show on the VM, datastore and
  LUN pages with platform VAST, path "NVMe/TCP to the VAST cluster".
- A volume no ESXi host lists: "no host" when VAST maps it to no host (removable), "not known" when it
  is mapped to hosts SANset does not see (Linux, OpenShift nodes). Delete check reads the VAST mappings.
- Arrays page: each cluster with volumes, views, nodes (state), capacity. Capacity and heatmap include VAST.
- Why is it slow: hops "VAST volume" and "VAST cluster"; causes `vast-nodes-down`, `vast-cluster`,
  `vast-volume` (docs/diagnosis.md).

## Kubernetes and OpenShift (VAST CSI)

The OpenShift source reads VAST CSI PVs (`internal/sources/ocp/vast.go`); nothing to configure.

| Driver | What a PV is on VAST | How SANset finds it |
|---|---|---|
| `csi.vastdata.com` (NFS, SMB) | a directory `<root_export>/<volume name>` with a quota; 2.5+ also a view of its own | quota by `quota_id`, else by path; view by `view_id`, else the view on the path, else the longest view above it (2.0-2.4 share the root export's view) |
| `block.csi.vastdata.com` (NVMe/TCP) | a block volume in a subsystem view | volume by `nguid` (any spelling, byte-swapped too), else `volume_id`, else name |

volumeAttributes by CSI release: 2.0 none (the storage class's `root_export` fills in), 2.1 after migration
`export_path`, `root_export`, `vip_pool_name`; 2.5+ adds `volume_name`, `quota_id`, `view_id`, `tenant_id`,
`protocol`, `vip_pool_fqdn`; block `subsystem`, `nguid`, `volume_id`, `tenant_name`, `subsystem_nqn`, `transport_type`.
Keys are read in snake_case or camelCase. The handle `<name>@<cluster>` (2.5+) narrows the search to that VAST
cluster; a match on two clusters links nothing.

On the OpenShift page VAST PVs show their volume or directory, cluster, numbers (volume, or the view: older PVs
share the root export view and say so) and sort slowest first. "why slow?" opens the PVC diagnosis
(`/api/ocp/pvs/why`): volume or view against the whole cluster. A block volume used by a PV counts as
OpenShift's (never "unused"), and VAST array pages link volumes and views to their claims.
sansim (full scale): 30 block and 30 NFS PVs per VAST cluster in all three CSI shapes; vast-01's second NFS PV is slow.

## Load

One session, at most 4 calls a second. A normal cycle is 4 to 6 analytics calls per cluster
(plus one per 200 mapped volumes); inventory is about 12 paged calls an hour.

## Assumptions to check on site (`sanset probe`)

Field and prop names come from the public VMS API reference and differ between releases:
`nguid` on volumes, `blockmappings/`, the `ProtoMetrics,proto_name=ProtoCommon,...` props, capacity
field names (`physical_space`, `usable_capacity_tb` ...). The probe prints the API root, sign-in kind,
object counts, missing collections, how analytics was read and the units chosen, and whether volume
NGUIDs look valid. Send its output if a row says "absent" or "guessed".

## Simulator

`sansim` serves three VAST clusters, one per release shape: 5.x (`/api/latest`, JWT, paged,
`blockmappings`, catalogue), 4.x (`/api`, basic auth, plain arrays, TB capacity, MB/s, no per-view
ad hoc), and v7 with an API token (comma-joined ids, ms latency, odd NGUID spelling). Each has 2,000
volumes, 6 of them used by ESXi (4 datastores, 2 RDMs, 12 VMs `vast-app-NN-n`); volume 1 is slow
(6-12 ms) so its VMs get the `vast-volume` cause.
QoS: three policies per cluster (`block-20k-iops` 20,000 IOPS total, `bw-1000r-500w`, `per-tb-capacity`); vast-01's
block view uses the first and its `/k8s` view the third, the other block views the second. On the bad day vast-01's
block view volumes run at about 97% of the 20,000 IOPS cap.
