# Latency heatmap (`/heatmap`, `GET /api/heatmap`)

Rows are PowerMax storage groups, ONTAP volumes and PowerFlex volumes; columns are time cells
(24 h in 30-minute cells, 7 days in 4-hour cells, 30 days in daily cells). Worst rows first, 15 at a time.

| Platform | Write latency | IOPS | Row |
|---|---|---|---|
| PowerMax | `sanset_powermax_storage_group_write_response_time` (ms, Unisphere `WriteResponseTime`) | `sanset_powermax_storage_group_host_ios` | array, storage group id |
| ONTAP | `volume_write_latency` (Harvest RestPerf, microseconds) | `volume_total_ops` | cluster, svm/volume |
| PowerFlex | `sanset_powerflex_volume_write_latency_ms` | read + write IOPS | system, volume |

- A cell is the highest value inside it (`max_over_time`), so a short spike is not averaged away.
- "Latency vs own 4-week normal" divides each cell by the row's 28-day median, floored at 0.5 ms. PowerMax and
  PowerFlex read the collector's stored median (`sanset_baseline_write_latency_ms`); ONTAP and a fresh install
  compute it (`quantile_over_time(0.5, ...[28d])`).
- "Hide cells under N IOPS" blanks cells where the row's average IOPS was below N, so idle groups with noisy
  latency do not crowd out busy ones.
- One answer per range holds every platform, read side by side. It is fresh 60 s (24h), 15 min (7d) or 1 h (30d),
  and warmed every 5 minutes. Platform, array, sorting, the IOPS filter and paging run on it.
- Assumption to confirm: the Unisphere StorageGroup metric is named `WriteResponseTime` and Harvest's volume
  metrics `volume_write_latency` and `volume_total_ops`.

## Row kinds (`?kind=`)

The default rows are groups and volumes. **Rows** picks the others (`kind=pool`, `kind=port`, `kind=all`); they are in the
same cached answer per range (4 more latency reads and their 28-day medians).

| Kind | Platform | Write latency | IOPS | Row |
|---|---|---|---|---|
| pool | PowerMax SRP | `sanset_powermax_srp_response_time` (Unisphere SRP `ResponseTime`, ms) | `sanset_powermax_srp_host_ios` | array, SRP |
| pool | PowerFlex pool | `sanset_powerflex_sds_disk_write_latency_ms`, worst SDS disk of the pool (PowerFlex has no pool latency) | pool read + write IOPS | system, pool |
| pool | ONTAP aggregate | `headroom_aggr_current_latency / 1000` (Harvest HeadroomAggr, µs) | `headroom_aggr_current_ops` | cluster, aggregate |
| port | PowerMax FE port | `sanset_powermax_fe_port_response_time` (only where the release sends it) | `sanset_powermax_fe_port_host_ios` | array, port |

## Write pending (`?mode=wp`, Show > Write pending)

PowerMax only, cells in %: the array's cache write pending (`sanset_powermax_array_percent_cache_wp`, Unisphere Array
`PercentCacheWP`) as one row per array, and each storage group's write-pending slots against its own limit
(`sanset_powermax_storage_group_wp_count` / `sanset_powermax_storage_group_max_wp_threshold`, Unisphere StorageGroup
`WPCount` and `MaxWPThreshold`). Both series are already collected (internal/sources/unisphere/writepend.go and deep.go);
no new read. `MaxWPThreshold` is only in the full StorageGroup answer: without it the groups are left out and the page
says so (`Notes`). Colours: under 20, 20-40, 40-60, 60-80, 80% and up. 3 reads, cached like the latency answer.

## Recurring patterns (`GET /api/heatmap/patterns?platform=&kind=&array=&limit=`)

Notes beside the grid: rows hot at the same hour of the week in at least 3 of the last 4 weeks, for example
"SG_BACKUP: busy every day 01:00-04:00 (likely a backup or batch window), 4 of 4 weeks, 6.1 ms vs 1.8".

- Candidates: rows of the 7-day answer (every kind) whose cells went over twice their median (floored at 0.5 ms) and
  over 1 ms in a run that ended before now; rows with several separate runs first (a daily job shows 7 times, an
  incident once), then the peakiest; at most 300.
- One hourly read per platform and kind over 4 weeks (`max_over_time(...[1h])`, label regex limited to the candidates).
- An hour is hot at twice the row's 4-week median and at least 1 ms. A row hot in more than 40% of its hours is busy,
  not patterned. Weeks are counted on the wall clock (`seasonBack`, the hour-of-week code of docs/anomaly.md), so a
  DST change does not move 02:00.
- Hot hours next to each other on one day make a window; the same window on all 7 days reads "every day", Monday to
  Friday "weekdays", Saturday and Sunday "weekends". A guess is added only where it is usual: night windows
  (from 20:00 or ending by 07:00) "likely a backup or batch window", weekday 07:00-10:00 "likely the morning start".
- Built at most hourly and warmed with the other pages; under 3 weeks of history the page says nothing can repeat yet.
- MCP `recurring_patterns`.

## Assumptions to confirm on site

- Unisphere SRP category sends `ResponseTime` and `HostIOs`; FE port `ResponseTime` exists only on newer releases (the
  port rows are empty otherwise).
- Harvest's HeadroomAggr template is on (RestPerf/ZapiPerf; KeyPerf has none): without it there are no aggregate rows.
