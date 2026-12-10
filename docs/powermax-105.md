# PowerMax 10.5: lighter reads and FPIN notices

On Unisphere for PowerMax 10.5 (PowerMaxOS 10.5), SANset reads each array's performance numbers in two
calls instead of one call per category and one per 1,000 devices, and reads the FPIN notices the array
received from the fabric. Older Unisphere releases are read as before. Nothing changes on any array:
both reads are GETs with the monitor account.

## What Dell shipped (checked 2026-12-10)

| Fact | Source |
|---|---|
| PowerMaxOS 10.5 is out (announced 2026-11-23). Bulk REST APIs give "up to 14x faster" access to performance metrics "through a single filter-driven request". | [Blocks and Files, 2026-11-23](https://www.blocksandfiles.com/block/2026/11/23/dell-accelerates-secures-powermax-and-enables-conversational-management/5311618) |
| Dell's comparison: one bulk call over 10 instances on 10.5 replaced 14 standard calls on 10.4. FPIN events "now appear in the REST API beside storage performance data". Native OpenTelemetry export. | [StorageReview](https://www.storagereview.com/news/dell-powermaxos-10-5-powerpath-cyber-detect-opentelemetry-nvme-tcp) |
| Dell's developer portal lists REST API versions up to 10.5.0. The enhanced API base is `/univmax/rest/v1/`. The portal text does not name a bulk performance path. | [developer.dell.com PowerMax API](https://developer.dell.com/apis/4458) |
| PowerMax has received FPINs since PowerMaxOS / Unisphere / Solutions Enabler 10.1: Congestion, Peer Congestion, Link Integrity and Delivery Disruption. Congestion Signals (CSP) are not supported. They show in Unisphere Alerts, SAN Health > FPIN (attached and detecting WWNs) and in `symsan -sid <id> list -fpin`. On 10.1 the REST API did not have them yet ("will be added in a future release"). | [Dell InfoHub: Fabric Notifications with Dell PowerMax](https://www.dell.com/en-us/infohub/articles/fabric-notifications-with-dell-powermax) |
| What each FPIN carries: Link Integrity (reason such as loss of signal or invalid CRC, and the threshold crossed); Congestion (warning or alarm); Peer Congestion (credit stall or oversubscription, and the devices affected); Delivery Disruption (reason code and the header of the dropped frame). Cisco MDS sends them from NX-OS 9.3.1, but fabric notifications are off by default. PowerMax was tested with NX-OS 9.3(2a). | [Dell KB 000224090](https://www.dell.com/support/kbdoc/en-us/000224090/fpin-fabric-performance-impact-notification-messages-what-are-they-and-what-do-they-mean) |
| Unisphere 10.x device metrics: `POST /univmax/restapi/performance/Volume/metrics`, at most 60 minutes per call. SANset's per-device pull already uses it (docs/per-lun.md). | [Dell KB 000214283](https://www.dell.com/support/kbdoc/en-us/000214283/how-to-get-device-level-metrics) |
| A third party cites the PyU4V 10.5.0.0 changelog: new 5-second `GET /v1/systems/{id}/realtime-categories/{category}` reads and OpenTelemetry endpoint settings. SANset uses neither; this is noted only because it is the only public trace of 10.5 REST paths found. The PyU4V changelog itself could not be read. | [OneUptime issue 11326](https://github.com/OneUptime/oneuptime/issues/11326) |

Not found anywhere public: the bulk call's path, parameters, answer shape and limits, and the FPIN
path and field names. Those are assumptions below, and the collector tests for them on every server.

## Bulk performance read

**Assumed call** (one per array per 5 minutes, all categories that need the same window):

```
GET /univmax/rest/v1/systems/{id}/performance-categories?categories=StorageGroup,FEPort,SRP,FEDirector,Array,...
    &filter=time_range eq 1&metric_type=All
-> {"system": "...", "categories": [{"id": "StorageGroup", "metric_instances": [...]}, ...]}
```

Devices go in a second call with `categories=Volume` (newest interval, or the last hour). Each item
carries the same `metric_instances` as the per-category answer, so the series names, labels, values
and source timestamps are the ones the old path writes (no-gap rule 2). The answer is decoded as it
arrives, keeping only the fields SANset stores.

**When it is used:** the server's version is 10.5 or later (`/univmax/restapi/version`, hourly), the
config does not turn it off (`unisphere.bulk_perf`), and the server has not refused it in the last hour.
Per array and cycle, only categories whose window is at most one hour and that are not marked slow go
in it; with one category left, there is no bulk call.

**Fallback, per call:**

| Answer | What happens |
|---|---|
| 404, 405, 501, a redirect, 400, or a 200 with no category holding `metric_instances` (10.1-10.4 may answer the bare path with a list of category names) | Bulk off on this server for an hour; every category read the old way in the same cycle. Sources page: `bulk_perf_missing`. |
| A category missing from the answer, or with its own `error` or bad `status` | That category alone is read the old way. |
| 503 | The cycle's busy rules (skip the rest, resume there next cycle). |
| Time out | The old reads for this array this cycle. |
| Refill over one hour, slow keys | Always the old reads (they keep their own time-out handling). |

**Load** (docs/source-load.md, full sim, 5 arrays on one Unisphere): 118 calls per 5 minutes per
category and ranged device call, 15 with the bulk read (2 bulk calls and 1 FPIN list per array):
23.6 calls a minute down to 3.0. Answers carry the same rows; there are only fewer requests.

## FPIN notices

**Assumed call** (one per array per 5 minutes, only on 10.5+):
`GET /univmax/rest/v1/systems/{id}/fabric-notifications?filter=time_range eq N`, then
`.../fpin-events` if the first is not there. The path that answers is remembered; when neither does,
FPIN is off on that server for an hour (`fpin_not_here`, not an error). A refused filter (400) is
read without it and filtered by time here. Lists are paged like other enhanced lists.

Fields are read leniently (any case): time (`timestamp`, `time`, `event_time`...: epoch ms or s, or
RFC 3339), type (`type`, `event_type`, `notification_type`...: Congestion, Peer Congestion, Link
Integrity, Delivery Disruption, FPIN-CN/LI/PN/DN), attached port WWN (`attached_port_name`,
`initiator`...: the port the notice is about), detecting port WWN, array port (`director` + `port`, or
`port_id`), severity, reason, count. An item without a time or a type is skipped.

**Stored:** `sanset_powermax_fpin_events{array, instance, type, wwn, detecting_wwn, port}`, one sample
per notice time with the count (source time, no-gap rule 2). The window starts at the newest notice
stored, also after a restart (seeded like the other windows), so a notice is never written twice.
`sanset_powermax_fpin_read{array, instance}` is 1 on arrays whose Unisphere offers the list.
`sanset_powermax_bulk_perf{array, instance}` is 1 when the array was read with the bulk call.

**Where it shows:**

- Host page, HBA table: the port cell says `FPIN ×N` (red at 10 or more congestion notices in 24 h),
  the tooltip lists each type, count, newest time and array port.
- Events page: "FPIN notices from the arrays" (with or without syslog), host and switch port per WWN.
- VM diagnosis: each host-side switch port gets a check "FPIN notices about the host HBA (from the
  array, 24 h)": warn from 1, bad from 10 congestion notices. The slow-drain cause
  (`fab-slow-drain-host`) adds the array's confirmation to its explanation.
- API `GET /api/fpin?since=24h&vc=&host=&wwn=&array=&type=`; `/api/events` carries it as `ArrayFPIN`.
- MCP `fpin_notices`, and `events` (field `ArrayFPIN`).
- `sanset probe`: per array, which performance path is used and how many FPIN notices are in 24 h.

FPIN in syslog (MDS `%FPM-...FPIN` lines, docs/events.md) is a separate source and stays as it is.

## sansim

`-unisphere-version some` (servers 2 and 4) or `10.5` (all): those servers answer V10.5, serve the
bulk call (built from their own per-category and per-device answers, so both paths carry the same
numbers) and list FPIN notices: a congestion notice about one host's fabric-A HBA every 5 minutes
(3 at a time) and a link-integrity notice about its fabric-B HBA once an hour, per array. The bare
`performance-categories` path answers a list of category names, as older releases might.

Demo (browser and `sanset-demo`): the slow-drain VM's host (`fab-slow-drain-host`) has congestion
notices since the incident; the healthy VM's host had one link-integrity notice 6 hours ago.

## Tests

- Parsers from written fixtures (`internal/sources/unisphere/testdata/u105`): full answer, partial
  answer with an errored category, the category-name list, a bare list, devices, FPIN in several
  spellings (`TestParseBulk`, `TestBulkDeviceRows`, `TestParseFPIN`, `TestFPINType`).
- `TestBulkEqualsOldPath`: two collectors against the same sim estate, 10.1 and 10.5: same series,
  same source times, same values; fewer calls.
- `TestBulkFallback`: 404, 400, the name list (bulk off, per category the same cycle) and a partial
  answer (the missing category read on its own). `TestNo105Calls`: a 10.1 server is never asked.
- `TestDemoFPIN` (API, demo estate): rows with host and switch port, the host filter, `/api/events`
  without syslog, and the slow-drain diagnosis with the FPIN check and evidence.

## Assumptions (check with `sanset probe` on a 10.5 Unisphere)

1. The bulk path is `performance-categories` with a `categories` list, the same `filter` and
   `metric_type`, answering a list of category items with `metric_instances`. If Dell's call differs
   (another path, a POST, other names), the collector sees 404/400/no items and reads per category as
   before: no data is lost, only the saving.
2. Devices are a `Volume` category in the bulk call, with the per-device field names, at most one hour.
3. The FPIN list is under `fabric-notifications` or `fpin-events`, with time, type and WWN fields in one
   of the spellings above.
4. The bulk answer is not paged (a paged answer would show only its first page's categories; the
   missing ones are read the old way).
5. The FPIN warn/bad levels (1 and 10 congestion notices in 24 h) are a first guess; tune after a
   week of real notices.
6. MDS fabric notifications must be on for the switches to send FPINs at all (off by default on NX-OS,
   Dell KB 000224090). SANset does not change that; the network team does.
