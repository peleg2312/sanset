# Stale-data marker

When a source's numbers are old, SANset says so where the numbers are read.

## Data age

`GET /api/freshness` (cached one minute, the UI polls it every minute) gives each source's data age:

    age = (now - sanset_source_last_success_timestamp) + sanset_pull_lag_seconds

The lag is the source's own sample time at that pull (Unisphere interval end, Aria sample time), so a
source that answers on time but serves old intervals is stale too. MDS and PowerFlex report lag 0
(cumulative counters), so their age is the time since their last good cycle.

It reuses the Sources page answer (`/api/sources`, same cache): no extra VictoriaMetrics query. Two small
topology queries (once per snapshot) say which Unisphere reports each PowerMax array and which gateway
each PowerFlex system. MDS sources are named after their switch.

A source is stale when its age is over the limit for its type:

| Type | Limit |
|---|---|
| unisphere | 10 min |
| aria, mds, powerflex | 15 min |
| openshift | 3 h |
| ucs | 50 h |
| kuparashit (vCenter exports) | 26 h |
| other | 3 intervals |

Override per type in config (hot-reloaded):

```yaml
api:
  stale_after: {unisphere: 15m, aria: 20m}
```

A source that never succeeded has no age and is not marked stale here (the Sources page shows it as
unknown or failing).

## Where it shows

- Header: an amber badge ("Unisphere unis04 stale", or "3 sources stale") linking to Sources, filtered to stale.
- Pages, one short line per stale source whose numbers the page shows, e.g.
  "PowerMax 000197900412 numbers are 25 min old (Unisphere unis04 last answered 21:10)":
  VM page (its arrays, PowerFlex systems, switches, and Aria), LUN/device page, LUN list (storage group stats;
  the array filter narrows it), Capacity, Heatmap, Noisy neighbours, Fabrics, switch page, Congestion.
  Component: `web/src/components/Stale.tsx` (`<StaleNote types arrays systems switches />`).
- Sources page: a "Stale numbers" filter, the stale line on top, stale rows highlighted, and each source's
  data age against its limit.
- MCP and Ask SANset: tools that carry numbers (`Tool.Uses`) start their answer with
  `Stale data: <line>. Say so when you use these numbers.` when a source of those types is stale.
  The note is per type, not per object: `diagnose_vm` mentions a stale Unisphere even if that VM's
  array is on another one.

## Aria down

Storage rows on Home come from the arrays and stay. Slow VM numbers keep their last known value, marked
"as of 03:02, Aria down"; a replica that never saw Aria answer says "unknown". Never 0 and green. The VM
verdict says "Aria has sent nothing for 20 min" when the VM had latency before. Home and the daily report
are rebuilt as soon as a source turns stale or fresh. Demo: `demo.Metrics.AriaDown`.

Per Aria: each Aria writes `sanset_aria_vcenter_vms{instance, vc}` every cycle. When one Aria is down, only
its vCenters' VMs are "as of" or unknown (`StaleVCs`); the others stay live. The VM page's stale line and the
VM verdict follow the VM's own vCenter. Without that series (older collector) a stale Aria marks every VM.
Demo: `demo.Metrics.Down`.

One vCenter of an Aria that answers: Aria keeps answering while one of its vCenter adapters stops collecting
(vCenter password or certificate changed, a remote collector or cloud proxy down). The collector writes
`sanset_aria_vcenter_newest_timestamp_seconds{instance, vc}` (the newest sample of that vCenter's VMs) every
cycle. A vCenter whose newest numbers are older than the Aria limit is listed in that source's `LateVCs`
(vCenter -> age): its VMs are "as of" like a stale Aria's, the VM page shows "VM latency and IOPS in vc07,
numbers 50 min old (aria-1 gets none from this vCenter)", and the Sources page row names it.

A vCenter whose Aria collector publishes late (but publishes) is still read in full: the collector's window
starts at that vCenter's own newest sample, up to 30 minutes back (`docs/sources.md`).

## Unisphere late

Its arrays keep their storage groups, directors and causes on Home: the last value in 24 h, marked
"as of 21:10, Unisphere late" (`Estate.ArraysAsOf`). Before, they dropped once the 15-minute window was empty.

## Demo

`unis04` last answered 21 min ago with a 4 min lag: its arrays' numbers are 25 min old. Every other
source is fresh.

## Check on site

- That `sanset_pull_lag_seconds` really is "now minus newest source timestamp" for each collector
  (Aria and Unisphere set it; MDS, PowerFlex and OpenShift leave it at 0).
- The limits against real Unisphere and Aria delays (Aria can trail 5 to 10 minutes on its own).

## Vendor behaviour (VictoriaMetrics, checked against docs.victoriametrics.com single-node docs)

- Query latency: VictoriaMetrics may hide samples close to the current time (`-search.latencyOffset`, default 30s). The gap checker skips the newest 2 intervals, so this does not count as a gap.
- Backfilling: the docs say the response cache may need a flush after importing historical data. Refills write old samples, so the gap checker queries with `nocache=1` (`VMClient.NoCache`); other queries keep the cache.
- Deduplication: `-dedup.minScrapeInterval=1m` keeps one sample per series per minute. Exact repeats (re-emit with the source timestamp) collapse; do not write the same series more often than once a minute.
- Values: NaN and +-Inf are not written (`sanset_samples_dropped_total{reason}`), nor timestamps before 1970 (a missing source time).
- `sanset_pull_failures_total` exists at 0 from a source's first cycle, so `increase()` sees the first failure.
