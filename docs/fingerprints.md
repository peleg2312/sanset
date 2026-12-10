# Workload fingerprints

Each object gets a fingerprint of how it does I/O. SANset compares the last day with the object's
own normal and says, in plain words, what changed. For example: "writes went from 30% to 85%,
write size 8K -> 64K, now busy 01:00-04:00 (was 22:00-01:00)". It also groups objects that
behave alike. There is no AI model and no tokens, only statistics. The data comes from series SANset
already stores, so there are no extra source calls.

- Code: `internal/fingerprint` (store, math, clustering, plain words). Reads: `internal/api/fingerprint_load.go`.
  Job: `fingerprints` in `internal/collector/fingerprints.go`.
- API: `GET /api/fingerprints?kind=&site=&q=&type=&offset=&limit=` (ranked list, types) and
  `GET /api/fingerprints/{kind}/{system}/{id}` (fingerprint, baseline, contributions, change points,
  looks-alike). MCP tool `workload_changes`. UI: Performance > Workload changes (`/workload`).
- Config: `collector.fingerprints` (docs/config.md).

## Objects and data

| Kind | Object | IOPS | Size / mix | Randomness | Unreducible | Shared resource (share) |
|---|---|---|---|---|---|---|
| `sg` | PowerMax storage group | host reads + writes | MB read / written (split), else host MB/s | `PercentRandomIO` | unreducible / (reducible + unreducible) | array |
| `pflex` | PowerFlex volume | read + write IOPS | read + write bytes/s | none | none | system/pool |
| `ontap` | ONTAP LUN (Harvest `lun_*`) | read + write ops | read + write data | none | none | cluster |
| `vm` | VM (Aria) | read + write IOPS | read + write KB/s | none | none | vCenter |
| `dev` | PowerMax device (docs/per-lun.md) | `io_rate` (total only) | host MB/s (total only) | none | none | array |

- **Randomness.** PowerMax storage groups are the only source with a real counter
  (`PercentRandomIO`). ONTAP, PowerFlex and Aria expose no sequential or random counter, and a
  proxy from I/O size alone would only repeat the size features. So the feature is left out for
  those kinds, as asked.
- **Unreducible share** comes from the data-reduction series already used by docs/ransomware.md
  (SG only).
- **Devices** have totals only, so they get the `I/O size` feature (MB/s / IOPS) and no write share.
- New Unisphere fields kept in `CategoryKeep` StorageGroup: `MBRead`, `MBWritten`,
  `PercentRandomIO`. They are stored only when Unisphere sends them. If they are missing, the SG falls
  back to `host_mbs` (total size) and runs without randomness.

## Store

The math needs 5 weeks of history per object. A VictoriaMetrics read of 5 weeks for 68k objects every hour would break the read
caps, so the collector keeps a compact history of its own:

- **Hourly IOPS**: 840 hours (35 days) of one byte each, log2-quantized at 12 steps per doubling
  (6% steps, far below the noise). 0 = no data.
- **4-hour blocks** (210 blocks = 35 days): write share, read size, write size, total size,
  random share, unreducible share. Fractions use 1/254 steps; sizes use log2 KB at 19 steps per doubling.
- Decoding uses lookup tables. About 1.9 KB per object, so about 130 MB at 68k objects. Saved as gob+gzip
  next to the inventory (`fingerprints.store`) after each run, so a restart or a new leader does not
  re-read 5 weeks.

**Fill (no-gap rule 3).** The fill runs every 15 minutes. Newest data comes first. It reads the hours since the last filled hour. On a
cold start or a new leader it then reads backward at most one more week per run (cursor `/back`) until
the 35 days are full. This way an object shows a fingerprint within 2 runs, instead of waiting for the
oldest week to load first. Each family needs one range read per raw metric:
hourly `avg` steps for IOPS and 4-hour steps for the mix. A read longer than 12 steps is split by system
(array, cluster, vCenter) and into week chunks, so one answer stays at a few million points at most. In steady state this is
2 to 8 short reads per kind per hour, all from VictoriaMetrics. Sources are never called
(docs/source-load.md is unchanged).

## Features (one 24-hour window)

| Feature | Definition | Floor (least sigma) | Material change |
|---|---|---|---|
| IOPS | log10(mean IOPS + 1) | 0.06 | 2x |
| MB/s | log10(mean MB/s + 0.1) | 0.06 | 2x |
| write share | writes / (reads + writes), IOPS-weighted | 0.03 | 12 points |
| read size, write size | log2 KB per I/O (bytes / ops per side) | 0.12 | 1.5x |
| I/O size | log2 KB per I/O, only when no read/write split | 0.12 | 1.5x |
| random I/O | `PercentRandomIO` / 100 | 0.03 | 15 points |
| unreducible data | unreducible / total | 0.02 | 10 points |
| peaks | log2(p95 / p50) of the 24 hourly IOPS | 0.12 | 1.5x |
| daily shape | first daily harmonic of the normalized 24-hour profile: C1 = sum p_h cos(2 pi h/24), S1 = sum p_h sin(2 pi h/24) | 0.04 | vector move 0.2 |

- Mixes (write share, sizes, random) are IOPS-weighted over the blocks of the window.
- **Hour-of-week profile**: 168 bins of median IOPS for each hour of the week, divided by their mean
  (normalized shape). It is shown as the heat strip (now week vs baseline) and feeds the clustering
  (second harmonic C2/S2, weekend ratio). The distance uses the first daily harmonic instead of 168
  bins. 168 noisy bins against 4 weeks of history would make a singular covariance. The harmonic
  carries the "when is it busy" information in 2 numbers, and its phase is the busy hour. Busy hours
  in the explanation ("busy 01:00-04:00") come from the 24-hour profile: the busiest 3-hour stretch, or
  "all day" when no 3 hours hold 1.6x their fair share.

## Baseline (robust, seasonal)

The windows are the trailing 24 hours ("now") and one 24-hour window per day d = 7..34 days back (the
28 days before the recent week, the same 4-5 week span as docs/anomaly.md).

- **Center**: for each weekday group (d mod 7), the median of its 4 windows; then the median of those 7.
  A Monday is compared with Mondays, as in the hour-of-week method of docs/anomaly.md, and a single
  odd week cannot move the center (breakdown 50%).
- **Scale**: 1.4826 x MAD of the leave-one-out residuals, each scaled by sqrt(1 + Var(median of m)/sigma^2)
  (table 1, .5, .4487, .3433, .2868 for m = 1..5). Without this, a residual against a median that
  includes itself looks too small and the MAD is too tight. Then max(that, the feature floor). The
  floor stops a perfectly flat feature from scoring huge on a tiny wobble.
- **Slow drift (EWMA).** The baseline is a rolling 28-day robust window that moves every hour, so a
  slow drift (for example growth of a few % a week) is absorbed as it happens. A separate EWMA was
  considered and left out. An EWMA is not robust: the step we want to detect pulls it within days,
  and one backup week moves it. The robust rolling window is the better choice here. The
  CUSUM (below) catches sustained shifts that a slow-drifting center would hide.

## Multivariate distance (Mahalanobis, Ledoit-Wolf)

- u = (x_now - center) / scale per feature (robust z). Features with no data on either side are dropped.
- Covariance of the scaled baseline residual rows (up to 28 rows, p <= 10 features). 28 rows for 10
  features give a poor sample covariance, so **Ledoit-Wolf shrinkage** is used toward mu I:
  S* = (1 - delta) S + delta mu I, with delta = min(1, b^2/d^2) (normalized Frobenius form: d^2 =
  ||S - mu I||^2, b^2 = mean over rows ||x x' - S||^2 / n). It is always positive definite and well
  conditioned.
- **One reweighting step**: rows with D^2 > chi^2_{p,0.975} (an odd baseline day, such as a holiday) are
  dropped and the covariance is re-estimated (a one-step MCD-like reweighting).
- Cholesky, with a ridge fallback if needed. D^2 = u' S*^-1 u.
- **One threshold for every p**: the Wilson-Hilferty transform turns D^2 with p degrees of freedom
  into an approximately standard normal z = ((D^2/p)^(1/3) - (1 - 2/(9p))) / sqrt(2/(9p)). An object
  with 4 features and one with 10 share the same thresholds.
- **Contributions**: c_j = u_j (S*^-1 u)_j, with sum c_j = D^2. Negative terms (a feature that moved
  against its usual correlation) are clipped to 0 for the shares shown. The explanation lists the
  top features by share, in that feature's own units ("write share 30% -> 85%").

## Change points (CUSUM)

**Choice: two-sided Page CUSUM on robust z-scores**, rather than BOCPD or PELT.

- It is streaming and needs O(1) state per stream. It runs over the hours already in the store, with no
  second pass.
- It has a **fixed false-alarm budget**. The threshold h comes from Siegmund's approximation of the
  in-control average run length, ARL0 ~ (exp(2 k b) - 2 k b - 1) / (2 k^2) with b = h + 1.166,
  solved for ARL0 = 180 days per stream. So each stream raises at most about one false alarm per
  half year, before the other gates. BOCPD gives a posterior, not a guaranteed false-alarm rate.
  Its hazard and prior need tuning per kind, and it costs O(run length) per step unless pruned.
  PELT is offline and its penalty sets the false-alarm rate only indirectly.
- **Streams**: hourly IOPS residuals (center: the median of the same wall-clock hour 1 to 4 weeks back,
  so seasonality is removed) and 4-hour block residuals for each mix feature (blocks 42 x w back, w = 1..4).
- k = 0.75 sigma (tuned for shifts of about 1.5 sigma or more), steps clipped at +-4 (one wild hour cannot alarm alone).
- **Hysteresis**: the alarm enters at S >= h, and S is capped at 1.5 h. It exits when S falls to h/2 or below,
  so a change that eases a little does not flap.
- **Start estimate**: the last step at which S was 0 (the classic CUSUM change-time estimate).
  The segment is trimmed to the last step that pushed S up. Minimum length: 2 hours (hourly) or 1 block.
- Hours with no I/O on both sides are skipped (a quiet object is not a long run of zeros).

## When an object is flagged

All of these must hold:

1. **Volume**: the normal or the now reaches 20 IOPS or 1 MB/s (`min_iops`, `min_mbps`). Smaller
   objects are `tiny` and never flagged. They swing wildly and matter little.
2. **Distance**: z >= 4 (`z_enter`), or the object was already changed and z >= 2.5 (`z_exit`). This is
   hysteresis on the distance.
3. **Material**: at least one feature moved by its material amount (table above). "Statistically
   unusual but 3% more writes" is not shown.
4. **Persistence**: a CUSUM alarm is open or ended in the last 24 hours. A single odd hour does not
   pass, and the minimum duration is enforced by h and the clip (at least about 3 hours of a 4-sigma
   shift).

Status: `learning` (under 14 baseline days), `no_data`, `tiny`, `normal`, `changed`.

## Impact ranking

impact = sqrt(D^2) x sqrt(maxIOPS/1000 + maxMBps/100) x (1 + 4 x share).

- The volume term uses max(now, normal) so that an object that went quiet still ranks.
- **share** = the object's max(now, normal) IOPS divided by the sum over its shared resource (array for SG
  and device, system/pool for PowerFlex, cluster for ONTAP, vCenter for VM). An object that is 25% of its
  array counts double.
- Square roots keep one huge object from hiding everything else.
- The front-end port share was not used, because per-SG port numbers are not stored. See "Not done".

## Workload types (clustering)

- **Descriptor** per object (now window): IOPS, MB/s, write share, sizes, random, peaks, C1/S1, C2/S2,
  weekend ratio.
- **Distance**: Gower-style mean L1 on robustly scaled descriptors (median/MAD across all objects),
  each term clipped at 3. Missing features are skipped. It is robust to outliers and handles kinds
  that lack some features.
- **k-medoids**: PAM (BUILD + SWAP) on a CLARA sample of 600 objects (fixed seed, so the same data gives
  the same groups). Every object is then assigned to its nearest medoid.
- **k** from 3 to 8 by the average silhouette. Among the ks within 0.03 of the best, the largest wins.
  Silhouette alone tends to pick k = 3 (big, coarse groups). The tolerance keeps useful detail when
  the gain is noise.
- **Names** come from rules on the medoid: backup target / source (big writes or reads at night), night batch,
  analytics / reporting (large reads), bulk load, boot or login storm (VDI-like), write-heavy (logs),
  read-mostly (file, web), database / OLTP, steady small I/O, mixed general-purpose. Duplicate names get a
  qualifier (", busy 01-04, 90% writes").
- **"Now acts like X (was Y)"**: the baseline descriptor is assigned to the same medoids. When the type
  changed, the explanation says so ("this SG started acting like a backup job").
- **Looks alike**: the 12 nearest objects of the same type in descriptor distance. They are candidates
  to move together (same pool or array) or to spread apart.

## Plain words

Example: "since Thu 04:00 unreducible data 68% (normal 15%); write share 22% -> 81%; write size 16K -> 128K; now acts like backup target (big writes at night) (was database / OLTP ...)".

- First come the open change points, sorted by |sigma| (up to 3, material ones only), with their start time.
- Then the top distance contributions, as before -> now in each feature's units.
- Then the busy-hours change ("now busy 01:00-04:00, was 22:00-01:00") when the shape moved.
- Then the type change.

## State series

Written once an hour by the leader collector (re-emitted for 75 min, no-gap rule 1):

- `sanset_fingerprint_distance_z{kind,system,id}` and `sanset_fingerprint_impact{kind,system,id}` (only for
  changed objects, to keep series low).
- `sanset_fingerprint_type_objects{kind,type}`.
- Job self-metrics: `sanset_fingerprint_fill_seconds`, `_fill_points`, `_objects`, `_learning`, `_changed`,
  `_run_seconds`, `_store_bytes`.

The API reads the report from the leader (`/fingerprints.json`, cache 5 min) and the detail
(`/fingerprints/object`, cache 10 min), the same way as `/brain.json`.

## Parameters

| Parameter | Default | Config key | Why |
|---|---|---|---|
| Volume floor | 20 IOPS / 1 MB/s | `min_iops`, `min_mbps` | tiny objects swing and do not matter |
| z enter / exit | 4.0 / 2.5 | `z_enter`, `z_exit` | tuned to the FP target below; hysteresis |
| CUSUM ARL0 | 180 days per stream | `arl_days` | fixed false-alarm budget |
| CUSUM k / clip / cap | 0.75 / 4 / 1.5 h | - | about 1.5-sigma shifts; one hour cannot alarm |
| Min segment | 2 hours / 1 block | - | minimum duration |
| Learning | 14 baseline days | - | covariance needs rows |
| Baseline | 28 days, 7-34 days back | - | 4 weeks per weekday, as in docs/anomaly.md |
| Clustering | k 3..8, CLARA 600, silTol 0.03 | - | - |
| Kinds | sg, pflex, ontap, vm, dev | `kinds` | |
| Off | false | `off` | |

## Evaluation (backtest)

`go test ./internal/fingerprint/ -run TestBacktest` (`FP_N`, `FP_PLANT`, `FP_STEP` env vars). Synthetic
estate (`internal/fingerprint/workload.go`): 1,200 objects, 8 archetypes (OLTP, Backup, DSS, VDI, Logs,
File, Steady, Batch), levels over several orders of magnitude, per-object hourly noise, a 6% day-to-day
level drift and weekday/weekend shapes. Objects are spread over the 5 kinds, each with only the features its
platform reports.
There are 5 weeks of history, then one week evaluated every 6 hours. Normal objects have nothing planted.
For each plant kind, 15 objects get a change at a random hour of the evaluated week.

| Measure | Result |
|---|---|
| False positives (normal objects flagged) | **0.050% of objects per day** (4 object-flags in 1,200 x 7 days); target < 0.5% |
| Backup window moved (busy hours 3 h later) | 15/15 detected, median delay 14 h |
| Ransomware-like burst (6x extra 64K writes for 10 h, unreducible +60 points where reported) | 15/15, median delay 5 h |
| New application on the object (daytime large reads, about 1.5x level) | 15/15, median delay 7 h |
| Object goes quiet (IOPS x 0.03) | 15/15, median delay 6 h |
| `-short` run (500 objects, 8 per plant) | FP 0.092% / day, 8/8 each |

Tuning: thresholds were set so the FP rate stays well under the 0.5%/day target with every plant
detected. 4.0/2.5 gives 0.05%/day, 10x under target. The synthetic noise is cleaner than a real estate,
so expect a higher FP rate on site. Raise `z_enter` or `arl_days` there if the list is noisy. The backup move is the slowest to detect
(it needs one nightly cycle at the new hour plus the missing old one).

**Demo estate** (`sanset-demo`, real engine on generated data, 6,735 objects before sampling): 5 changed,
4 of them planted (ransomware on the ransom "signal" SG, backup moved on a backup SG, new app on a
PowerFlex volume, an ONTAP LUN going quiet, a VDI VM with a new app) and 1 false positive (PowerFlex
volume, z 4.28). Engine 7.5 s in total (store build plus run), run 3.5 s.

**Timing**: about 0.5 ms CPU per object for the analysis, on 4 workers. At full scale (36k VMs + about 32k
storage objects, about 68k objects) the run takes about 35 s of CPU once an hour, and the store is about 130 MB.
Clustering (CLARA) is part of the run time above.

## Demo and sansim plants

- `internal/demo/fingerprints.go` plants the 5 cases above on the demo estate. `FingerprintPlanted` lists them.
- sansim: `internal/sim/fingerprints.go` picks one SG per plant (arrays 1..4) and makes its Unisphere
  StorageGroup rows (`HostReads`, `HostWrites`, `MBRead`, `MBWritten`, `PercentRandomIO`) follow the
  plant model. Other SGs get a read/write split and a random share of 40-90%. `sansim` writes
  `<dir>/fingerprint-plants.json`. `sansim backfill -plants <dir>/fingerprint-plants.json` writes 35 days of
  5-minute history for the planted groups into VictoriaMetrics, so a live run has the normal weeks
  before the plant (36 h before the UTC midnight of the start day).

## Assumptions

- The Unisphere StorageGroup fields `MBRead`, `MBWritten` and `PercentRandomIO` are taken from the
  Unisphere performance API metric list. They were not checked against a real 10.x server. If they are missing,
  the SG falls back as described above.
- Harvest `lun_read_data` / `lun_write_data` are in bytes/s.
- Blocks align by absolute days (7 days back), not wall-clock days. On a DST change, the mix blocks are
  one hour off for a week. Hourly IOPS uses wall-clock alignment, so a 02:00 backup stays at 02:00.

## Not done

- Front-end port share in the impact (share is per array, pool, cluster or vCenter instead).
- A separate EWMA (see "Slow drift").
- sansim's normal (non-planted) history is generic, not archetype-shaped.
- No live run against sansim plus VictoriaMetrics in this round. The backtest and the demo engine cover the math.
