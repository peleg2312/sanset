# Capacity surge and PVC fullness

## Surge: "+9 TiB in 3 h, 80% from 4 PVCs in ns etl"

Code: internal/api/surge.go; job: `capacity-surge` (hourly) in internal/collector.

- Every pool (PowerMax SRP, PowerFlex storage pool, ONTAP aggregate): used bytes
  every 3 hours over the last week, one range read per platform. Grew = last 3 h;
  usual = average 3-hour growth over the week before.
- A **surge** is growth of at least `surge_tb` TiB (5) **or** `surge_pct` % of
  the pool (3), **and** at least 4x the usual growth.
- Stored for Grafana: `sanset_capacity_growth_3h_bytes` and `sanset_capacity_surge`
  (0/1) `{platform, array, pool}`; rule `SansetPoolSurge`.
- **Who grew it** (`/api/capacity/surges`, cached 10 min, only for surging pools):
  PowerMax storage groups on that array (Unisphere `AllocatedCapacity`, 3 h delta),
  ONTAP FlexVols on that aggregate (Harvest `volume_size_used`). The biggest growers
  until 80% of the surge (at most 5), with the OpenShift claims on them from the topology.
  PowerFlex reports no used space per volume: its surges have no attribution.
- Shown on the Capacity page ("Sudden growth, last 3 hours", hidden when none),
  in the morning brief ("Sudden growth (3 h)" plus a to-do), and MCP `capacity_surges`.

## PVC fullness

Code: internal/sources/ocp/pvcstats.go (collector), internal/api/pvcfull.go (API).

- Optional per OpenShift source: `openshift.thanos_url` (+ `thanos_token_file`
  or `thanos_token_env`, default the source's token). Every 15 minutes two instant
  queries: `max by (namespace, persistentvolumeclaim) (kubelet_volume_stats_used_bytes)`
  and `..._capacity_bytes`. Stored as `sanset_pvc_used_bytes` and
  `sanset_pvc_capacity_bytes{instance, namespace, pvc}` with Prometheus' timestamp.
- `/api/ocp/pvcfull` joins them with the topology (cluster + namespace/claim) to the
  array object behind the claim and lists **nearly full** (>= `pvc_full_pct`, 90)
  and **big and barely used** (< `pvc_empty_pct` %, 5, and >= `pvc_empty_gib`, 200 GiB).
- OpenShift page: two short tables under the PV list. MCP `pvc_fullness`.
  Grafana rule `SansetPVCAlmostFull`.
- sansim: each simulated cluster answers `/api/v1/query` on its own address
  (sansim sets `thanos_url` to it): 100 GiB claims, one in 15 is 1 TiB, one in
  20 over 92% full, every other 1 TiB claim under 3%.

## Assumptions to check on site

- Thanos querier route and that the token can read `kubelet_volume_stats_*`
  (cluster-monitoring-view). Some clusters only expose these via the
  user-workload Prometheus.
- The kubelet labels are `namespace` and `persistentvolumeclaim` (standard kubelet metrics).
- Harvest exports `volume_size_used` with `aggr` label (as in our Harvest template).
- One SRP per PowerMax array: Unisphere gives no SRP per storage group, so storage
  groups are attributed to every surging SRP on their array.
- `sanset_powermax_storage_group_allocated_capacity` is in GB (GiB), as the breakdown page assumes.
