# Slowly getting worse (slow decay report)

Alerts and the hour-of-week anomaly (docs/anomaly.md) catch sudden change.
Nothing caught creep: a storage group 10% slower every week is never "off
normal", because its normal moves with it. This report compares each object
with **itself** over 5 weekly windows: this week against 4 weeks ago, and the
trend between. Code: internal/api/decay.go.

## What is compared

| Object | Measure | Min change | Min ratio |
| --- | --- | --- | --- |
| PowerMax array | pool (SRP) latency p95 | 0.3 ms | 1.25 |
| PowerMax array | IOPS (sum of its storage groups) | 2,000 | 1.3 |
| Storage group (top 20) | write latency p95 | 0.3 ms | 1.3 |
| Storage group (top 20) | IOPS (weekly average) | 500 | 1.3 |
| Storage group (top 20) | I/O size (MB/s over IOPS, groups over 50 IOPS) | 8 KB | 1.3 |
| FE director | busy p95 | 8 points | 1.2 |
| FE port (top 20) | busy p95 | 8 points | 1.2 |
| Pool (PowerMax SRP, PowerFlex pool, ONTAP aggregate) | used % growth per week (faster than before) | 0.25 points/week | 1.5 |
| PowerFlex system | p95 over its volumes of each volume's write latency p95 | 0.3 ms | 1.25 |
| ONTAP cluster | p95 over its LUNs of each LUN's weekly mean write latency (a per-LUN p95 ran past VictoriaMetrics' query time limit at full scale) | 0.3 ms | 1.25 |
| MDS switch | port busy: p95 over its ports of each port's p95 | 8 points | 1.2 |
| MDS switch | CRC errors per week | 100 | 2 |
| ESXi cluster | hosts with paths down (weekly average of active paths more than half a path under all paths) | 2 hosts | 1.5 |
| ESXi cluster | p95 over its VMs of each VM's weekly average write latency | 0.3 ms | 1.25 |

A row shows when, for its measure, all of these hold:

- this week minus 4 weeks ago is at least the min change (noise stays out);
- this week is at least min ratio times 4 weeks ago (the old value floored, so
  near-zero values do not give x50);
- at least 2 of the 4 week-to-week steps went up (by more than a tenth of the
  min change). One bad week is not creep: the alerts and the off-normal list cover it;
- the first and last week have data and at most one week is missing (new
  objects are left out).

Rows are ranked by the ratio (how many times worse than its own past).
**Steady**: up 3 or 4 weeks of 4. Each row carries the 5 weekly points, the
least-squares slope per week, and how many weeks went up.

## How it is read

One range read per series family: start = 4 weeks ago, end = the start of
this hour, step = 1 week, each point a `[1w]` window (`quantile_over_time(0.95)`
for latency and busy, `avg_over_time` for IOPS, MB/s and paths, `increase` for
CRC errors). Pools: used and capacity with `last_over_time(...[1d])` at 6
weekly points, so 5 weekly growths. 19 reads in all, at most 4 at a time
(`metricsParallel`), through the same query slots and timeouts as every page.
No source is read. PowerFlex and ONTAP are folded per system inside
VictoriaMetrics (`quantile by`); VMs and ESXi hosts are mapped to their
cluster from topology.db.

Each api replica works it out once an hour (cache, 2-minute budget) and
answers from memory after that. The heaviest read is the VMs' weekly average
(36k series x 5 points).

## Where it shows

- Performance hub > **Slowly getting worse** (`/decay`): filter by kind and
  name, 5-week sparkline per row, "How this works" lists the thresholds and how
  many objects each measure compared.
- Morning brief: the 2 worst steady rows at 1.5x or more, as to-do lines,
  once the report is in the cache (the brief never waits for it).
- `GET /api/decay?kind=sg,array&q=text&offset=0&limit=50` and MCP tool `slow_decay`.

## Demo

internal/demo/decay.go: 3 storage groups (latency, IOPS, MB/s), one array's
pool latency, one FE director, one PowerFlex system, one ONTAP cluster, one MDS
switch (busy and CRC errors), one ESXi cluster's VMs and one SRP's growth
crept over 5 weeks. The past is made better and the last 7 days are untouched,
so every page about now shows the same numbers as before. The demo answers a
`[1w]` window with the mean of 8 instants of the week before each point.

## Assumptions

- Thresholds are constants (no config keys): the same for every site, chosen
  to keep 5-minute noise out at 5 weeks. They are listed on the page.
- p95 of a week, not the mean: creep in the busy hours matters most.
- Fan-in per array port over time is not shown: the topology keeps change
  rows, not weekly counts (docs/changes.md). Hosts with paths down are read
  from Aria's path counts (`sanset_esx_paths`, `sanset_esx_paths_active`).
- No site filter yet.
