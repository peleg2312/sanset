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
- Not built yet: front-end director headroom from the mockup.

## By owner and by storage group (`/capacity?view=owners|groups`)
`GET /api/capacity/summary`, `GET /api/capacity/owners?q=&sort=&offset=&limit=`,
`GET /api/capacity/groups?q=&array=&owner=&app=&platform=&sort=&offset=&limit=` (`app`: see docs/apps.md; sort: `size`, `used`, `pct`, `growth`,
`devices`/`groups`, `owner`, `group`; `-` for descending). Built once a minute per snapshot; at site scale the
first answer takes about 0.5 s, pages after that a few ms.

| Number | From |
|---|---|
| Given | Sum of the device sizes in the group (topology: Unisphere volumes `cap_gb`, PowerFlex volume size) |
| Written | Unisphere `StorageGroup` performance metric `AllocatedCapacity` (GB), stored as `sanset_powermax_storage_group_allocated_capacity` |
| Last 30 days | Written now minus written 30 days ago (one range query, two points) |

- **Owner** comes from the storage group name: the `api.owners` rules in config, tried in order, first match wins.
  With no rules, the default drops `SG_`/`_SG` and `_RDM` (`SG_ORA_PROD_RDM` is owned by `ORA_PROD`). When no rule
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
- Written space is PowerMax only; PowerFlex volumes count in given space. ONTAP LUNs are not in the topology.
- **To confirm on site:** that the enhanced `performance-categories/StorageGroup` answer carries `AllocatedCapacity`
  (it is a StorageGroup metric in Unisphere 10; run `sanset probe`). Without it the page shows given space only.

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
- The volume's snapshot reserve % is always kept: the right size is worked out around it (a 20% reserve stays 20%
  of the new size), and SANset never suggests lowering the reserve (Gilad, 2026-12-07).
- SnapMirror destinations (`type` dp or ls) are skipped: they follow the source's size.
- Rules from NetApp: keep a LUN 5-10% smaller than its volume (KB "recommended volume size relative to LUN size");
  snapshot reserve and fractional reserve per "Recommended volume and file or LUN configuration combinations".
- 9 instant queries per answer, LUNs summed in Go; cached 1 minute. SANset changes nothing.
