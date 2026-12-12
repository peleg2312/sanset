# Capacity and reclaim

## Capacity page (`/capacity`, `GET /api/capacity?window=30d|90d|180d`)
One row per pool, read from VictoriaMetrics through vmauth:

| Platform | Used | Size | Promised | Written by |
|---|---|---|---|---|
| PowerMax SRP | `sanset_powermax_srp_used_bytes` | `sanset_powermax_srp_capacity_bytes` | `sanset_powermax_srp_subscribed_bytes` | Unisphere collector, hourly with the inventory |
| PowerFlex storage pool | `sanset_powerflex_pool_used_bytes` | `sanset_powerflex_pool_capacity_bytes` | not shown | PowerFlex collector |
| ONTAP aggregate | `aggr_space_used` | `aggr_space_total` | not shown | Harvest (Rest collector, Aggregate object) |
| ONTAP aggregate (subscribed) | | | sum of `volume_size` per aggregate, overcommit %, thick volumes, data reduction in `Thin` (docs/netapp-health.md) | Harvest or direct ONTAP REST |
| VAST cluster (subscribed) | | | sum of `sanset_vast_volume_size_bytes`, `sanset_vast_data_reduction_ratio` | VAST collector |

- The API reads the daily high (`max_over_time(...[1d])`, one point a day) over the window, fits a least-squares line
  and divides free space by the slope. The band is the slope's 95% interval. Fewer than 7 days or no growth: no date.
  Fewer than 7 days is marked `New` ("too new to tell", not "not growing"); a pool with no number since before
  yesterday is `Stale` ("no data since <day>", last known size, no date). Home, the report, the brief and the
  Grafana runway all use the 90-day trend, so a pool's days match everywhere.
- A known array, PowerFlex system or ONTAP cluster (topology) with no pool numbers at all is named in `NoData`
  ("no pool numbers ... for 5 of 24 arrays"), so totals that leave it out say so.
- Sizes: TB and GB everywhere are binary (2^40, 2^30), as Unisphere and ONTAP show them; Grafana writes TiB.
- Answers are cached 60 s and identical requests share one set of queries (6 range queries per request).
- A platform whose query fails is listed in `Errors`; the others still answer.

### Assumptions to confirm on site

`sanset probe` checks each of these keys in its field check table (found / empty / MISSING). See docs/site-day.md.
- **PowerMax capacity uses the classic endpoint**, because the enhanced API (`/univmax/rest/v1/systems/...`) has no
  capacity object: `GET /univmax/restapi/{ver}/sloprovisioning/symmetrix/{id}/srp` and `/srp/{srp}`, read-only,
  1 + (number of SRPs) calls per array per hour. Fields read: `srp_capacity.usable_total_tb`, `usable_used_tb`,
  `subscribed_total_tb` (9.2+), or `total_usable_cap_gb`, `total_allocated_cap_gb`, `total_subscribed_cap_gb` (older).
  A failed read logs a warning and keeps last hour's numbers; it never blocks the performance pull.
- PowerFlex pool size is usable (net fields, spare left out). Without the net fields it is raw less the pool's `sparePercentage`, halved (2-copy mirror).
- SRP keys are tried TB form first, then `_gb`, inside `srp_capacity` then at the top level, so one response gives one number.
- **Harvest metric names** `aggr_space_used` and `aggr_space_total` with labels `cluster` and `aggr`.
- A platform the topology knows but with no pool metrics is not hidden: the page says "NetApp: no data from
  Harvest (aggr_space_used)" (`NoData` in the answer). Usual cause: Harvest's Aggregate template is off.
- Front-end director headroom (and ports, ONTAP nodes, PowerFlex pools): the Performance headroom tab, docs/headroom.md.
- Capacity search kinds `volume` (NetApp volumes holding LUNs that fill) and `quota` (VAST quotas at 85%+ of the hard limit): docs/netapp-health.md.

## Overview and search (`/capacity`, `GET /api/capacity/find`, `GET /api/capacity/overview`)
The first tab. Totals (used, free, pools full soon, pools 90%+ used), **Filling soon** (pools that fill within the
warn days at their trend) and **Growing fastest** (pools and storage groups, last 30 days), then one list over every
capacity object, filtered, sorted and paged on the server (internal/api/capfind.go).

| Kind | Size | Used | Free, runway |
|---|---|---|---|
| Array (PowerMax, PowerFlex system, ONTAP cluster) | sum of its pools | sum of its pools | free; full when its first pool is |
| Pool (SRP, aggregate, PowerFlex pool) | usable | used | free, days until full at the trend |
| Storage group | given (LUN sizes) | written (PowerMax) | 30-day growth |
| Owner | given | written | 30-day growth |
| Datastore | its size | with a vCenter source: capacity minus vSphere's free space (`UsedBy` "vsphere"), the array's written number beside it (`ArrayUsed`), `Provisioned` and `Overcommit`; else written on the array for its LUN (PowerMax, PowerFlex, NetApp `lun_size_used`) | vSphere free; "–" (not read) without a vCenter source ([vsphere-facts.md](vsphere-facts.md)) |
| Datastore cluster | sum of its datastores | vSphere's when every member has it, else sum of written | sum of vSphere free when every member has it |

`find` takes `q` (every word must be in the name, array, vCenter, parent or NAA), `kind` (comma list),
`platform`, `array`, `vc`, `parent` (datastore cluster, or a group's owner), `status` (`soon` with `warn`, `full`
= 90%+, `growing`, `shrinking`, `overcommit` = datastores provisioned past `collector.vsphere.overcommit_pct`), `window` (trend 30d/90d/180d), `sort` (`days` default, `pct`, `used`, `free`, `size`,
`growth`, `holds`, `name`, `array`, `kind`, `overcommit`; `-` reverses) and `offset`/`limit`. A search with no sort ranks exact and
prefix name matches first. `Kinds` counts the matches per kind before the kind filter. The rows are built once a
minute per window and snapshot; at full scale (13k rows) a page answers in 5 to 30 ms.

Drill-down: array narrows the list to that array; pool opens its forecast (Pools tab); PowerMax group opens its LUNs;
owner opens its groups; datastore opens its datastore page (used, free, provisioned, VMFS, UNMAP); datastore cluster
narrows the list to its datastores (the datastore page's breadcrumb links there too).

## By owner and by storage group (`/capacity?view=owners|groups`)
`GET /api/capacity/summary`, `GET /api/capacity/owners?q=&sort=&offset=&limit=`,
`GET /api/capacity/groups?q=&array=&owner=&platform=&sort=&offset=&limit=` (sort: `size`, `used`, `pct`, `growth`,
`devices`/`groups`, `owner`, `group`; `-` for descending). Built once a minute per snapshot; at site scale the
first answer takes about 0.5 s, pages after that a few ms.

| Number | From |
|---|---|
| Given | Sum of the device sizes in the group (topology: Unisphere volumes `cap_gb`, PowerFlex volume size) |
| Written | Unisphere `StorageGroup` performance metric `AllocatedCapacity` (GB), stored as `sanset_powermax_storage_group_allocated_capacity` |
| Last 30 days | Written now minus written 30 days ago (one range query, two points) |

- **Owner** comes from the storage group name: the `api.owners` rules in config, tried in order, first match wins.
  With no rules (the default: the site's group names follow no pattern) or when no rule
  matches (and always for PowerFlex volumes), the owner is who uses it: the OpenShift cluster and namespace of the
  PV on it, else the vSphere compute cluster whose hosts see it (the first by name), else "Other hosts" (non-ESXi
  SDCs), else "Not in use".

  ```yaml
  api:
    owners:
      - match: '^SG_([A-Z0-9]+)_'          # SG_ORA_PROD_RDM -> ORA
        owner: '$1'
      - match: '^ocp-dev'                  # on: group (default), cluster or namespace
        on: cluster
        owner: 'Dev platform'
  ```
- A device in a cascaded parent and child group counts in both group rows but once for its owner. Its share of
  written space comes from the smallest group it is in that has a number (the child).
- Written space is PowerMax only; PowerFlex volumes count in given space. ONTAP LUNs are in the topology (from Harvest) but have no written-space number yet.
- **To confirm on site:** that the volume list accepts `allocated_percent` in its select. If Unisphere refuses the
  select (400), the collector reads every attribute instead (heavier); then drop it from `volumeFields`.
- **To confirm on site:** that the enhanced `performance-categories/StorageGroup` answer carries `AllocatedCapacity`
  (it is a StorageGroup metric in Unisphere 10; run `sanset probe`). Without it the page shows given space only.

## Reclaim and risks (`/reclaim`, `GET /api/reclaim?kind=&safe=1|0&offset=&limit=`)
Computed once per topology snapshot (cached), then filtered and paged on the server. At full estate scale the whole
list takes about 0.4 s to build.

Nothing a host sees, a datastore, RDM or PV uses, or that is replicated or a snapshot is ever Safe. When a check
cannot be made, the row says "check first" and why.

| Candidate | Rule | Verdict |
|---|---|---|
| Unused LUN | hosts see it, no datastore, no RDM, no OpenShift PV, no non-ESXi PowerFlex SDC | Check: unmask from the hosts first |
| PowerMax device, no storage group | no host, no PV, in no storage group | Check: SRDF and SnapVX are read per storage group, so a target is not ruled out |
| Empty datastore | judged per device across all vCenters: no VM on it in any vCenter, no RDM, no PV | Check: kuparashit lists no files; unmount in every vCenter |
| Unmapped PowerFlex volume | mapped to no SDC, no host sees it, no datastore, RDM or PV | Safe (no PowerFlex replication on site); snapshots: check first |
| Unbound OpenShift PV | phase is not Bound, no pods | Check: a Retain PV may hold data on purpose |

Replication (API side, from the metrics store, docs/replication.md): a device whose storage group is in SRDF, or
an ONTAP LUN (found by serial in `lun_labels`) whose volume is a SnapMirror source or destination, says
"In SRDF ..." / "In SnapMirror ..." and is never safe. SnapVX snapshots on its group mean check first. The LUN
page's delete check does the same (verdicts `replicated` and `check_first`) and lists what it could not read.
A device that is a datastore in two vCenters is one row, sized once.

Sizes: the headline leads with space back, the allocated size where the array reports it: PowerMax
`allocated_percent` of the device (volume list, hourly), PowerFlex VTree `netCapacityInUseInKb` (one statistics
call per hour; only for a volume alone in its VTree), ONTAP `lun_size_used` (Harvest). Provisioned size is shown
next to it. Thin devices make provisioned many times larger.

Risks: VMs whose every working path is on one fabric (needs switch data), active zones with a member logged in
nowhere, and the build issues `hba_not_logged_in`, `zone_member_unresolved`, `hba_not_zoned`, `rdm_no_hosts`,
`lun_conflict`, `path_host_blind`.

## No I/O for 30 days (`/reclaim`, `GET /api/reclaim/idle`)

Storage groups, PowerFlex volumes and NetApp LUNs and volumes that still hold space but did no I/O for a
month, with who uses them and their owner. See [inactive.md](inactive.md).

## NetApp volume sizes (`/reclaim`, `GET /api/reclaim/netapp?dir=grow|shrink&q=&offset=&limit=`)
For every ONTAP volume that holds LUNs (volumes without LUNs are skipped), the size it should have:

    need  = max((LUNs + overwrite) / (1 - reserve%), LUNs + overwrite + snapshots)
    right = need + 10%, rounded up to a GiB

| Input | Harvest metric (default Rest templates, already polled) |
|---|---|
| LUNs | sum of `lun_size` per cluster, SVM, volume (`lun_size_used` shown as written) |
| reserve% | `volume_snapshot_reserve_percent` (share of the volume kept for snapshots) |
| snapshots | `volume_snapshots_size_used`, highest of the last 7 days |
| overwrite | `volume_overwrite_reserve_total` (fractional reserve on thick LUNs) |
| size | `volume_size` (includes the snapshot reserve) |
| autosize, type | `volume_autosize_maximum_size`, `volume_labels{autosize_mode, type, snapshot_policy}` |

- **Too small** (risk, listed first): the volume is under need + 5%. The LUNs add up to more than the volume
  (thin overcommit), snapshots spill past the reserve into LUN space, or less than 5% is left. When autosize is
  `grow`/`grow_shrink` and its maximum reaches the right size, the row says "Autosize covers it" (ONTAP does not
  autogrow to make room for a new snapshot, so it is still listed).
- **Too big**: the volume is over the right size by at least 10% of its size and 10 GiB.
  Only when Harvest gave the volume's snapshot use, snapshot reserve and type: a missing series reads as 0 and
  would shrink too far. Those volumes are counted as `Unsure`, not listed.
- The volume's snapshot reserve % is always kept: the right size is worked out around it (a 20% reserve stays 20%
  of the new size), and SANset never suggests lowering the reserve (Gilad, 2026-12-07).
- SnapMirror destinations (`type` dp or ls) are skipped: they follow the source's size.
- Rules from NetApp: keep a LUN 5-10% smaller than its volume (KB "recommended volume size relative to LUN size");
  snapshot reserve and fractional reserve per "Recommended volume and file or LUN configuration combinations".
- 9 instant queries per answer, LUNs summed in Go; cached 1 minute. SANset changes nothing.

## In Dell terms (array page Capacity tab, Capacity page; `GET /api/dell/capacity?array=`)

No new call. Per PowerMax SRP and PowerFlex storage pool, and one total row per array or system:

| Column | PowerMax SRP | PowerFlex pool |
|---|---|---|
| Usable, used, free | `sanset_powermax_srp_capacity_bytes`, `_used_bytes` | `sanset_powerflex_pool_capacity_bytes`, `_used_bytes` |
| Allocated | `sanset_powermax_srp_allocated_bytes` (written by hosts) | provisioned by volumes |
| Subscribed, overcommit % | `sanset_powermax_srp_subscribed_bytes` / usable | `sanset_powerflex_pool_subscribed_bytes` (sum of volume sizes from the hourly inventory, snapshots left out; also `_thin_provisioned_bytes`, `_thick_provisioned_bytes`) |
| DRR, overall efficiency | `sanset_powermax_srp_drr`, `_efficiency_ratio` | not read |
| Effective used % | `sanset_powermax_srp_effective_used_percent` | not read |
| Snapshot space | `sanset_powermax_srp_snapshot_used_bytes`, `_snapshot_total_bytes` | not read (would need new pool statistics properties) |

The SRP values come from the SRP read SANset already makes (`sloprovisioning/symmetrix/{id}/srp/{srp}`,
hourly), block `srp_efficiency` / `srp_capacity` or top level. Key names differ by release, so several
spellings are tried (`data_reduction_ratio_to_one`, `overall_efficiency_ratio_to_one`, `subscribed_allocated_tb`,
`snapshot_modified_tb`, `total_snapshot_allocated_cap_gb`, `effective_used_capacity_percent`, ratios as `2.4:1` too).
Check on site with `sanset probe`. Anything not sent is **not read** (null in JSON), never 0. The total's DRR is
weighted by used space.

Also fixed in this round: `Subscribed` is null (not 0) for platforms where it is not read (ONTAP), and
a forecast over 10 years (a pool barely growing) is no date ("not growing"), not "full in 36502036084578 days".

## Capacity graphs (`/capacity?view=graphs`, `GET /api/capacity/history?range=&platform=&array=`)

Pick a platform and a system (PowerMax array, NetApp cluster, PowerFlex system, VAST cluster), then
all or some of its pools (SRPs, aggregates, storage pools), and a range: 1d, 7d, 30d, 90d, 180d, 1y.
URL keeps every choice (`plat`, `sys`, `pools`, `range`, `show`, `sort`).

- **Tiles**: used (% of size), free, grew over the range (+ per day; per week in the tooltip),
  subscribed (% of usable), written by hosts (PowerMax allocated), snapshots, data reduction.
- **Space over time**: used (filled), size, subscribed (dashed), written by hosts, snapshots for the
  picked pools added up; click a legend item to hide or show its line. **Compare** draws each pool's
  used as % of its size (7 largest; hues in a fixed order).
- **Change per hour / day / week** (bars, per hour up to 2 days, per week past 120 days) and data
  reduction over time (weighted by used), or the biggest growers where reduction is not read.
- **Table**: every pool with used, size, full, grew, per day, per week, subscribed, reduction; sort by
  growth, fullness, used or name; a row click adds or removes the pool. With no system picked the
  lines are systems (their pools added up) and a row click opens that system.

Points: 15 min (1d), 1 h (7d), 6 h (30d), 1 day (90d+), each the highest in its window
(`max_over_time`). Growth = used now minus used at the start; per day = least-squares slope.
Series read (stored only, no new array call):

| Platform | used / size | subscribed | written by hosts | snapshots | reduction |
|---|---|---|---|---|---|
| PowerMax | srp_used / srp_capacity | srp_subscribed | srp_allocated | srp_snapshot_used | srp_drr |
| NetApp (Harvest) | aggr_space_used / total | sum volume_size by aggr | – | sum volume_snapshots_size_used by aggr | aggr_logical / physical_used_wo_snapshots |
| PowerFlex | pool_used / pool_capacity | pool_subscribed | – | – | – |
| VAST | cluster_physical_used / physical | sum volume_size by cluster | – | – | data_reduction_ratio |

A measure with no number is left out (never drawn as 0). Without a system only used and size are read
(the systems view and top growers). Answers are cached 1 minute (5 minutes at 6-hour and daily points).
Site picker applies to the systems view. Assumption to check on site: Harvest's `volume_size` and
`volume_snapshots_size_used` carry the `aggr` label (Harvest's volume template has it as an instance key).
The browser demo's pools now have a daily snapshot saw tooth (drop at 02:00) and PowerFlex pools grow.
