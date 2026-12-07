# Capacity and reclaim

## Capacity page (`/capacity`, `GET /api/capacity?window=30d|90d|180d`)
One row per pool, read from VictoriaMetrics through vmauth:

| Platform | Used | Size | Promised | Written by |
|---|---|---|---|---|
| PowerMax SRP | `sanset_powermax_srp_used_bytes` | `sanset_powermax_srp_capacity_bytes` | `sanset_powermax_srp_subscribed_bytes` | Unisphere collector, hourly with the inventory |
| PowerFlex storage pool | `sanset_powerflex_pool_used_bytes` | `sanset_powerflex_pool_capacity_bytes` | not shown | PowerFlex collector |
| ONTAP aggregate | `aggr_space_used` | `aggr_space_total` | not shown | Harvest (Rest collector, Aggregate object) |

- The API reads the daily high (`max_over_time(...[1d])`, one point a day) over the window, fits a least-squares line
  and divides free space by the slope. The band is the slope's 95% interval. Fewer than 7 days or no growth: no date.
- Answers are cached 60 s and identical requests share one set of queries (6 range queries per request).
- A platform whose query fails is listed in `Errors`; the others still answer.

### Assumptions to confirm on site
- **PowerMax capacity uses the classic endpoint**, because the enhanced API (`/univmax/rest/v1/systems/...`) has no
  capacity object: `GET /univmax/restapi/{ver}/sloprovisioning/symmetrix/{id}/srp` and `/srp/{srp}`, read-only,
  1 + (number of SRPs) calls per array per hour. Fields read: `srp_capacity.usable_total_tb`, `usable_used_tb`,
  `subscribed_total_tb` (9.2+), or `total_usable_cap_gb`, `total_allocated_cap_gb`, `total_subscribed_cap_gb` (older).
  A failed read logs a warning and keeps last hour's numbers; it never blocks the performance pull.
- **Harvest metric names** `aggr_space_used` and `aggr_space_total` with labels `cluster` and `aggr`.
- Not built yet (needs data we do not collect): the per storage group and per owner breakdown, the "biggest growers"
  list and front-end director headroom from the mockup. Storage group sizes need the enhanced API `storage-groups`
  object with its capacity field; owners need a naming rule or vCenter tags from the site.

## Reclaim and risks (`/reclaim`, `GET /api/reclaim?kind=&safe=1|0&offset=&limit=`)
Computed once per topology snapshot (cached), then filtered and paged on the server. At full estate scale the whole
list takes about 0.4 s to build.

| Candidate | Rule | Verdict |
|---|---|---|
| Unused LUN | hosts see it, no datastore, no RDM, no OpenShift PV, no non-ESXi PowerFlex SDC | Check: unmask from the hosts first |
| Empty datastore | no VM lists it as its datastore | Check: kuparashit does not list files (ISOs, templates) |
| Unmapped PowerFlex volume | mapped to no SDC, no OpenShift PV | Safe when OpenShift data is present, else Check |
| Unbound OpenShift PV | phase is not Bound, no pods | Check: a Retain PV may hold data on purpose |

Sizes: datastores from kuparashit, PowerFlex volumes and PVs from their sources. LUN sizes are unknown unless the
device is a PowerFlex volume (kuparashit has no LUN size, and PowerMax devices are not inventoried per device).
"Last I/O" from the mockup is not shown: there is no per-device I/O source for PowerMax today.

Risks: VMs whose every working path is on one fabric (needs switch data), active zones with a member logged in
nowhere, and the build issues `hba_not_logged_in`, `zone_member_unresolved`, `hba_not_zoned`, `rdm_no_hosts`,
`lun_conflict`, `path_host_blind`.
