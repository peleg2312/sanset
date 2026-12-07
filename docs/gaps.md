# Gap checker (no-gap rule 5)

Runs in the active collector every 5 minutes (4 minutes after the boundary,
after the sources' own cycles), when `collector.vmauth_url` is set.

For each source with a per-object metric it asks VictoriaMetrics, over the last
`collector.refill_max` (default 24 h), how many series of that metric have a
sample in each 5-minute bucket:

    count(count_over_time(<metric>{instance="<source>"}[300s]))

The expected count is the most series seen in any bucket of that window. A
bucket under 95 % of it is a gap. The newest two buckets are skipped, because
sources publish late.

| Source | Metric counted | On a gap |
| --- | --- | --- |
| Aria | `sanset_vm_read_latency_ms` | refill from the earliest gap (Aria keeps history) |
| Unisphere | `sanset_powermax_storage_group_host_ios` | refill with `time_range` (up to 24 h) |
| MDS | `sanset_mds_port_rx_bytes_total` | report only: counters are cumulative, the next delta covers it |
| PowerFlex | `sanset_powerflex_volume_read_iops` | report only: the gateway keeps no history |

Each gap bucket is handed to a refill **once**. A bucket that stays short
afterwards is beyond the source's history; it keeps showing in the metrics but
does not trigger another refill, so a permanent hole cannot cause a refill
storm.

## Metrics for Grafana alerting

- `sanset_gap_buckets{source,instance}`: short buckets in the window.
- `sanset_gap_coverage_ratio{source,instance}`: coverage of the newest settled bucket.
- `sanset_gap_refills_total{source,instance}`: refills requested.

Suggested alert: `sanset_gap_coverage_ratio < 0.95` for 15 minutes.
