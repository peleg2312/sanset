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

Buckets before the first stored sample of an instance are not gaps: they are
from before SANset polled it (new install, new source). Counting them made a new
install report a day of gaps and refill a whole day at once.

An Aria refill is pulled in 30-minute steps, one per cycle
(`aria.Collector.RefillStep`): a whole day for 18k VMs in one cycle is ~40M
samples and ran the collector out of memory (11 GB) in the full-scale
simulation. In steps a day is caught up in about four hours, peaking near
350 MB per Aria. Each cycle pulls the current window (last two intervals)
first, then one refill step if the time left before the cycle deadline covers
it. Current latency never waits behind a refill. `sanset_pull_refill_pending_seconds`
shows how much is still to refill. Unisphere cannot step (its `time_range`
always ends now), so each call already holds the current interval; a 24-hour
refill of one Unisphere server peaked at about 200 MB.

A Unisphere cycle asks without `time_range` (the newest interval only) only when at
most one interval closed since the last stored one (measured on Unisphere's clock).
With two, for example after a skipped cycle or an interval Unisphere closed late,
it asks `time_range eq 1`; before, the older of the two was lost until the gap
checker asked for the whole hour again.

Each gap bucket is handed to a refill **once**. A bucket that stays short
afterwards is beyond the source's history; it keeps showing in the metrics but
does not trigger another refill, so a permanent hole cannot cause a refill
storm. Each gap bucket is logged once too: MDS and PowerFlex cannot refill, and
their old holes stay quiet.

## Metrics for Grafana alerting

- `sanset_gap_buckets{source,instance}`: short buckets in the window.
- `sanset_gap_coverage_ratio{source,instance}`: coverage of the newest settled bucket.
- `sanset_gap_refills_total{source,instance}`: refills requested.

Suggested alert: `sanset_gap_coverage_ratio < 0.95` for 15 minutes.

## After a leader failover or restart

The Aria and Unisphere collectors keep "newest stored source timestamp" in memory. A collector that takes over
(the other replica became leader, or the pod restarted) asks the metrics store once, at its first cycle
(`max(tlast_over_time(...))` of the gap metric, per array for Unisphere, at most `collector.refill_max` back), and
starts from there: the failover hole is pulled in the first cycle (current window first, the rest as refill
steps) instead of waiting 10-15 minutes for the gap checker. Needs `collector.vmauth_url`; if the store does not
answer, it tries again at the next cycles (up to 6 times) and the gap checker remains the backstop.
