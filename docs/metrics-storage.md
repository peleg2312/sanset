# Metric storage: used, free, days left

Settings > System > **Metric storage** shows, for each VictoriaMetrics copy (the 2 built-in single-node copies, or the
external one with `victoriametrics.external`):

| Column | From |
| --- | --- |
| Disk used, free | `vm_data_size_bytes` (all types), `vm_free_disk_space_bytes` |
| Floor ("stops writes under") | `vm_free_disk_space_limit_bytes` (newer releases), else the running flag `flag{name="storage.minFreeDiskSpaceBytes"}`, else config.yaml `api.metrics_db.min_free_disk` (Helm `victoriametrics.minFreeDiskSpace`), else VictoriaMetrics' default |
| Retention | `flag{name="retentionPeriod"}`, else `api.metrics_db.retention` (Helm `victoriametrics.retention`), else 1 month |
| Samples/s | `rate(vm_rows_added_to_storage_total[1h])` minus `rate(vm_deduplicated_samples_total{type="merge"}[1h])`: what is kept. Both vmagents send every sample; dedup keeps one per minute, so "sent" can be about twice "kept" |
| Bytes per sample | `vm_data_size_bytes{type=~"storage/.*"}` / `vm_rows{type=~"storage/.*"}` |
| GB/day | linear trend of `vm_data_size_bytes` over 7 days (`deriv`); with under 1 day of history, samples/s x 86400 x bytes per sample ("rate") |
| Fills in | (free - floor) / GB/day |
| Steady state at retention | samples/day x bytes per sample x retention days + index size, against the room above the floor (used + free - floor) |

These are VictoriaMetrics' own metrics, which vmagent already scrapes every minute (pods annotated `sanset.io/scrape`).
No new source read. An external VictoriaMetrics shows them only if it stores its own metrics
(`-selfScrapeInterval=1m`); otherwise the section says so.

Retention deletes old data, so a copy whose steady state fits (with 10% spare) never fills: "Fills in" then says
"never: retention deletes first" and no days-left alarm is raised, even while the first year is still growing.

## States, Home and Grafana

| State | When |
| --- | --- |
| critical | free at or under the floor (the copy is read-only; vmagent queues), or fills in under 7 days and the steady state does not fit |
| warning | free under 2x the floor, or fills in under 30 days and the steady state does not fit, or the steady state does not fit at all |

A warning or critical copy is one Problem on Home ("SANset's metrics database is filling up", link to Settings > System).
The active collector writes, every 15 minutes with the capacity runway, `sanset_metrics_storage_days_left{copy}`
(only for a copy whose steady state does not fit), `sanset_metrics_storage_free_floor_ratio{copy}` and
`sanset_metrics_storage_growth_bytes_per_day{copy}`. Grafana rules: SansetMetricsDiskFilling (days left < 30, warning),
SansetMetricsDiskFull (< 7, critical), SansetMetricsDiskLow (free under 2x floor, warning) (docs/grafana.md).

API `GET /api/system/metrics-storage` (cached 1 minute), MCP tool `metrics_storage`. The demos show sample figures.

## Floor on site

`deploy/helm/sanset/values.yaml` sets `victoriametrics.minFreeDiskSpace: 120GB` (20% of the 600 GB node disk, above the
kubelet's 10% eviction threshold, docs/deploy.md). Earlier notes said 60 GB; 120 GB is what the chart sets now.
VictoriaMetrics' own default: 10 MB in its docs; v1.158 reports 100 MB (`vm_free_disk_space_limit_bytes`).
With local-path volumes, "free" is the node disk's free space, shared with the other pods on the node.

## Measured at full scale (2026-12-11)

Full-scale estate on slot 0 (sansim `-scale full -day bad`, VictoriaMetrics v1.158.0, one copy, no dedup), `/metrics` read
twice 640 s apart, 7 to 18 minutes after VictoriaMetrics started:

| | Value |
| --- | --- |
| Active series (`storage/hour_metric_ids`) | 1.60 M (plan said about 1 M) |
| Samples kept per second | 16,500 (`vm_rows_added_to_storage_total`; no dedup on one copy) |
| Samples per day | 1.43 billion |
| Bytes per sample now | 9.9 (storage), every part still small: about 11 samples per series |
| Index (indexdb) | 95 MB, +4.8 MB in the 640 s (new series of the bad day) |
| GB/day at 9.9 B/sample | 14.2 GB/day, 5.2 TB/year: an upper bound, not the settled figure |
| GB/day at 0.5 to 1 B/sample (settled) | 0.7 to 1.4 GB/day, 260 to 520 GB/year per copy |

Bytes per sample in the first minutes is dominated by per-block overhead; it drops as merges build big parts with many
samples per series (VictoriaMetrics reports under 1 byte per sample on typical data). The settled number needs hours to
days; the System page shows it from the stored trend once there is 1 day of history. The measured ingest is about
1.8x the 9k samples/s the chart's comment assumes (`values.yaml` says ~0.6 GB/day, ~220 GB/year): with 1-year retention a
copy may need 260 to 520 GB, against 300 GB planned. Watch "Steady state at retention" in the first week; if it does not fit,
shorten `victoriametrics.retention` or give the nodes more disk.

## Assumptions

- "Fits" needs 10% spare (`storeFitMargin`), so a rough steady state does not hide a real fill.
- Growth from the 7-day trend needs at least 1 day of size history; before that the ingest rate is used.
- No new config key: retention and floor come from VictoriaMetrics itself or the existing `api.metrics_db`.
