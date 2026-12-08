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
- Not built from the mockup yet: pools and array front-end ports as row types, the write-pending colouring and the
  "recurring patterns" notes.
