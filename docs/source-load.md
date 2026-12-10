# Load on the source systems

SANset only reads from the systems it polls, and it must never be the thing that slows them down.
This page lists every way SANset calls a source, the caps on each, what the vendors document,
and what we measured with `sansim -meter` at full site scale (36,180 VMs, 2,540 ESXi, ~57k PowerMax
devices, 12 MDS, 20 PowerFlex, 4 OpenShift clusters).

## Every path that reaches a source

| Path | Where it runs | How often | Shares the source's budget |
|---|---|---|---|
| Scheduled cycle | active collector only (Lease, one leader) | every 5 min (inventory hourly, OpenShift hourly; UCS: inventory hourly, FI faults and counters every 5 min) | yes |
| Refill after a gap (Aria, Unisphere) | inside the same cycle, only with time left before the deadline, one step per cycle | when the gap checker finds a hole | yes |
| Live reads from the UI (PowerMax device latency, MDS flow LUNs) | api pods forward to the active collector; it calls the source with the cycle's own client | when a person clicks | yes, plus the live-read allowance below |
| Ask / AI / MCP | api pods; reads only SANset's own snapshot and metrics | per question | never calls a source |
| Ask with the team brain (`brain_call`) | api pods call the brain's own MCP servers (which read Unisphere, switches...), never SANset's sources directly | per question, a few calls | its own budget per brain server: 30 calls/min for all of SANset, 2 at once per replica, 429 pause (docs/brain.md) |
| Brain sync from GitLab | active collector only | one branch call every 15 min; one archive per new commit; Sync now at most once a minute | GitLab only |
| Precompute / warm pass | api pods; VictoriaMetrics only | every few minutes | never calls a source |
| `sanset probe` | run by hand | once | its own client, 1 session (one more Unisphere client while it runs) |
| Settings "test" (metrics, sign-in) | api pods | per click | metrics and AD only |

Standby collectors hold no source clients. Three api pods never multiply the calls: they all
go through the one active collector.

## Caps

Per source (Settings > Sources shows them; grey numbers are defaults; each source can override):

| Source | Sessions at once | Calls/s cap | Vendor figure |
|---|---|---|---|
| Unisphere | 1 | 10 | Dell: at most 5 REST clients and 50 GET/s per Unisphere server, shared by every tool |
| Aria / vROps | 2 | 5 | Broadcom sizing: 50 concurrent calls per client, 300 per node; reuse the token |
| MDS NX-API | 1 | 1 | Cisco: no rate published; keep pollers per switch under 3; reuse the nxapi_auth cookie |
| PowerFlex gateway | 1 | 5 | not published; reuse the token |
| VAST VMS | 1 | 4 | not published; reuse the JWT (refresh before a new sign-in); docs/vendor/vast.md |
| OpenShift API | 1 | 5 | client-go default is 5/s, burst 10; a service account lands in APF `workload-low` |
| UCS Central | 1 | 2 | UCS Manager: 32 web sessions per user; always log out |
| kuparashit API | 1 | 1 | ours |
| ONTAP REST (`ontap-rest`) | 1 | 4 | NetApp: the REST API shares the cluster management LIF with System Manager and Harvest; ONTAP answers 429/503 when busy (slow-down applies); `max_records` 1000, `return_timeout` 120 |
| vCenter (direct) | 3 (one login, reused); 2 QueryPerf at once | 5 | VMware: `vpxd.stats.maxQueryMetrics` (default 256, -1 = unlimited) limits database (historical) queries; SANset asks real-time only, in batches of up to 250 entities / 4,000 metric ids, and drops to that limit if vCenter ever refuses a batch for its size; one session, never a login per call; gzip answers |

On top of the per-source caps:

- **Busy answers slow the whole source.** A 429 or 503 pauses every call to that source (the
  `Retry-After` it gives, at least 2 s), then runs it at half rate for 5 minutes. Each further busy
  answer in that time halves it again, down to 1/8. Before, only the call that got the 429 waited;
  the other workers kept going.
- **A 503 that outlasts the retries ends the cycle** (Aria stats batches, Unisphere arrays and
  categories). Before, a Unisphere answering 503 still got every array and category asked and
  retried: about 90 refused calls in one cycle on the full-scale stack, against about 35 on a good
  cycle. Now it is one call and its retries. Nothing is lost: the skipped windows did not move, so
  the next cycle asks for them, and it starts at the Unisphere array where the last one stopped.
  A 429 does not end the cycle: it is about our rate, which the slow-down above lowers.
- **Retries:** 3 per call, exponential backoff with full jitter (0.5 s, 1 s, 2 s ... cap 30 s), or
  the server's `Retry-After` (capped at 60 s). 4xx other than 429 is never retried.
- **Circuit breaker:** after 3 failed cycles the source rests one interval, doubling to 30 min.
- **Live reads:** at most 30 a minute per source (10 at once), whoever asks. A read past that
  waits up to 8 s for its turn, else the UI says "holding back" with a Try again button. Identical
  reads are shared and cached 30 s. After a source fails, live reads to it fail at once for 30 s.
- **Schedules:** fixed offsets after each 5-minute boundary (Aria +30 s, Unisphere +60 s, PowerFlex
  +90 s, OpenShift +120 s, UCS +150 s, kuparashit +180 s), plus a fixed 0-10 s jitter per source
  name; MDS switches 25 s apart. A cycle never overlaps itself and stops at 60% of its interval.
- **MDS config backup:** one `show running-config` call per switch per day, in a slot between 01:00 and
  03:00 UTC spread by switch name, retried at most hourly; skipped when today's copy is on disk
  (docs/config-backup.md).
- **Your VictoriaMetrics and Harvest's database** (Settings > Metrics): each api pod runs at most
  3 queries at once there (9 for 3 pods). VictoriaMetrics runs 2 x cores (max 16) at once and
  queues the rest, so most of its slots stay free for your Grafana. The built-in VictoriaMetrics:
  6 per pod.

## Measured (sansim, full scale, cloud sandbox, Dec 8 2026)

Calls per minute per source instance, averaged over 15-18 minutes after start (so the hourly
inventory is included once). "Peak minute" is the busiest minute, the hourly inventory.

| Source | Before | After | Peak minute | Steady 5-min cycle |
|---|---|---|---|---|
| Unisphere (each of 5) | 15.5 | 15.5 | 192 (hourly inventory) | 35 calls per 5 min |
| Unisphere, advisories and ransomware signal (2026-12) | | +1 call per array per day | | 0: the reduction fields ride on the hourly storage-group list (docs/ransomware.md); model and ucode once a day (docs/advisories.md) |
| Aria (each of 2) | 4.9 | 4.8 | 26 | ~20 calls per 5 min, incl. token acquire and release |
| Aria ESXi hosts (`aria.hosts`, 2026-12-10, computed for 1,270 hosts per Aria, not yet metered) | | +2.7 per Aria | +6 (hourly: HostSystem list, one host's properties and stat keys, 3 latest-properties queries of 500 hosts) | +13 stats queries per 5 min (100 hosts each, HBA and per-LUN keys in the same call) |
| Aria LUN queue depth (`disk:<naa>|maxQueueDepth_average`, 2026-12-10, diagnosis host depth) | | +0 | +0 | 0 calls: asked once an hour inside the host stats queries (16 more keys per host in that cycle). Computed with the full sim estate: 13 queries per Aria with or without the key (the 100-host cap binds, not the 2,000-key cap); `sansim -meter -scale small -fault hostfab`, one cycle: 2 stats queries (VMs, hosts), as before |
| MDS (each of 12) | 0.5 | 0.5 | 5 | 4-5 per 5 min |
| PowerFlex (each of 20) | 1.0 | 1.0 | 12 | 2 per 5 min, 1 sign-in in 18 min |
| PowerFlex 5.x (PR 102, `-pflex-gen2 some`) | | 0.76 (4.6: 0.38, same run) | 4 | 4 per 5 min: volume, pool, pool activity, storage node metrics |
| Unisphere per-device pull (`unisphere.device_metrics`, docs/per-lun.md, 2026-12-09) | | +3.3 per Unisphere (24-30 ranged calls in 9 min each; 63k devices with numbers) | 0 | 3 ranged calls per array per 5 min (1,000 devices each) |
| Unisphere, inside the array (slow-VM diagnosis, 2026-12-10: BEDirector and DiskGroup per array, RDFDirector per array with SRDF/S or Metro) | 15.5 | +3.0 per Unisphere (counted per category over a steady cycle of the collector against sansim at full scale: 50 calls per 5 min with 5 arrays, was 35) | 0 | +2 or +3 per array per 5 min; the new StorageGroup, Array and FEPort fields ride on calls made anyway; a category refused with a 4xx is not asked again on that array for a day |
| OpenShift (each of 4) | 0.8 | 0.8 | 14 | 0 (14 paged lists of 500, hourly) |
| OpenShift, liveness and storage classes (2026-12, round 2 hunt) | | +0.2 | +1 (storage classes) | 1 per 5 min (`persistentvolumes?limit=1`: reachability, token, rights, PV count); a changed count re-reads the inventory at most every 15 min |
| UCS Central | 0.3 | 0.3 | 5 | 0 (5 calls hourly, log in and out) |
| UCS Central, FI data (2026-12, docs/ucs.md) | | 1.6 (10-min run incl. hourly read) | 11 | 3-5 per 5 min: log in, `faultInst` (filtered to FI FC ports), `fcStats` + `fcErrStats` only when the source answered them at the hourly read, log out. Hourly: 12 calls (adds `extpolClient` for domain registration state, `fabricFcSanPc`, `dcxVc` filtered to FC, the two stats classes); `aaaRefresh` only when a session nears its 600 s refresh period |
| kuparashit | 0.3 | 0.3 | 3 | 3 downloads per interval |
| ONTAP REST direct (each of 18, `sansim -ontap-rest all`, 2026-12-10) | | 2.9 measured (3.1 computed with the hourly read and count checks) | 37 (first cycle after a start: 10 counter schemas, read once) / ~27 at the hourly inventory | 13 per 5 min: 10 counter-table row reads (LUN and delay-center tables 2 pages of 1,000 rows for ~1,340 LUNs and ~1,500 workload rows), 1 EMS; 4 counts every 15 min; 14 inventory calls hourly. Harvest's own RestPerf + Rest for one cluster asks about the same tables plus its other templates |
| vCenter direct (each of 14, `TestFullScale` with the meter, 2026-12-10; 2,500-2,700 VMs and 176-192 hosts each) | | 2.6–2.8 (13–14 calls per 5 min; was 9–33, 45–167 calls) | first cycle 34–36 calls (1 login, full paged inventory; was 69–193) | 2 `WaitForUpdatesEx` + 11–12 `QueryPerf` (VMs and hosts together, 250 a call); 2.7–3.3 MB of gzip answers and ~3 MB of requests per 5 min (answers were 14–17 MB); first cycle 11–14 MB on the wire (was 295–358 MB); all 14 at once in 8 s (was 34 s), first read 57–81 s (was 91–114 s), deadline 180 s; 0 logins after the first; the 14 start 5 s apart (45 s, 50 s ... 110 s) |
| ONTAP REST direct, inside the node (2026-12-10, deeper NetApp diagnosis) | | +0.4 (3.3; 3.5 computed with the hourly read and count checks) | +2 counter schemas on the first cycle (39) | +2 per 5 min: the `wafl` and `disk:constituent` row reads (one page each: a row per node, a row per disk or partition, under 1,000). The CPU domains, `average_processor_busy_percent` and the FC link error counters ride on the `system:node` and `fcp` reads already made (more `counters.name`, no call); SnapMirror transfer state is in the hourly relationships read. On 9.7-9.10 the two tables are not there: one 404 per table every 6 h |

A normal day was already light; the changes are for bad moments:

| Bad moment | Before | After |
|---|---|---|
| Every source allows only 2 calls/s and answers 429 above it (`sansim -fault throttle`), 15 min | Unisphere 609 rejected calls, Aria 82, PowerFlex 100, OpenShift 24 | Unisphere 42, Aria 8, PowerFlex 40, OpenShift 8 |
| 20 people each read live latency of 10 PowerMax devices on one Unisphere within a minute | 120 calls/min to that Unisphere | ~34 calls/min (79 answered at once or after a short wait, 121 asked to try again) |
| Many people on pages that query your VictoriaMetrics | no cap per pod | at most 3 queries at once per pod |

How to repeat it: docs/simulation.md ("Counting calls per source"). Start sansim with `-meter`,
reset the counts after the collector starts, read `/load` after 15 minutes.

## Not done, on purpose

- OpenShift: an hourly paged LIST (limit 500) instead of a watch. 12,400 PVs is ~25 pages an hour
  per cluster; a watch would hold a connection open all the time for little gain.
- Aria: a token per cycle (acquire and release), not one kept for 6 hours. 12 sign-ins an hour per
  Aria is far below the case Broadcom warns about (hundreds a minute), and nothing is left behind.

## To check on site

- `sanset probe` per source, then compare Settings > Sources "Used /min" with this page.
- Ask the Unisphere admins how many other REST clients use each server (Dell's limit of 5 is
  shared): SANset uses 1, plus 1 while `sanset probe` runs.
- `sanset_source_busy_total` should stay at 0. If it grows, lower that source's calls/s in Settings.

Metrics: `sanset_source_requests_total{source,instance}` (every call, incl. retries, sign-ins and
live reads), `sanset_source_busy_total{source,instance}` (429/503 answers),
`sanset_ondemand_refused_total{instance}`.
