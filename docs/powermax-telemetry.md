# PowerMax 10.5 telemetry: the array streams, SANset listens

PowerMaxOS 10.5 can send its own performance numbers with OpenTelemetry. SANset can take that
stream instead of asking Unisphere for the numbers every 5 minutes. Unisphere is the busiest
source SANset reads; with the stream, its performance calls for an array drop to none (the
per-device read and the FPIN list stay on REST).

It is a setting per Unisphere server, with an override per array. It is off (`poll`) by default.

| Setting | What happens |
|---|---|
| `poll` (default) | Unisphere REST, as before: per category, or the 10.5 bulk read (docs/powermax-105.md). |
| `telemetry` | The array's stream. When the stream stops for more than 2 of its intervals, Unisphere is read again until it comes back, with no gap. Sources says so. |
| `auto` | The stream where an array sends one; Unisphere for every other array. |

Arrays below PowerMaxOS 10.5 always poll, whatever the setting. Inventory (devices, storage
groups, ports, masking) always comes from Unisphere REST, hourly, as before.

SANset only listens. It never configures the array: the storage team points the array's
OpenTelemetry export at SANset's receiver, with the bearer token.

## What Dell published (checked 2026-12-11)

| Fact | Source |
|---|---|
| PowerMaxOS 10.5 (announced 2026-11-23) has "native OpenTelemetry support" that streams performance data "directly to Prometheus or any OpenTelemetry-compatible collector", no custom polling code. | [StorageReview](https://www.storagereview.com/news/dell-powermaxos-10-5-powerpath-cyber-detect-opentelemetry-nvme-tcp), [Blocks and Files, 2026-11-23](https://www.blocksandfiles.com/block/2026/11/23/dell-accelerates-secures-powermax-and-enables-conversational-management/5311618) |
| The same, in the Spanish trade press: no protocol, metric list or interval given. | [digitalinside.es](https://digitalinside.es/dell-actualiza-powermaxos-con-telemetria-avanzada-soporte-de-powerpath-y-deteccion-de-ransomware/) |
| A third party cites the PyU4V 10.5.0.0 changelog: OpenTelemetry endpoint settings in the 10.5 REST API (so the export is set up on Unisphere/the array, pointing at a collector address: a push). Not read first hand (the page could not be fetched; the changelog itself is not public). | [OneUptime issue 11326](https://github.com/OneUptime/oneuptime/issues/11326) |
| Dell's own earlier OpenTelemetry work for PowerMax (CSM for Observability, Kubernetes) names metrics like `powermax_storage_group_read_latency_milliseconds`, `powermax_storage_group_read_iops_per_second`, `powermax_srp_used_capacity_gigabytes`, per storage group, volume, SRP and array, exported through an OpenTelemetry collector. A hint at Dell's naming, not the array's own export. | [CSM PowerMax metrics](https://dell.github.io/csm-docs/v2/observability/metrics/powermax) |

**Not published anywhere public:** the transport (OTLP over gRPC or HTTP, or a Prometheus
endpoint), the metric names, the resource attributes (array id, director, port, storage group),
the units and the interval. The receiver below is built to be tolerant; check everything with a
real 10.5 array (see "On site").

## How it works

```
PowerMax 10.5 --OTLP/HTTP POST /v1/metrics (bearer token)--> collector :4318 (either pod)
     standby pod --proxy--> leader  (no leader known: 503, the array retries)
leader: decode -> map to REST category/id/field -> hub (per array, 1 hour at most)
Unisphere collector cycle (every 5 min), per array:
     setting + stream state -> stream rows as if Unisphere answered them (readPre)
     -> the same series, labels, source times, windows and re-fetch rules as polling
```

- **Receiver:** OTLP/HTTP, `POST /v1/metrics`, protobuf (`application/x-protobuf`) or JSON
  (`application/json`), gzip accepted. Decoded by hand with the standard library
  (`internal/otlp`, no new dependency). Gauges and sums; histograms and summaries are skipped.
  Answers: 200 (empty `ExportMetricsServiceResponse`), 401 (token), 413 (size), 415 (gRPC or
  another type), 400 (unreadable: not retried by OTLP senders), 503 (standby without a leader:
  retried). Counters: `sanset_telemetry_requests_total{code}`, `sanset_telemetry_points_total{result}`.
- **Only the leader keeps points.** A standby hands the request to the leader through the peer
  Service (as for `/topology.db`). Points are written only by the leader's Unisphere jobs, in
  their cycle: never twice.
- **Mapping** (`internal/sources/unisphere/telemetry.go`), each step lenient:
  - array: resource or point attribute `symmetrix_id`, `array_id`, `array`, `sid`, `serial`,
    `system_id` (any case, any separator, `powermax.`/`dell.` in front), or
    `collector.telemetry.array_attribute`; leading zeros do not matter.
  - category: from the metric name (`powermax.storage_group.*`, `pmax_fe_port_*`,
    `dell_powermax_srp_*` ...) or a `category`/`component` attribute: StorageGroup, FEPort,
    FEDirector, SRP, Array, BEDirector, DiskGroup, RDFDirector, RDFS, RDFA. Volume (device)
    points are dropped: per-device numbers stay with the REST device read.
  - component: `storage_group[.id]`, `sg`; FE port `director` + `port` (or `FA-1D:4`);
    `director`; `srp`; `disk_group`; `rdf_group`; else `id`/`name`.
  - field: the REST field when the name says it (`host_ios` -> HostIOs, `response_time`,
    `percent_busy` ...) and common other spellings (`read_latency`, `iops`, `read_iops`,
    `throughput`, `bandwidth`, `utilization` ...); unit words are dropped first (`_milliseconds`,
    `_per_second`, `_total`).
  - units: seconds and microseconds become ms (response times), bytes become MB (1,048,576),
    a 0..1 ratio with unit `1` becomes percent. Cumulative sums become per-second rates
    (no rate on the first point or after a reset); delta sums are divided by their span.
  - anything not placed is counted and dropped; its names show on Sources (`telemetry_unmapped`)
    and in `GET /status/telemetry` on the collector.
- **Source timestamps** (no-gap rule 2): each point's `time_unix_nano`.
- **The cycle** (`telcycle.go`), per array: the setting (`perf_source_arrays` row, else
  `perf_source`, else poll); PowerMaxOS known below 10.5 (`5978.*`, `10.0`-`10.4`): poll. Then:

| State | Read from | Sources page |
|---|---|---|
| no receiver (collector.telemetry off) | Unisphere | `telemetry_waiting` (with `telemetry`) |
| nothing ever received from the array | Unisphere | `telemetry_waiting` (with `telemetry`); plain poll with `auto` |
| last push more than 2 stream intervals ago (the interval is learned from the samples; 5 min until known) | Unisphere, from the last stored interval (rule 3: no gap) | `telemetry_fallback` |
| the gap checker asked for a refill | Unisphere (it keeps history; the stream does not) | |
| the stream does not reach back to the last stored interval (start, restart, failover, a stream that resumed) | Unisphere this cycle, then the stream | waiting |
| otherwise | the stream; categories it does not carry: Unisphere (bulk where offered) | telemetry |

  A stream category with nothing new in a cycle writes nothing and its window stays (the next
  cycle writes it); it does not call Unisphere. Storage groups the stream leaves out are
  re-fetched from Unisphere (rule 4). Re-emit (rule 1) and the gap checker (rule 5) are
  unchanged.
- **Hot reload:** the setting is a source field; saving it in Settings restarts only that
  source's job, which keeps its windows from the metrics store (seeding). The hub and the
  receiver live with the collector process and keep running.

## Settings

| Where | What |
|---|---|
| Settings > Sources, a Unisphere source | **Performance numbers:** Poll / Telemetry / Auto. **Per array:** `000197900123=poll, 000197900456=telemetry`. |
| `sources[].unisphere.perf_source` | `poll` (default), `telemetry`, `auto` |
| `sources[].unisphere.perf_source_arrays` | serial -> mode |
| `collector.telemetry.listen` | receiver address (`:4318`); empty: off. Helm: `telemetry.enabled`. |
| `collector.telemetry.token_file` | bearer token (a key of the Secret, Helm `telemetry.tokenKey`); required, or `no_token: true` in a lab |
| `collector.telemetry.tls_cert_file`, `tls_key_file` | HTTPS (Helm `telemetry.tlsSecret`); empty: plain HTTP |
| `collector.telemetry.max_body_mb` | 64 |
| `collector.telemetry.array_attribute` | the attribute naming the array, if none of the usual names |

Helm (`deploy/helm/sanset/values.yaml`, `telemetry:`): with `enabled: true` the collector pods
open `port` (4318), a `<release>-collector-telemetry` Service (NodePort by default) and a
NetworkPolicy that lets `allowFrom` CIDRs (empty: any address) reach that port only. Off: no
port, no Service.

## Where it shows

- **Sources page**, "PowerMax telemetry": per array the setting, how the last cycle read it
  (stream, polled, stream stopped, waiting), the age of the last push, names not placed.
  The Unisphere row lists `telemetry fallback` / `telemetry waiting` as notes (the numbers are
  complete; it is not "late").
- `GET /api/powermax/telemetry`; MCP tool `powermax_telemetry` (filters `array`, `via`).
- Series: `sanset_powermax_perf_source{array, instance, mode}` = 0 poll, 1 telemetry,
  2 fallback, 3 waiting; `sanset_powermax_telemetry_age_seconds{array, instance}`.
- `sanset_powermax_bulk_perf` stays 1 only when the bulk REST call was made.

## Load (measured)

One steady cycle of the collector against sansim's Unisphere 1 at full scale (5 arrays, per-device
pull on), calls counted per path as `sansim -meter` does
(`SANSET_METERTEL=1 go test ./internal/sources/unisphere -run TestMeterTelemetry -v`):

| Path | Calls per 5 min | Calls a minute |
|---|---|---|
| per category (10.1) | 118 | 23.6 |
| bulk read (10.5) | 15 | 3.0 |
| telemetry (10.5 stream) | 11 | 2.2 |

What remains with the stream: 1 FPIN list and 1 device read per array (the bulk Volume read),
plus a category the stream does not carry (one sim array answers a deep category only by REST).
With `device_metrics` off it is 1 call per array per 5 min. The stream itself costs Unisphere
nothing: the array sends it.

## sansim

`sansim -unisphere-version 10.5 -telemetry telemetry` (or `auto`, or with
`-unisphere-version some`): the config gets `perf_source` on every Unisphere source and
`collector.telemetry` (listen `-telemetry-listen`, default `127.0.0.1:18431`, token in
`<dir>/telemetry-token`); the arrays of the 10.5 servers push OTLP every `-telemetry-every`
(5 min), protobuf or `-telemetry-json`. Each push is built from the same per-category answers the
poller reads (`internal/sim/otelpush.go`), named `powermax.<category>.<field>` with response
times in seconds and the array in `powermax.array.id` without leading zeros, so the mapping and
unit paths are exercised. `-telemetry-outage 20m`: the first streaming array goes silent for 30
minutes after 20 minutes, to see the fallback and the return.

Demo (browser and `sanset-demo`): unis02 is set to telemetry (one array's stream stopped 14
minutes ago: fallback), unis04 to auto with one array set to poll; the others poll.

## Tests

- `internal/otlp`: protobuf and JSON round trip, hand-written fixtures (`testdata/export.json`:
  ints as strings, enum names, a histogram, a point with no value; `export.pb.hex`: an unknown
  field, `as_int`, the resource after its scopes), broken input.
- `TestMapPoint` (spellings, units, unplaced names), `TestBelow105`, `TestTelemetryCounters`
  (cumulative and delta sums, resets, take forgets stored rows).
- `TestTelemetryPlan`: the setting switch (poll, telemetry, auto, per-array overrides both ways,
  below 10.5, no receiver, never seen, stream stopped, refill, a stream that does not reach back).
- `TestTelemetryEqualsPoll`: one collector polls, one takes the stream: the same series, source
  times and values, no per-category call on the streaming cycle; then the stream stops and the
  next cycle polls and writes the fallback state.
- `internal/collector` `TestOTLPReceiver` (token, content types, gzip JSON, broken body, size cap),
  `TestOTLPStandby` (standby: 503 without a leader, proxied to the leader with one; only the
  leader's hub has points), `TestOTLPReceiverOff`.
- `internal/api` `TestDemoTelemetry` (demo estate, the MCP tool), `TestPerfSourceIn` (Settings
  round trip, a wrong mode refused).

## Assumptions (check on site)

1. **OTLP/HTTP push.** The array (or Unisphere) pushes OTLP over HTTP to an address it is given.
   If it only speaks OTLP/gRPC, put an OpenTelemetry Collector from the internal registry in
   front (otlp receiver, otlphttp exporter to SANset); if it only offers a Prometheus endpoint to
   scrape, this receiver does not apply (a scrape mode is not built).
2. **The array can send a bearer token** (an `Authorization` header). If not: `no_token: true`
   and `telemetry.allowFrom` limited to the arrays' addresses.
3. **Names and attributes** are one of the spellings above. Wrong guesses show as
   `telemetry_unmapped` on Sources and in the collector's `/status/telemetry`: add the spelling
   to `fieldAlias`/`idKeys`, or set `array_attribute`. Until then those numbers still come from
   Unisphere (the category is not "carried" when no field maps).
4. **Timestamps are interval ends** like Unisphere's, on the same 5-minute grid. A 1-minute
   stream is stored as it comes (more samples per series); a different grid would put the stream's
   and Unisphere's samples a few minutes apart after a fallback.
5. **Units:** response times in ms unless the unit says `s`/`us`; throughput in MB/s unless the
   unit is bytes (`By`, `By/s`); percent 0-100 unless unit `1` and at most 1.
6. **PowerMaxOS version:** Unisphere reports `ucode` `6079.x` for every 10.x release, so 10.0-10.4
   cannot be told from 10.5 that way; such arrays are treated as able to stream, and an array that
   sends nothing simply polls.
7. Devices (Volume) stay on REST: 57k devices in one stream is a lot of points for a first version,
   and the per-device read already costs 1 bulk call per array on 10.5.
