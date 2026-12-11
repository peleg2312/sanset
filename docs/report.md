# Daily report

`/report` (API `GET /api/report`, Markdown with `?format=md`, MCP tool `daily_report`). One printable page with
the state of the estate for a day: open with the browser, Print, save as PDF. A4, its own print CSS, fonts are the
bundled ones; it works with no network.

## What it holds

Each section is a line, a few counts and the top 5 rows of each list, with the page that has the rest.

| Section | From | Today | A past day |
|---|---|---|---|
| Headline | Sources page ages (stale marker), the counts below | fresh / stale sources, problem counts | counts only |
| Slow storage and VMs | estate (now: root causes, busy FE directors, slow PowerFlex and NetApp volumes) + worst 15 minutes in 24 h vs the 4-week normal | now and last 24 h | worst of that day |
| Fabric | congestion culprits, optics bad/weak/dropping, switch health fails, ports down | yes | only today |
| SAN health checks | topology check findings, new in the window first, ignored ones left out | open + new in 24 h | first seen that day and still open |
| Replication | SRDF, SnapMirror, snapshot problems | yes | only today |
| Capacity | pools with days left (90-day window); growth over the last 7 daily points | yes | only today |
| Reclaim | storage with no I/O for 30 days, total GB | yes | only today |
| What changed | change history | last 24 h | that day |

While Aria is down, "VMs slow now" keeps the last known count, "as of HH:MM (Aria down)", or says "unknown".
It is never a green 0. "VMs slow in the last 24 h" is the true count; only when normals must be read live
(no stored baselines) it stops at the 500 worst and reads "500+".

A source that never answered is not counted fresh: the headline says "40 sources fresh, 5 not reported yet".
When only the 500 worst VMs could be checked against a normal (no stored VM normals yet), "VMs slow now" reads "500+".

"Problems" in the headline counts the kinds of problem that are open (a headline line that is critical or a
warning and not zero), not the objects. Runway: under 30 days is critical, under 90 a warning.

`date=YYYY-MM-DD` reads a past day (a calendar day in the browser's time zone, sent as `tz=Asia/Jerusalem`; without it the pod's zone, Helm `global.timeZone`), up to 90 days back. Slow storage uses the
metrics as of the end of that day; findings fixed since and fabric, replication, capacity and idle numbers have
no history, so those sections say "only today".

## How it is built

`loadReport` calls the existing loaders in-process (estate, congestion, optics, switch health, fabric,
replication, capacity, idle, freshness, checks, changes) through the same caches the pages fill, three at a
time, so a report right after someone looked at those pages adds almost nothing. The two extra VictoriaMetrics
reads are the 24 h peaks (`max_over_time(avg_over_time(...[15m])[24h:15m])`) for storage groups and VMs, plus
the normal of up to 500 VMs. The whole report is cached 10 minutes per day, snapshot and set of stale sources: a source that stops or comes
back rebuilds it at once. A failing loader leaves
a note in its section; the rest still answers.

## Sending it somewhere

SANset sends nothing. Anything inside the site that wants it (a mail job, Grafana's text panel, the AI brain)
fetches `GET /api/report?format=md` with its own credentials, or calls the MCP tool `daily_report`.

## Estate export (XLSX)

List CSV (every main list, as filtered) is in docs/export.md.

The **Estate export** button on the Report page downloads `sanset-estate-<date>.xlsx`, like an RVTools or
Live Optics export: `GET /api/export/estate.xlsx`. One sheet is also served as CSV:
`GET /api/export/estate/<sheet>.csv` with `<sheet>` one of `vms`, `hosts`, `luns`, `groups`, `pools`, `ports`, `profile`.

| Sheet | One row per | Columns |
| --- | --- | --- |
| VMs | VM | vCenter, cluster, host, home datastore, devices (NAA), arrays or systems, storage groups, fabric path (fabric:switch/port of its host's HBAs), fabrics, write and read latency p95 and average IOPS over 7 days |
| Hosts | ESXi host | cluster, fabric interconnect, HBA WWPNs, fabric logins, VM and LUN counts |
| LUNs | device (all platforms, array-only devices too) | use, platform, array or system, device, size and allocated GB, storage groups or pool, host, datastore and RDM counts, datastore names |
| Storage groups | PowerMax storage group, PowerFlex volume, NetApp volume | pool or aggregate, devices, size and allocated GB, SDCs |
| Pools capacity | pool | the Capacity page's numbers (90 days): used, total, used %, subscribed, growth per day, days until full |
| Switch ports | MDS port | state, mode, speed, VSAN, logins, WWPNs, ESXi hosts |
| Performance profile | PowerMax array, PowerFlex system, NetApp cluster | from 30 days of hourly averages: IOPS average, p95 and peak, MB/s average and p95, read %, average I/O size, peak hour (UTC), days of data. For refresh sizing |
| About | | export time, topology build time, row counts, windows, notes (a metric read that failed) |

How it is built: the workbook is written in Go with the standard library (`internal/xlsx`: `archive/zip` and
XML, inline strings, a bold frozen header row and an autofilter per sheet). Rows stream from the snapshot into
the response; memory holds only the per-VM numbers (three VictoriaMetrics reads, one map) and the hourly
series of the profile (twelve range reads, 720 points per array). At most 2 exports run at once per api pod.
The VM numbers and the profile load in the background from the start while the topology sheets stream, and
the profile is kept per hour (its window ends at the last whole hour; a profile with a platform not read is not
kept): full demo scale 1.9 s, 5.2 s for the first workbook in an hour (Dec 11 2026, docs/testing.md).
Full demo scale (36k VMs, 2,540 hosts, 37k devices): 4.7 s, a 4 MB file. Without a metrics store the
latency, IOPS, pools and profile columns stay empty and About says so.

Assumptions to check on site: the PowerFlex profile sums `sanset_powerflex_volume_*` by `system`; NetApp sums
Harvest's `lun_read_ops`/`lun_write_ops`/`lun_read_data`/`lun_write_data` by `cluster` (the same metrics
the diagnosis reads for I/O mix).

## Week and month

`/report?period=week` or `period=month` (API `GET /api/report?period=week|month`, `format=md` or `format=csv`,
MCP `daily_report` with `period`). A manager summary of the last 7 or 30 days (to the start of this hour), every
number next to the same length of time before it ("was ..."). Printable with the day's print CSS. Sections:

| Section | What | From |
|---|---|---|
| Capacity by owner | used, growth over the period and the period before, runway; owners growing fastest | the storage group allocated-capacity metric at three points (now, one and two periods back), shared out to owners by the Capacity page's owner rules (`api.owners`); runway: the fullest pool on the owner's arrays (PowerFlex: its own pool) from the 90-day forecast |
| Time spent slow | VM-hours slow, VMs slow an hour or more, storage group hours slow; worst arrays (group-hours), storage groups and VMs | one instant read per series and period: `sum_over_time((avg_over_time(m[1h]) >= bool slow_ms)[7d:1h])` for `sanset_vm_write_latency_ms` and the PowerMax storage group write response time |
| Incidents | opened, closed, open now; top causes (the leading signal's kind: busy FE directors, a Grafana alert by name, a stale source...), the period's incidents with how long they lasted | the incident store |
| SAN health checks | findings first seen in the period and still open (ignored, snoozed, in maintenance left out; the first build's findings are the estate as found), problems raised and fixed | topology findings and the `problem` rows of the change history (a grouped row counts its number) |
| Sources availability | average availability, sources under 99%, least available sources with their longest gap | `sanset_source_last_success_timestamp` every 15 minutes over both periods: fresh when within the type's stale limit (`api.stale_after`) |
| What changed | changes by kind, the latest changes made to the SAN (versions, switch config, zoning, masking, LUNs, storage groups, datastores, hosts, UCS, PowerFlex) | the change history |

CSV: the counts first (section, measure, this period, previous, unit), then each table under a line naming it.

Cost: eight VictoriaMetrics reads (four slow-hour instants, one capacity range of three points, one availability
range of 5,760 points per source for a month) plus topology reads. The answer is cached 10 minutes per period, hour
and snapshot, so a warm read is a few ms; on the demo estate (2,400 VMs) a cold week takes about 0.2 s.

Limits: closed incidents are kept 30 days, so a month has no previous-month incident numbers (the section says so).
Slow hours are PowerMax groups and VMs (PowerFlex and NetApp volumes not yet). An hour is slow on its average write
latency over the floor (`api.thresholds.slow_ms`), not against the 4-week normal. Availability samples are 15 minutes
apart: a gap shorter than that may not show.

Nothing is sent anywhere; a mail job someone else runs can fetch `?period=week&format=md`.
