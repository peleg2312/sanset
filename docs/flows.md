# SAN flows and on-demand device latency

## What SAN Analytics is
Cisco MDS SAN Analytics (SAN Insights) inspects SCSI/NVMe frames on the switch
port ASIC and keeps per-flow counters: initiator to target (IT) and initiator to
target to LUN (ITL). It needs a 32G/64G line card (or 9148T/9396T/9132T/9124V…),
the analytics feature enabled, and `analytics type fc-scsi` on the ports. Not every
switch has it, so SANset checks each switch and the page says "not available on
this switch" for the others.

## How SANset reads it (read-only)
NX-API `cli_show_ascii`, pull queries only:

| When | Query |
|---|---|
| inventory (hourly) | `show analytics query 'select port from fc-scsi.logical_port'` (which ports have analytics) |
| every MDS cycle | `select port,vsan,initiator_id,target_id,<counters> from fc-scsi.scsi_initiator_it_flow` and the same from `scsi_target_it_flow` |
| on demand (UI) | `... from fc-scsi.scsi_<side>_itl_flow where port=… and vsan=… and initiator_id=…` |

Never sent: `clear` (zeroes the switch counters for everyone, including NDFC SAN
Insights) and `differential` (moves the baseline NDFC uses). `SafeShow` in config
rejects both. Pull queries are cheap on the switch; one call per side per cycle.

Counters used (running totals, microseconds): `total_read_io_time`,
`total_write_io_time` (ECT), `total_read_io_initiation_time`,
`total_write_io_initiation_time` (DAL), I/O counts from
`total_time_metric_based_{read,write}_io_count` (falls back to
`total_{read,write}_io_count` on older NX-OS).

## Metrics
`sanset_mds_flow_{read,write}_ios_total`, `sanset_mds_flow_{read,write}_time_us_total`,
`sanset_mds_flow_{read,write}_dal_us_total` with labels instance, fabric, side,
port, vsan, initiator, target (FCIDs, `0x%06x`). FCIDs are mapped to WWPN, host,
cluster and VM count through the topology's FLOGI table.

## Page logic
- ECT now = rate over 10 minutes. Normal = the same over 7 days, offset 1 hour.
- Off normal: ECT >= 5 ms and >= 2x normal (or no normal yet).
- Verdict: **array** when DAL (time to first data) is at least 60% of ECT, the
  array answers slowly; **fabric** otherwise (time lost between switch and host:
  congestion, slow drain, credits). **unsplit** ("Slow, no DAL") when the switch
  exports no DAL (older NX-OS): the flow is slow but nothing says where, so
  neither side is blamed. It counts in "slow now" and has its own Show filter.
- Expanding a row asks the switch for that initiator's LUNs (ITL) on demand,
  through the collector's per-source queue, coalesced and cached 30 s.

## On-demand single-device latency (PowerMax)
LUN page button "Read this device's latency now" calls
`POST /univmax/restapi/performance/Volume/metrics` for one device, last 60 minutes
(Unisphere's limit for this call). Unisphere only keeps Volume performance for
devices in a storage group with a masking view. It uses the scheduled Unisphere
job's client and session, singleflight, 30 s cache. A standby collector proxies
to the leader.

## Query bounds and NVMe (hunt wave 2)
- Every IT/ITL pull query ends in `limit 20000`. Grammar: `select ... from view [where ..] [sort col] [asc|desc] [limit number]`
  (Cisco Live BRKSAN-2883, https://www.ciscolive.com/c/dam/r/ciscolive/emea/docs/2020/pdf/BRKSAN-2883.pdf). Cisco documents no
  maximum row count for the pull query; 20000 is the default of Cisco's own ShowAnalytics `--limit` (1-20000) and is a guess.
  A reply with that many rows is treated as cut off: Problem `analytics_rows_capped`, source status "partial" with the reason, probe shows it.
- Per-LUN DAL is shown as "–" (null) when the LUN had no I/O.
- NVMe over FC (`analytics type fc-nvme`, NX-OS 8.4(1)+) flows are NOT read. The view names (guess: `fc-nvme.nvme_initiator_itn_flow`,
  `nvme_target_itn_flow`) are not in any doc reachable from here; they need a `show analytics query 'select all from fc-nvme...'`
  capture from a switch that has NVMe flows. Until then NVMe flows are missing from Flows, silently by design of the view list.

## Per-path latency (ITL read)
Every 15 minutes the collector also reads every ITL row of each analytics switch and keeps per-path
(host HBA x array port) latency, I/O size, outstanding I/Os and errors, plus the slowest ITLs.
See docs/path-latency.md (API `/api/paths/latency`, MCP `path_latency`, page Fabric > Path latency).
