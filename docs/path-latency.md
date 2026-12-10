# Per-path latency (SAN Analytics ITL)

Aria has latency per VM, per HBA and per LUN, not per path. Where Cisco MDS SAN Analytics is on
(`feature analytics`, `analytics type fc-scsi` on the ports), the switch measures every
initiator-target-LUN (ITL) conversation. SANset reads those rows and gives each SAN path
(host HBA pWWN to array port pWWN) its own numbers, and says whether the time is in the array or
on the path. This answers the open question "per-path I/O: which source?" for the switches that
have SAN Analytics. Switches without it keep the current view (no per-path numbers).

## What was already read (docs/flows.md)

| Query | When | Gives |
|---|---|---|
| `select port from fc-scsi.logical_port` | hourly | which ports have analytics (running config as second opinion) |
| `select port,vsan,initiator_id,target_id,<totals> from fc-scsi.scsi_{initiator,target}_it_flow limit 20000` | every cycle | ECT, DAL and I/O counts per IT flow (`sanset_mds_flow_*`) |
| `... from fc-scsi.scsi_<side>_itl_flow where port=… and vsan=… and initiator_id=…` | on demand (Flows page, LUNs of one row) | one initiator's LUNs, live |

## What this adds

One more pull query per switch every `mds.itl.every` (default 15 minutes), as the cycle's one
extra read (never in the cycle that reads the inventory, optics, health, hardware or the config copy):

    show analytics query 'select port,vsan,initiator_id,target_id,lun,<fields> from fc-scsi.scsi_initiator_itl_flow limit 20000'

Fields asked (only these), newest release first; a release that refuses a set gets the next one
for a day, then the richer set is tried again:

| Set | Asked from | Fields beyond the keys |
|---|---|---|
| 0 | NX-OS 9.2(2)+ | set 1 + `total_write_io_host_delay_time`, `total_write_io_array_delay_time`, `total_write_io_sequences_count` |
| 1 | 8.3(2)+ (and unknown release) | set 2 + `total_time_metric_based_{read,write}_io_count`, `active_io_{read,write}_count` |
| 2 | 8.3(1) | minimal + `total_{read,write}_io_bytes`, `{read,write}_io_aborts`, `{read,write}_io_failures` |
| 3 | anything | `total_{read,write}_io_count`, `total_{read,write}_io_time`, `total_{read,write}_io_initiation_time` |

Rules:

- **Never `clear`, never `differential`.** Both reset or move the baseline that NDFC SAN Insights and
  other readers use; `config.SafeShow` refuses both words. Every value is a running total; SANset keeps
  the last totals per ITL in memory and takes the difference itself. A total that went down was reset
  (flow aged out, switch reload): its new value is the difference.
- **Side:** `auto` reads the initiator-side view (host-facing ports); if it has no rows, the target-side
  view (array-facing ports). The side that answered is kept a day. A path seen on two switches is
  counted once, initiator side first.
- **Rows:** `limit 20000` per query (Cisco's own ShowAnalytics caps `--limit` at 20000). A reply with that
  many rows was cut off: the switch is read **port by port** for a day (`where port=fcX/Y limit 20000`,
  4 port queries joined in one NX-API call), as many calls as the cycle deadline allows; the rest continue
  in the next cycles. `mds.itl.max_rows` (100,000) bounds one round; past it the source is "partial" with
  Problem `analytics_itl_capped`.
- **NVMe:** when the running config has `analytics type fc-nvme` or `fc-all` and the release is 8.4(1)+,
  `fc-nvme.nvme_initiator_itn_flow` is read too (key `namespace_id`; shown as LUN `ns<id>`).
- **No analytics, or refused:** the switch is not asked again for a day (Problem `analytics_itl_unread`);
  the hourly `logical_port` check still finds analytics turned on later.
- First round after a start: no difference yet, so the path series start at the second round.

## Series (bounded)

Per path (labels `instance, fabric, proto, side, vsan, initiator, target`; FCIDs), SANset's own running
totals of the differences:

| Series | What |
|---|---|
| `sanset_mds_path_ios_total` | all I/Os |
| `sanset_mds_path_timed_ios_total{op}` | I/Os whose times are in the totals (8.3(2)+) |
| `sanset_mds_path_ect_us_total{op}` | exchange completion time, µs (command to status) |
| `sanset_mds_path_dal_us_total` | data access latency, µs (command to first data or transfer-ready) |
| `sanset_mds_path_bytes_total` | bytes (throughput, I/O size) |
| `sanset_mds_path_errors_total` | aborts + failures |
| `sanset_mds_path_active_ios` | outstanding I/Os now (gauge) |
| `sanset_mds_path_write_{host,array}_delay_us_total`, `_write_seqs_total` | 9.2(2)+: host's time to send write data, array's time to ask for it |

Per ITL only for the **slowest `mds.itl.top_n` (50) per switch** (by ECT, at least 1 IOPS) plus every
ITL of an (initiator, LUN) whose one target path is imbalanced: `sanset_mds_itl_{ios,timed_ios,ect_us,dal_us}_total`
with a `lun` label. A pick is kept an hour (no series churn); never more than 2 x top_n per switch.
`sanset_mds_itl_rows{instance}` is the number of ITL rows of the last round.

Cardinality at full scale (sansim, 3 analytics switches per fabric): about 5,000 paths x ~12 series
= ~60k series, plus at most 600 ITL series. Restart or failover starts SANset's counters at 0 again,
which `rate()` reads as a counter reset.

## Numbers (API)

Over the window (`30m` default, `1h`, `6h`, `24h`), each a ratio of rates:

- **ECT** = rate(ect_us) / rate(timed_ios); read and write apart.
- **In array (DAL)** = rate(dal_us) / rate(timed_ios): time until the array's first answer.
- **On path** = ECT - DAL: data transfer, fabric (credits, slow drain) and the host taking or sending data.
- IOPS, MB/s, I/O size (bytes / I/Os), outstanding I/Os (average), errors a minute.
- **Siblings** = median ECT of the same host's other paths to the same array (both fabrics).
- **Imbalanced**: ECT at least 2 x the siblings' median and at least 2 ms more. The array answers the
  siblings in time, so the slow path is a path problem (cable, optic, switch port, FI uplink, array port),
  whatever the array does.
- Verdict per path: `path` (imbalanced, or slow with DAL under 60% of ECT), `array` (slow with DAL at least
  60% of ECT), `normal`, `idle`. Slow = `thresholds.slow_ms` (as on the Flows page).
- Owner of an object's time (I/O-weighted over its paths): `path` when any path is imbalanced or the time is
  mostly outside the array, `array` when DAL is most of a slow ECT, `none` when not slow.

Without ITL series (an older collector, `mds.itl.enabled: false`) the IT flow totals stand in, latency only
(`Source: "it"`).

## API, MCP, UI

- `GET /api/paths/latency?vm=vc/name | host=vc/name | lun=<naa> [&window=30m|1h|6h|24h] [&offset&limit]`.
  No object: the slow and imbalanced paths of the estate, imbalanced first. Answer: `Paths`, `LUNs` (kept
  ITLs on those paths), `ECTMs`, `DALMs`, `PathMs`, `Owner`, `Imbalanced`, `Wanted` (paths the topology
  knows for the object) and `Covered` (of those, with numbers), `Note`.
- MCP tool `path_latency` (read-only).
- UI: a "Per-path latency" line with the split on the VM page, host page and LUN page (the path table opens by
  itself when a path is imbalanced); Fabric > Traffic > **Path latency** lists the estate's slow and
  imbalanced paths.

### For other features: `PathLatency`

```go
// internal/api/pathlatency.go
func (s *Server) PathLatency(ctx context.Context, t *topology.Snapshot, q PathQuery) (*PathLatencyResult, error)
type PathQuery struct { VC, VM, Host, NAA string; Window time.Duration }
```

`t` may be nil (the live snapshot). Give VC+VM, VC+Host or NAA; nothing = the whole estate.
Use `ECTMs`, `DALMs` and `PathMs` (I/O-weighted switch-side split), `Owner` and `Imbalanced` as path vs
array evidence (the per-VM latency budget does). The path set per window is cached a minute.

## Load (sansim, full scale)

`sansim` answers the periodic ITL query with only the asked fields, `where port=` and `limit` included.
One hour per analytics switch (TestSimPathLatency setup, `New(Full)`, 12 cycles): 56k-58k ITL rows per
switch (more than 20000: port-by-port mode), **40 NX-API calls an hour instead of 30 (+10 ITL calls)**,
~330 MB an hour of uncompressed answer text for the ITL read (~55 MB a round: about 950 bytes a row,
25 field names per row). That is the real cost on a switch with this many ITLs: set `mds.itl.every: 30m`
on the busiest switches, or `mds.itl.enabled: false` where the switch CPU is tight. Collector memory:
~350 bytes per ITL kept between rounds (~20 MB per switch at 58k ITLs).

## Demo

`sanset-demo` and the browser demo answer `sanset_mds_path_*` and `sanset_mds_itl_*` for every SAN Analytics
flow. One path is degraded (`Estate.DegradedFlow`): +9 ms on one fabric A path of a host whose other path
is clean, DAL normal, aborts, I/Os piling up, slow write data from the host. sansim does the same for the
host `DegradedPathHost()` (its second fabric A array port, ~10 ms, DAL 8%).

## Assumptions (not verified on a switch)

- Field names come from Cisco's ShowAnalytics script (github.com/Cisco-SAN/ShowAnalytics, `analytics.py`)
  and Cisco Live BRKSAN-2883 (query grammar, `read_io_aborts`/`_failures`). Not seen on the site's switches.
  The release gates (8.3(1) without `total_time_metric_based_*`; 9.2(2) for the write delay split; 8.4(1)
  for NVMe and `active_io_*`) are that script's checks. A refused field set steps down by itself.
- `where port=X` on the ITL views (key field filter) is in BRKSAN-2883; `limit` is the last clause.
  No documented maximum row count: 20000 is ShowAnalytics' maximum `--limit`.
- NVMe view names `fc-nvme.nvme_{initiator,target}_itn_flow` and `namespace_id` are from the ShowAnalytics
  script; never captured from a switch here.
- The ITL query's switch-side cost (NPU/CPU) at 50k+ rows is not published; Cisco's script offers
  `--evaluate-npuload` for that. Default 15 minutes; check with `sanset probe` timings on site.
- ITL LUN to SANset device: the topology has no host LUN number per device (Unisphere masking views and
  ESXi runtime names are not read), so per-LUN rows show the LUN number, and a device's page shows the
  paths that carry it (all LUNs on those paths). Mapping LUN numbers to devices is left.
- DAL ends at the first data (reads) or first transfer-ready (writes); "on path" therefore also holds the
  data transfer itself, which grows with I/O size. Compare paths of the same host and array (same I/O mix),
  as the imbalance check does, rather than reading one path's "on path" alone.
