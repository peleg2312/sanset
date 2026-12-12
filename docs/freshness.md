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
| other | 3 intervals (the row's own interval: Harvest's NetApp clusters are read hourly, so 3 h) |

Override per type in config (hot-reloaded):

```yaml
api:
  stale_after: {unisphere: 15m, aria: 20m}
```

**Per array, not per Unisphere.** A PowerMax array whose last cycle took its performance numbers from its
own stream (`sanset_powermax_perf_source` = telemetry, docs/powermax-telemetry.md) and whose last push is
within the Unisphere limit is fresh even when its Unisphere is late: it is listed in `Streams` (array -> push
age), left out of that source's `Covers` and note, and pages, the VM diagnosis, object pages, Home tiles and
the late-array "as of" numbers treat it as live. An array read from Unisphere (poll, fallback, waiting, or a
stream past the limit) keeps the source's age. The source itself stays stale (inventory, capacity and the
categories a stream does not carry come from Unisphere); when every array streams, its note says
"PowerMax inventory and capacity (performance comes from the arrays' own streams)". The inventory hold
(removal checks) still names every array of a late Unisphere. On the Sources telemetry table, a stream seen
on an array that was polled reads "64 s ago, not used", with the numbers' own age.

A source that never succeeded has no age and is not marked stale here (the Sources page shows it as
unknown or failing).

## Where it shows

- VM page: the diagnosis marks each step fed by a stale Unisphere or PowerFlex gateway (`DiagHop.Stale`,
  `Diagnosis.Stale`, set per answer on the cached diagnosis). Those steps fold into "N steps with old numbers"
  with a "?", never a tick; a VM that is not slow gets "Not known now: its storage numbers are old", the
  status pill "? Array numbers old" (never "Healthy"), and the simple path greys the array and storage stops.
- Object pages (`/o/pmax-*`, `/o/pflex-*`): the same stale line as the array page (`ObjPage.Stale`); a
  verdict that would be green reads "Not known now: its numbers are 25 min old" with a "?".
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

A vCenter that a `vcenter` source delivered for in the last 15 minutes (`sanset_vcenter_vms{instance, vc}`,
the collector's `vcCover` window) is fed by vCenter, not Aria: it is in `VCenter` (vCenter -> vcenter source),
left out of `Aria` and of the Aria's `Covers` (listed in its `ByVCenter`), so a down Aria marks none of its VMs
stale or "as of", and the VM page says "vCenter ... has no samples" instead of naming Aria.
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

## Why a source fails, partial cycles and paused sources

- Why a source fails (kind, plain reason, the source's own hint) comes from
  `sanset_source_last_error_timestamp{kind,reason,hint}`: docs/diagnostics.md.
- A **partial** cycle (it brought data, but one array or category failed, e.g. one
  Symmetrix answering HTTP 503 behind a working Unisphere) sets
  `sanset_source_last_success_timestamp` (its data is fresh) and
  `sanset_pull_partial` 1; it still counts in `sanset_pull_failures_total`. Before, one
  array down made the whole Unisphere "failing: never succeeded" while the other
  arrays' numbers came in. The page shows it as **half working** (status late): "the last cycle got only
  part of the data", with why. Grafana alert `SansetSourcePartial` fires when it stays partial 30 min.
- A **paused** source (`sources[].disabled`, or paused in Settings) is listed with
  status `paused`, never as stale, never in the freshness notes.
- A source that never answered says "Not collected: ... has never answered" in the
  page notes, never "numbers 0 min old".

### Vendor behaviour the hints rely on (Go 1.26 standard library, src/net, src/crypto/x509, src/net/http)

| Error text (Go) | Meaning | Hint |
| --- | --- | --- |
| `connect: connection refused` (ECONNREFUSED) | nothing listens on host:port | check URL/port, service up |
| `no such host` (net.errNoSuchHost, net/net.go) | DNS name does not resolve | use a resolvable name or the IP |
| `x509: certificate has expired or is not yet valid` (crypto/x509/verify.go) | expired, or clock skew | renew, check clocks |
| `x509: certificate is valid for A, not B` (HostnameError) | URL host not in the certificate | use the certificate's name |
| `x509: certificate signed by unknown authority` | CA not trusted | set `ca_file` |
| `(Client.Timeout exceeded while awaiting headers)` (net/http/client.go), `context deadline exceeded`, `i/o timeout` | no answer in time | firewall drop or slow source |
| HTTP 401 / 403 / 404 / 429 / 503 | sign-in refused / no read right / wrong path or version / busy | httpx.Explain kinds (docs/diagnostics.md) |
