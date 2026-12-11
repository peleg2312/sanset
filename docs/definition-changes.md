# Definition changes: steps at an upgrade that are not real

Some source upgrades change how a number is computed. ONTAP 9.18.1, for example, changed how
`volume show-space` computes logical referenced and unreferenced capacity
(https://docs.netapp.com/us-en/ontap/release-notes/whats-new-9181.html). The chart then steps at the
upgrade, but the workload did not change, and every baseline would call the step news: an
off-normal latency, a capacity surge, a pool filling faster. SANset marks such a step as
"definition changed with upgrade X → Y, not real" for that object, and the baselines start again from it.

Code: `internal/defchange` (logic, no I/O), `internal/api/defchange.go` (reads, API, MCP).
No model. No new source calls.

## How SANset knows a source was upgraded

Every poll already reads the source's own version and writes it as a series. SANset reads those
series over the last 5 weeks at 10-minute steps (3 range reads):

| Platform | Series | System | Version |
| --- | --- | --- | --- |
| PowerMax | `sanset_powermax_array_info` | `array` | `ucode` |
| ONTAP | Harvest `node_labels` | `cluster` (lowest of its `node`s) | `version` ("NetApp Release 9.18.1: ..." → 9.18.1) |
| PowerFlex | `sanset_source_info{source="powerflex"}` | `instance` | `version` |
| MDS | `sanset_source_info{source="mds"}` | `instance` (the switch) | `version` |

A system's version at each step is the newest one that appeared (the lookback window holds both
for a while). An ONTAP cluster runs the new release once every node has it, so its version is the
lowest of its nodes'. The first step on the new version is the change time (source time, 10-minute
resolution). The same changes show as kind `version` in What changed and on the Rollouts page
(docs/rollouts.md), which read the topology's `versions` table.

## The step test

For each upgrade and each number SANset reads for that platform:

| Platform | Latency | Used space | Workload (must stay steady) |
| --- | --- | --- | --- |
| PowerMax array | storage group write response time, average | SRP used | storage group IOPS, MB/s |
| ONTAP cluster | LUN write latency, average | aggregate used | LUN IOPS, MB/s |
| PowerFlex system | volume write latency, average | pool used | volume IOPS, MB/s |
| MDS switch | – | – | – (known-changes rows only) |

- The median of the 2 hours before the change against the median of the 2 hours after, leaving
  out 15 minutes each side (reboots, takeovers). 5-minute steps; at least 6 samples each side.
- A **step**: the medians differ by at least 15% of the level before (`min_step_pct`) and by at
  least 4 noise widths (1.4826 × the median absolute deviation, both sides pooled); and at least
  80% of the samples before sit below the midpoint and 80% after above it (or the other way round
  for a step down). A spike, a slow ramp or a step an hour earlier fails this.
- **Workload steady**: IOPS and MB/s moved less than 25% (`driver_tol_pct`) and have no step of
  their own.

| Status | When | Baselines |
| --- | --- | --- |
| `marked` (not real) | the number stepped and the workload stayed steady (or, with no workload numbers, a known-changes row covers it) | ignore the step |
| `expected` | a known-changes row covers this upgrade; no step measured (yet, or too small) | ignore it too (the old level is left out) |
| `real` | the number stepped and IOPS or MB/s moved too: a real change | see it, as before |
| `waiting` | the upgrade is less than 2 h 15 min old | see it; judged when the numbers are in |

A finished upgrade is judged once and kept in memory; each api replica and the collector read
the version history again every 10 minutes. About 6 small range reads per new upgrade.

## Known changes

A table in code (`defchange.Builtin`) lists changes the vendors published, so an upgrade is
marked `expected` even before a step is seen:

| Vendor | From version | Kind | Number | Link |
| --- | --- | --- | --- | --- |
| ontap | 9.18.1 | capacity | logical referenced / unreferenced capacity (volume show-space) | https://docs.netapp.com/us-en/ontap/release-notes/whats-new-9181.html |

An upgrade from below the version to it or later matches. Add rows in `api.defchange.known`
(docs/config.md). The link is shown as text; SANset fetches nothing.

## What the baselines do

| Baseline | What it does with an active marker |
| --- | --- |
| Hour-of-week normals (docs/anomaly.md, collector) | a past week from before the change is multiplied by the step (after / before), so the normal is on today's definition; with no measured step the week is left out |
| 4-week median (Insights, Home, collector) | a step in the last 2 weeks: the median times the step (no measured step: no normal, judged by the slow limit alone); an older step: the median is already the new level |
| Slowly getting worse (docs/decay.md) | rows whose system had a step of that kind in the 5 weeks are left out, listed under the report ("N left out") |
| Capacity surge (docs/capacity-surge.md) | a pool whose system had a used-space step in the last 4 hours is not a surge |
| Full date / runway (Capacity, `sanset_capacity_days_left`) | the trend is fitted on the days after the change only (under 7 days: "no trend yet") |
| Alert drafts and noise review (docs/alert-drafts.md) | a firing that starts within 30 minutes of a step on its object is listed with "not counted: definition changed" and left out of the count and verdict |
| Workload fingerprints (docs/fingerprints.md) | they read workload counters only, which a marked step cannot have moved; a known-changes row of kind `workload` leaves the system's objects out of the changed list for 2 days |

## Where it shows

- **What changed > Definition changes** (`/defchanges`): every marker with the upgrade, the
  number before and after, IOPS and MB/s before and after, why, and the known-changes table.
  "Also show real changes" lists `real` and `waiting` too.
- **Charts**: a solid ink line with "definition changed" and the text under the chart: the
  device page's storage object latency, the object pages (PowerMax, NetApp, PowerFlex: latency
  and space charts) and the Capacity page's pool chart (from the pool's `DefChange`).
- **API**: `GET /api/defchanges` (`?platform=&system=&status=marked|expected|real|waiting|dismissed&all=1`),
  `POST /api/defchanges/dismiss {"ID", "Note", "Undo"}`.
- **MCP / Ask SANset**: tool `definition_changes` (`platform`, `system`, `status`).

## "It was real"

An admin (the Settings rule, `api.settings.editors`) can dismiss a marker: the baselines stop
ignoring the step. Kept in the Settings overlay (section `defchange_dismissed`, at most 500, with
who, when and a note), with a line in Settings > History. "Mark again" undoes it.

## Demo

- One ONTAP cluster (the first OpenShift one) upgraded 9.15.1P2 → 9.18.1 two nights ago at 01:30:
  its aggregates' used space steps up 20% (the known show-space change), LUN IOPS unchanged.
  Marked; its pool's full date is fitted from the upgrade on.
- One PowerMax array upgraded PowerMaxOS 6079.125.0 → its version now, last night at 00:30: its
  storage groups' write response time steps up 50%, IOPS and MB/s unchanged. Marked.

Both at night: in the demo's routine day the morning rise moves the workload, and a step then
would be (rightly) `real`. Test: `TestDemoDefChanges`; table tests in `internal/defchange`
(noise, spike, ramp, early step, and a real workload change that must not be marked).
sansim needs nothing new: a source that reports a new version is picked up as above.

## Assumptions to check on site

- Harvest's `node_labels` carries `version` per node (the Advisories page assumes it too).
- The 2-hour window, 15% step and 25% workload tolerance are first guesses (`api.defchange.*`).
- An upgrade inside a busy morning can move the workload: the step is then `real`, not marked.
  A known-changes row still marks it `expected`.
- The step is measured on the system's total (sum or average), not per object: a definition
  change that hits only some volumes may be too small to see. Add a known-changes row for it.
- The baselines that live in the collector (normals, 4-week medians, runway, surge) see a marker
  within 10 minutes plus their own cycle (hourly).
