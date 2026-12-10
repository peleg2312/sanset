# Likely causes: graph walk (second opinion)

When many VMs are slow at once, which shared SAN element is most likely the cause? BubbleUp
(docs/bubbleup.md) counts what the slow VMs share more than all VMs do. The graph walk also asks
whether the element itself is off and whether its metric moves with the slow VMs' latency. They are
two opinions; the page says when they agree.

- API: `GET /api/rootcause/walk?window=1h|3h|6h|12h&end=<RFC 3339>&site=<site>&incident=<id>`
- MCP tool: `rank_causes` (read-only)
- UI: "Likely causes (graph walk)" on Hosts and VMs > Slow now (under "What the slow VMs share")
  and on an incident's page; one evidence item ("Likely causes (graph walk)") in every investigation.
- Code: `internal/analysis/walk.go` (the math, no I/O), `internal/api/rcawalk.go` (graph and reads),
  `internal/api/investigate_walk.go`, `web/src/components/RankCauses.tsx`.
- No model. Inspired by MicroRCA (Wu et al., NOMS 2020) and random walk with restart (eIRWR).

## What is walked

**Scope.** Now: the slow VMs (the same set as Home and the slow list), at most 8,000, the slowest
first. With `incident`: the slow VMs in the incident's blast radius over its span (from an hour before
it started to its end). For a past window (`end`, or a closed incident): every VM whose latency peaked
over `slow_ms` and `slow_ratio` x its 4-week normal in the window (one instant read), then read at the
worst moment of the window (below). With `site`: that site's VMs only.

**Graph.** The slow VMs and every element on their paths, from the incidents' element index
(built once per snapshot), with dependency edges child -> parent:

    VM -> ESXi host -> FI (UCS, same side) -> switch port -> MDS switch -> fabric
          host -> ESXi cluster
    VM -> datastore
    VM -> storage group -> front-end port -> FE director -> array
                        -> array pool (SRP) -> array
    VM -> PowerFlex volume -> PowerFlex pool -> PowerFlex system
    VM -> NetApp volume -> aggregate -> ONTAP cluster

Devices (LUNs) are skipped: the VM goes straight to what each of its devices sits on. vCenters and
OpenShift are not on the I/O path and are left out. At the demo's 700 slow VMs this is about 850
elements and 5,500 edges; at 8,000 slow VMs about 11,400 elements and 73,000 edges.

**Metrics** (one range read per family, all families in parallel, step = window / 36, at least 5 min):

| Element | Series | Normal | Level (absolute) |
| --- | --- | --- | --- |
| VM | write latency (Aria) | stored 4-week median | — |
| storage group | write response time | stored 4-week median | — |
| FE director | % busy | window before the problem | `dir_busy_warn` -> `dir_busy_bad` |
| front-end port | % busy | window | `fe_busy_warn` -> `fe_busy_bad` |
| array | cache write pending % | window | 50 -> 70 |
| array pool (SRP) | SRP response time | window | — |
| switch port | worst of TxWait %, utilization %, CRC errors and credit loss per 15 min, each on a 0-1 severity scale | window | the scale itself |
| PowerFlex volume | write latency | stored | — |
| PowerFlex pool | worst of slowest SDS disk latency, rebuild and rebalance MB/s, degraded GB, on the severity scale | window | the scale itself |
| NetApp volume | Harvest `lun_avg_write_latency` (max of its LUNs) | stored | — |
| host, cluster, datastore, FI, switch, fabric, aggregate, systems | none | — | — |

Severity scale of a composite part with warning level W and bad level B: `0.4 v / W` under W, then
`0.4 + 0.6 (v - W) / (B - W)`, capped at 1. Monotone, so correlations keep their meaning, and parts
in different units compare. Built-in W and B where no setting exists: CRC 10 and 100 per 15 min,
credit loss 1 and 10, SDS disk 5 and 20 ms, rebuild 50 and 200 MB/s, degraded 1 and 100 GB.

## The math

Notation: `x_v` an element's series over the window (n points), `S` the slow VMs.

**1. The worst moment.** Now: the last point. For a past window: the point where the point-by-point
median of the slow VMs' robust-normalized latency (3-point mean) is highest, from the incident's
start on. Everything below is read at that index `f`.

**2. Robust normalization.** `rn(x)_i = clip((x_i - median(x)) / (1.4826 MAD(x)), -4, 4)`. When MAD is
0, the mean absolute deviation x 1.2533 stands in; a series with no spread at all is "flat" (no
correlation can be read from it). Clipping is winsorizing: one spike cannot carry a correlation.

**3. Node anomaly** `a_v` in [0, 1]. `hot` = median of the 3 points ending at `f`. `base` = the stored
normal, else the median of the points before `f - 6` (a gap so the rise is not its own normal).
`spread = max(1.4826 MAD(early points), 0.167 base, min_spread)` (0.167 = (slow_ratio 1.5 - 1) / z 3,
as in docs/anomaly.md: 1.5 x normal is z 3; `min_spread` 0.05 ms, 5 points of busy %, 0.05 on the
severity scale). `z = (hot - base) / spread`, `a_z = 1 - exp(-max(z, 0) / 3)` (z 3 -> 0.63, z 6 ->
0.86), and `a = max(a_z, level(hot))`. Only rises count.

**4. Share.** `s_v` = slow VMs under v in the graph / all VMs on v in the topology (FE ports and the
SRP: the VMs of the groups behind them).

**5. Node weight.** Measured: `w_v = e + (1 - e) a_v (1/2 + s_v/2)`. Without a metric:
`a_v = k s_v` (k = 1/2: an element SANset cannot see gets half credit for its slow VMs) and the same
formula. `e = 0.01`. The anomaly leads; the share scales it between half and full, so a quiet element
with many slow VMs cannot win on numbers alone, and an anomalous element few slow VMs use is damped.
VMs: `w = e + (1 - e) a`.

**6. Symptom series.** A VM's is `rn(its latency)`. An element's is the point-by-point median of the
symptom series of up to 32 slow VMs under it (the most off first).

**7. Edge correlation.** For child u and element a with a metric:
`r = |pearson(symptom_u, rn(x_a))|` over the points both have (at least 6), then the part chance
explains is taken out: `r' = max(0, (r - t) / (1 - t))`, `t = 1.96 / sqrt(n - 1)` (the 5% level for
unrelated series; with 37 points t = 0.33). `c(u, a) = f + (1 - f) r'`, floor `f = 0.05`.
`c = 0.3` when a has no metric, or either series is flat (a port at its limit all day: no evidence
either way, as for an unmeasured element). Absolute, so a metric that falls as latency rises counts.

**8. Look past a quiet element.** The value of parent v to child u is the best evidence at or above
it, discounted 0.8 per level, up to 4 levels:
`reach(u, v) = max over a in {v} and v's ancestors of 0.8^d(v, a) c(u, a) w_a`.
Without this a quiet FE port hides the saturated director behind it (ablation below: -13 points).

**9. Transitions** (MicroRCA-style):

- forward u -> v (each parent): `reach(u, v)`;
- backward v -> u (elements only, never to a VM): `0.2 c(u, v) w_u / K_v`, `K_v` = v's element
  children, so all the way back weighs 0.2 x their mean (a group with 300 children must not pull the
  walk down 300 times harder than one with 3);
- self-loop on an element: `max(0, w_u - max_v reach(u, v))`: an element more off than anything
  above it keeps the walk (where a victim storage group passes it on to the director that slows it).

Each row is divided by its sum: `P(u -> x)`. A row with no weight is dangling: its mass restarts.

**10. Random walk with restart.** Restart vector `r_i = w_i / sum w` over the slow VMs (the most off
VMs start more walks), restart probability `alpha = 0.15`:

    pi(k+1) = alpha r + (1 - alpha) (P^T pi(k) + dangling(k) r),   pi(0) = r

Power iteration until `||pi(k+1) - pi(k)||_1 < 1e-10` (at most 1,000 steps). P is stochastic, so the
error shrinks at least as `(1 - alpha)^k`: under 1e-10 within about 150 steps; the demo converges
in 88 to 97. The answer says `Converged` and `Iter`.

**11. Scores.** `score_v = pi_v / sum of pi over elements` (VMs are not ranked). An element's `Corr` is
the flow-weighted mean of `r'` over its in-edges. FE directors and FE ports of one array that are each
off on their own metric (anomaly 0.5 or more) and have the same parents fold into one finding scored
by their sum (the walk's chance of being at any of them): four saturated directors of one array are
"the front end", not four answers. Storage groups and switch ports never fold (two slow groups are two
problems). Top 5 findings.

**12. Clear or not.** `Clear` when the first finding is off on its own metric (anomaly 0.5 or more), or
has no metric and 80% or more of its VMs are slow with at least 3. Otherwise the verdict says nothing on
the SAN paths is clearly off: look at the VMs and hosts (CPU ready, queues, multipathing) or at what the
walk cannot see.

**13. BubbleUp.** BubbleUp runs on the same slow VMs; its first attribute is mapped to an element.
`agree`: the same (or a value with exactly its VMs), `near`: one is above the other on the path,
`differ`: else.

## Evaluation

### Planted causes (synthetic estates)

`go test ./internal/analysis -run 'WalkPlanted|WalkAblation' -v`. Each estate: 3 arrays x 4 directors x
4 FE ports, 30 storage groups (each zoned to 4 ports on 2 directors, behind its array), 120 devices,
60 hosts in 4 clusters, 2 fabrics x 2 switches, 900 VMs, 37 points. One element fails; symptoms spread
as in a SAN (a group's latency is its VMs' mean, so victim groups are as off and as correlated as a
guilty one; a port slows its host's VMs half as much). Decoys: unrelated elements off at another time,
VMs slow for their own reasons. Hard: only 50-90% of the VMs under the cause slow, the cause's own
signal at 30-100% strength, 5 decoys (one off at the same moment), 6% of VMs slow on their own.
A hit counts when the finding holds the planted element (alone, or folded with at most one sibling).

| Planted | Clean @1 | Clean @3 | Hard @1 | Hard @3 | BubbleUp @1 (clean / hard) |
| --- | --- | --- | --- | --- | --- |
| storage group | 100% | 100% | 91% | 100% | 76% / 61% |
| FE director | 100% | 100% | 96% | 100% | 100% / 100% |
| FE port | 100% | 100% | 95% | 100% | 76% / 75% |
| switch port (slow drain) | 100% | 100% | 100% | 100% | 0% / 0% |
| ESXi host | 100% | 100% | 96% | 100% | 100% / 96% |
| array | 100% | 100% | 100% | 100% | 100% / 100% |
| **all (360 each)** | **100%** | **100%** | **96%** | **100%** | **75% / 72%** |

BubbleUp's 0% on ports is by design: a host's two ports have exactly the VMs of the host, so it names
the host (it cannot tell which of the three is off).

Ablation (hard estates, 180):

| Variant | @1 | @3 |
| --- | --- | --- |
| full method | 96% | 99% |
| no correlation (all edges equal) | 77% | 98% |
| no look-past (parent valued alone) | 83% | 86% |
| no self-loop | 76% | 98% |
| no backward edges | 95% | 99% |
| no share (anomaly alone) | 81% | 97% |
| restart 0.3 instead of 0.15 | 97% | 99% |
| look-past discount 0.6 / 0.95 | 96% / 95% | 99% / 99% |
| unknown edge 0.1 instead of 0.3 | 92% | 98% |

The result is not sensitive to the constants; correlation, look-past, the self-loop and the share each
carry a part. Backward edges matter little here; they keep walks from piling up at roots in real
estates.

### Demo diagnosis cases

`go test ./internal/api -run TestDemoWalkCases -v`: each demo case (docs/diagnosis.md), walked from the
slow VMs on its VM's host (host and fabric cases) or its storage (array, group, PowerFlex cases), as an
incident on it would. Host-side causes (CPU ready, queues, path policy, events in the host's log) count
as a hit when the walk says nothing on the SAN path is clearly off.

| Case | Expected | Walk #1 |
| --- | --- | --- |
| pmax-fe-director (227 slow VMs) | FE director | FE directors FA-1D..FA-4D on 000197900412 |
| pmax-io-limit (202) | storage group | SG_SQL_PRD_RDM |
| fab-slow-drain-host (15) | switch port | mds-a-01 fc3/10 |
| fab-overload (15), fab-crc (14) | switch port | the host's port |
| fab-credit-loss (15) | switch port | the host; the port second (the demo's few losses a day stay under 1 per 15 min): miss @1, hit @3 |
| host-wide (14) | host | the host |
| host-queue, host-cpu, host-psp-not-rr, host-peer-outlier, host-queue-full, path-dead-events | nothing on the SAN | nothing stands out |
| host-guest (1) | nothing on the SAN | SG_WEB_PRD (its day pattern): miss |
| pmax-pool, pmax-write-pending | SRP, array | SRP, array |
| pmax-group, pmax-group-load, pmax-group large I/O, pmax-srdf-sync | storage group | the group |
| pf-rebuild, pf-degraded, pf-rebalance, pf-disk | PowerFlex pool | the pool |
| pf-pool-load, pf-volume, pf-sds-network | PowerFlex volume or pool | the volume |

**hit@1 25 of 27 (93%), hit@3 26 of 27.** On the whole demo estate (709 slow VMs, all cases at once)
the walk puts the Oracle array's front end first, then SG_SQL_PRD_RDM (its host I/O limit): the two
planted estate-wide causes. BubbleUp's first there is UCS domain dc1 (most slow VMs sit in it): the
page says the two differ. On the open demo incident (the busy front end) the walk's first is the four
FE directors of that array (`TestDemoWalkIncident`).

Not in the table: `fab-slow-drain-array` and `fab-between` (array-side switch ports and ISLs are not in
the graph), `pmax-few-devices` (devices are not read), the NetApp and FI cases (aggregates, LIFs and FI
uplinks have no series here).

### Speed

| Slow VMs | Elements | Edges | Reads | Graph | Walk | All |
| --- | --- | --- | --- | --- | --- | --- |
| 709 (demo, full scale) | about 850 | about 5,600 | 16 | — | — | 0.8 s |
| 8,000 (bad day: thresholds lowered on the 36k demo) | 11,414 | 73,228 | 16 | 0.2-0.35 s | 0.6-1.4 s | 1.2-2.4 s |

Measured on 4 shared cores with other builds running (load 5-9), with the demo's in-process fake
VictoriaMetrics. The walk and the correlations run on all cores; with the machine less busy the bad day took 1.2 s (read 0.28, graph 0.21, walk 0.6).
The test holds graph + walk under 2 s at 8,000 slow VMs (`TestDemoWalkBadDay`). Answers are cached a
minute per window, site and incident, and warmed with the other slow-list answers.

## Not covered

- ISLs, FI uplinks, array-side switch ports, NetApp LIFs and nodes: not in the graph or no series for
  them here; BubbleUp and the fabric pages cover them.
- Devices: one hot device inside a normal group (per-device numbers are read for the LUN page only).
- Hosts, datastores, switches, clusters and NetApp aggregates have no metric of their own in the walk:
  they are judged by their slow VMs only (half credit).
- A cause with no slow VM under it (nothing to walk from).

## Assumptions

- Site facts are not needed: every constant above is fixed in code (no config key). The composite
  warning levels without a setting (CRC, credit loss, SDS disk, rebuild, degraded) are conservative
  defaults; the existing thresholds (`dir_busy_*`, `fe_busy_*`, `port_*`, `txwait_*`) are used where
  they exist.
- One SRP per PowerMax array (the walk keys the pool by array; several SRPs take the slowest).
- Harvest `lun_avg_write_latency` is in microseconds, as elsewhere in SANset.
