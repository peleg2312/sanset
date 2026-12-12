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
| vCenter (direct) | 3 (one login, reused); 1 QueryPerf at a time | 5 | VMware: `vpxd.stats.maxQueryMetrics` (default 256, -1 = unlimited) limits database (historical) queries; SANset asks real-time only, in batches of up to 250 entities / 4,000 metric ids, one at a time (halved for the process after a call slower than 10 s or one that fails; a failed batch is split and re-asked, at most 8 a cycle); full inventory re-read weekly, and drops to that limit if vCenter ever refuses a batch for its size; one session, never a login per call; gzip answers |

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
- **MDS port-monitor audit:** no call; it reads the config backup's copy (docs/port-monitor.md).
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
| MDS SAN Analytics ITL read (`mds.itl`, 2026-12-10, sansim full scale, each of the 6 analytics switches, 56k-58k ITLs) | 0.5 | 0.67 (+10 calls an hour) | +0 (never in the inventory cycle) | 1 ITL call every 15 min (whole switch), or port by port (4 ports a call) past 20000 rows; ~55 MB of answer text a round; docs/path-latency.md |
| PowerFlex (each of 20) | 1.0 | 1.0 | 12 | 2 per 5 min, 1 sign-in in 18 min |
| PowerFlex 5.x (PR 102, `-pflex-gen2 some`) | | 0.76 (4.6: 0.38, same run) | 4 | 4 per 5 min: volume, pool, pool activity, storage node metrics |
| Unisphere per-device pull (`unisphere.device_metrics`, docs/per-lun.md, 2026-12-09) | | +3.3 per Unisphere (24-30 ranged calls in 9 min each; 63k devices with numbers) | 0 | 3 ranged calls per array per 5 min (1,000 devices each) |
| Unisphere, inside the array (slow-VM diagnosis, 2026-12-10: BEDirector and DiskGroup per array, RDFDirector per array with SRDF/S or Metro) | 15.5 | +3.0 per Unisphere (counted per category over a steady cycle of the collector against sansim at full scale: 50 calls per 5 min with 5 arrays, was 35) | 0 | +2 or +3 per array per 5 min; the new StorageGroup, Array and FEPort fields ride on calls made anyway; a category refused with a 4xx is not asked again on that array for a day |
| Unisphere 10.5 bulk read and FPIN (2026-12-10, docs/powermax-105.md; only servers that report 10.5 and answer the bulk path) | 23.6 (per category, with per-device pull) | 3.0 per Unisphere (one steady cycle of the collector against sansim's Unisphere 1 at full scale, 5 arrays, `-unisphere-version 10.5`, calls counted per path as `sansim -meter` does: 118 calls per 5 min per category and ranged, 15 with bulk: 2 bulk calls per array, categories and devices, plus 1 FPIN list) | 0 | per array per 5 min: 1 bulk call for every category (was 6-9), 1 bulk call for every device (was one ranged call per 1,000 devices, 13-14 on the sim's arrays), 1 FPIN list. A refill longer than one hour, a slow key and a failed bulk call keep the old reads. Bytes per answer grow with the categories carried: the same rows, fewer requests. `go test ./internal/sources/unisphere -run TestMeter105` with `SANSET_METER105=1` |
| Unisphere with PowerMax 10.5 telemetry (2026-12-11, docs/powermax-telemetry.md; `unisphere.perf_source: telemetry` or `auto`, arrays that stream) | 3.0 (bulk) or 23.6 (per category) | 2.2 per Unisphere (steady cycle at full scale, 5 arrays, per-device pull on: 11 calls per 5 min, 15 with bulk, 118 per category; `SANSET_METERTEL=1 go test ./internal/sources/unisphere -run TestMeterTelemetry -v`) | 0 | per array per 5 min: no category call; 1 FPIN list and the device read stay on REST. A stream silent for 2 intervals, a refill, or a stream that does not reach the last stored interval: that cycle polls as before. The stream costs Unisphere nothing |
| Unisphere alert list (2026-12-12, docs/powermax-alerts.md) | | +0.2 per Unisphere | +1 (hourly count of open alerts) | 1 per 5 min: `GET /univmax/restapi/{ver}/system/alert?created_date_milliseconds=>{last}` (ids only), plus `GET .../system/alert/{id}` only for new ids, at most 20 per cycle; first cycle and hourly: `?acknowledged=false` (ids only, count). 404 = off for an hour, shown "not read" |
| OpenShift (each of 4) | 0.8 | 0.8 | 14 | 0 (14 paged lists of 500, hourly) |
| OpenShift, liveness and storage classes (2026-12, round 2 hunt) | | +0.2 | +1 (storage classes) | 1 per 5 min (`persistentvolumes?limit=1`: reachability, token, rights, PV count); a changed count re-reads the inventory at most every 15 min |
| UCS Central | 0.3 | 0.3 | 5 | 0 (5 calls hourly, log in and out) |
| UCS Central, FI data (2026-12, docs/ucs.md) | | 1.6 (10-min run incl. hourly read) | 11 | 3-5 per 5 min: log in, `faultInst` (filtered to FI FC ports), `fcStats` + `fcErrStats` only when the source answered them at the hourly read, log out. Hourly: 12 calls (adds `extpolClient` for domain registration state, `fabricFcSanPc`, `dcxVc` filtered to FC, the two stats classes); `aaaRefresh` only when a session nears its 600 s refresh period |
| UCS server ports, IOMs and VIC (`ucs.server_ports`, 2026-12-12, docs/ucs.md; sansim full scale, its Central answers every class with counters, i.e. the UCS Manager case for all 16 domains at once; collector with the ucsc and 18 ONTAP sources only, meter reset 20 s after start, 14.7 min incl. the hourly read) | 1.12 (computed: 12 hourly + 11 x 5 per hour) | 1.75 (computed from the measured cycles: 17 in the hourly cycle + 11 x 8 an hour); measured 33 calls in 14.7 min = 2.24/min (1 hourly + 2 steady cycles; 9 hand-made calls to size the answers taken out) | 17 (hourly cycle: +`etherSwitchIntFIo`, `etherServerIntFIo` and the 3 counter classes) | 8 per 5 min, measured (was 5): log in, `fcStats`, `fcErrStats`, `faultInst`, `etherErrStats`, `etherTxStats`, `adaptorVnicStats`, log out; 1 session. Bytes per steady cycle 4.38 MB measured (sizes per class at full scale: `etherErrStats` 1.88 MB for ~10,200 FI server, IOM fabric and host ports, `etherTxStats` 0.94 MB, `adaptorVnicStats` 1.50 MB for 5,080 vHBAs; hourly `etherSwitchIntFIo` 0.64 MB, `etherServerIntFIo` 0.95 MB). A per-domain UCS Manager answers its own domain only: about 1/16 of that, ~270 KB per 5 min. UCS Central 2.0+ without statistics (computed, `TestServerPortsBudget`): +7 calls an hour (2 state classes, `etherErrStats` at its 5 data managers; the other two counter classes are not asked), +0 per 5 min, so 0.3 -> ~0.4/min. Budget unchanged (1 session, 1 call/s, cycle well under its deadline); `ucs: {server_ports: false}` turns it off |
| Harvest RestPerf per-disk Disk (`harvest.perfObjects.Disk: sanset_disk.yaml`, `harvest.diskPerDisk`, 2026-12-12) | 3.07 per cluster (ONTAP REST direct, as above) | +0: the same `disk:constituent` rows table read by the direct reader stands in for Harvest's data poll (`sansim -scale full -ontap-rest all -meter`, same run as the UCS row: 1,299 calls on 18 clusters in 14.7 min, 57 of them `GET .../counter/tables/disk:constituent/rows`, 1 per cluster per 5 min, the same as before the change). Harvest's stock Disk template, already on in the chart, makes that rows call too; `export_data: true` exports what it reads, it asks nothing more | -3 or so an hour per cluster (computed): the stock Disk plugin's hourly shelf, sensor and power calls are left out of the trimmed template | per cluster: 1 rows call per 5 min per 1,000 disk partitions, 1 instance call an hour, 1 schema call a day (unchanged). Bytes: 6 counters a row (busy, user read/write latency and their 3 bases) instead of the stock 19 plus bases, about 70% less per rows answer (computed; the sim's table has 2 counters, 12 KB for 24 partitions). New series: 3 per disk partition (`disk_busy`, `disk_user_read_latency`, `disk_user_write_latency`): ~72 per sim cluster, ~900 for a cluster with 300 partitions. Schedule 5 min, instance 1 h, jitter 1 m from the chart's RestPerf collector; ZapiPerf (9.8-9.11) keeps the stock template; off: `harvest.diskPerDisk: false` |
| kuparashit | 0.3 | 0.3 | 3 | 3 downloads per interval |
| ONTAP REST direct (each of 18, `sansim -ontap-rest all`, 2026-12-10) | | 2.9 measured (3.1 computed with the hourly read and count checks) | 37 (first cycle after a start: 10 counter schemas, read once) / ~27 at the hourly inventory | 13 per 5 min: 10 counter-table row reads (LUN and delay-center tables 2 pages of 1,000 rows for ~1,340 LUNs and ~1,500 workload rows), 1 EMS; 4 counts every 15 min; 14 inventory calls hourly. Harvest's own RestPerf + Rest for one cluster asks about the same tables plus its other templates |
| vCenter direct (each of 14, `TestFullScale` with the meter, 2026-12-12; 2,500-2,700 VMs and 176-192 hosts each) | | 2.8–3.0 (14–15 calls per 5 min, one at a time, with the events read; 13–14 without; 45–167 before 2026-12-10) | first cycle 35–37 calls (1 login, full paged inventory, 1 `QueryEvents`; was 69–193) | 2 `WaitForUpdatesEx` + 11–12 `QueryPerf` (VMs and hosts together, 250 a call, one at a time) + 1 `QueryEvents`; same 587,740 samples per cycle; 2.7–3.3 MB of gzip answers and ~3 MB of requests per 5 min (answers were 14–17 MB); first cycle 11–14 MB on the wire (was 295–358 MB); all 14 at once in 19 s, one call at a time each (was 34 s), first read 57–81 s (was 91–114 s), deadline 180 s; 0 logins after the first; the 14 start 5 s apart (45 s, 50 s ... 110 s) |
| Harvest RestPerf `Namespace` (NVMe namespace numbers, chart `harvest.perfObjects.Namespace: sanset_namespace.yaml`, 2026-12-11, WP8 F44) | 2.87 (14 calls per 5 min without the namespace table) | 3.07 per cluster (15 per 5 min), +0.2; the same table read by the direct reader stands in for Harvest's data poll: `sansim -scale full -ontap-rest all`, collector with the 18 ONTAP and 20 PowerFlex sources only, meter reset after the first cycle, 9.8 min: 540 calls on 18 clusters, 36 of them `GET .../counter/tables/namespace/rows` (exactly 1 per cluster per 5 min) | +1 schema call on the first cycle (Harvest: 1 a day) | Harvest's own poll per cluster: 1 rows call per 5 min per 500 namespaces (`batch_size`), 1 instance call an hour, 1 schema call a day: +13 calls an hour (+0.22/min) per cluster up to 500 namespaces, +3.9/min over all 18, each on its own cluster's management LIF. Bytes: 1,910 B per rows answer for the sim's 4 namespaces a cluster (~470 B a row with 6 counters), 0.13% of the 1.5 MB per 5 min the cluster answers; a cluster with 500 namespaces ~235 KB per 5 min. Trimmed: the chart's template asks only read/write ops, data and latency (the counters `internal/api` reads, plus the labels svm, volume, namespace, path); Harvest's stock one also asks other_ops, avg_other_latency and the remote_* counters, ~+50 B per counter per row (computed: the sim's table has no such counters), so about +60% bytes, the same calls. Within budget on every cluster: no opt-in needed; `harvest.namespacePerf: false` turns it off. Schedule 5 min, instance 1 h, jitter 1 m from the chart's RestPerf collector; ZapiPerf (9.8-9.11) uses the stock template |
| PowerFlex SDC version (2026-12-11, WP8: `softwareVersionInfo`, `installedSoftwareVersionInfo` read from the same Sdc answer) | 1.0 | +0 (same run: 20 systems, 80 calls in 9.8 min = 2 `querySelectedStatistics` per 5 min each; the Sdc list stays one GET in the hourly inventory) | +0 | parse only: the fields were already in the answer; no `fields=`, no call, no byte added |
| Game-day fields (2026-12-11, package D: Aria host `cpu\|usage_average`; vCenter `config.cpuAllocation` and per-disk `storageIOAllocation.limit`; PowerFlex Device `rebalanceReadBwc`/`rebalanceWriteBwc` and the SDS state gauge) | unchanged | +0 calls (computed, not metered): Aria adds one stat key per 100-host batch to a query capped at 2,000 keys (the 100-host cap binds); vCenter adds one property to the `WaitForUpdatesEx` filter (changes only; ~60 B per VM in the daily full read); PowerFlex adds two BWC properties per disk to the Device statistics call (~120 B per disk per 5 min) | +0 | new series only where set: VM limits on the few VMs that have one; per-SDS rebalance only while a rebalance runs; one SDS state per SDS (~400 over 20 systems). Measure with `sansim -meter` before site rollout |
| vCenter direct events and ESXi target number (2026-12-12; `SANSET_BIG=1 go test ./internal/sources/vcenter -run FullScale`, sansim's meter, 14 fake vCenters with 30 VM events an hour each) | 1 `QueryEvents` per vCenter per cycle (history collector only for a window of 1,000+ events, at most 12 calls once) | 2.8–3.0 per vCenter (14–15 calls per 5 min, measured after the merge with 250-entity calls: 2 `WaitForUpdatesEx` + 11–12 `QueryPerf` + 1 `QueryEvents`; 13–14 without events); +0.2 per vCenter, +2.8 across the 14 | first cycle 35–37 calls (+1 `QueryEvents` for the last 24 h, under 1,000 events) | events: a few KB per answer (`disableFullMessage`, four event types, ~3 events per 5 min on a busy DRS vCenter); all 14 steady cycles at once in 13 s, first in 73 s (deadline 180 s). The ESXi target number is read from `multipathInfo` path keys already fetched: +0 calls, +0 properties. `vcenter.events: false` turns the call off per vCenter |
| ONTAP REST direct, inside the node (2026-12-10, deeper NetApp diagnosis) | | +0.4 (3.3; 3.5 computed with the hourly read and count checks) | +2 counter schemas on the first cycle (39) | +2 per 5 min: the `wafl` and `disk:constituent` row reads (one page each: a row per node, a row per disk or partition, under 1,000). The CPU domains, `average_processor_busy_percent` and the FC link error counters ride on the `system:node` and `fcp` reads already made (more `counters.name`, no call); SnapMirror transfer state is in the hourly relationships read. On 9.7-9.10 the two tables are not there: one 404 per table every 6 h |
| ONTAP REST direct, components (2026-12-12, docs/netapp-health.md) | | +0.0 (one more hourly list) | +1 hourly (~28 at the hourly inventory) | `GET /api/storage/disks`, one page per cluster (under 1,000 disks), hourly with the inventory; extra fields on the hourly aggregates, volumes and LUNs lists, no new call. A 404 or refusal turns it off (RAID state "not read") |
| Active IQ Unified Manager, 18 clusters through its gateway (`sansim -netapp-manager aiqum`, 2026-12-10) | | 54 at Unified Manager (3 per cluster, the same calls as a direct read, passed on to each cluster) | 742 on the first cycle (18 inventories and counter schemas, 40 s in the sim) / 270 per 5 min, 342 with the 15-min count checks | one budget (default 1 call at a time) for the whole Unified Manager; a cycle that runs out of time starts at the next cluster next time. ~27 MB per 5 min for 24k LUNs. Clusters read directly or excluded are not asked |
| NetApp Console agent, 18 clusters (`sansim -netapp-manager console`) | | 0.4 | 23 hourly (about page, working environments, one volume list per cluster), none in between | volumes only |
