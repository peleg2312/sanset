# Seasonal anomalies: normal for this hour of the week

The flat 4-week median calls a backup window "off normal" every night. SANset
now compares each storage group, PowerFlex volume, NetApp volume and VM with
**the same hour of the week over the last 5 weeks** (Hitachi, DII and Unisphere
do the same). Code: internal/api/anomaly.go; job: `anomaly` in internal/collector.

## How it works

- **Normals, hourly.** When the hour changes the collector reads, for each of the
  last 5 weeks, the mean and the standard deviation of write latency in that
  hour (`avg_over_time` / `stddev_over_time` over 1 h with `offset`). That is
  2 reads x 5 weeks x 4 families = 40 one-hour reads an hour. The weeks combine
  with equal weight (pooled variance: spread inside each hour plus spread
  between weeks). Stored as `sanset_normal_latency_ms` and
  `sanset_normal_latency_std_ms{kind=sg|pflex|ontap|vm, system, id}`.
- **Score, every 5 minutes.** One 15-minute read per family, scored against the
  normal in memory: `sanset_anomaly_score = (now - mean) / spread`.
  The spread is at least the standard deviation, at least `(slow_ratio - 1) x mean / anomaly_z`
  (so the band reaches at least slow_ratio x normal) and at least 0.05 ms.
  Under `slow_ms` the score is capped at 1.
- **Off normal** = score over `anomaly_z` (3). That means all three: Z over 3,
  above the normal band (`mean + anomaly_z x spread`) and over the absolute floor `slow_ms`.
- **Learning.** An object needs `learn_days` (14) of history: data in at least
  2 of the past weeks. Until then it has no seasonal normal, no score, and
  Insights judges it by the 4-week median as before (shown as "learning").
  With `learn_days` under 7 (labs, sansim) the season is one day: hour of the day.

Thresholds: Settings > Thresholds > "Normal for this hour" (`anomaly_z`,
`learn_days`); `slow_ms` and `slow_ratio` as before.

## Where it shows

- Home "Also slower than normal", Insights, the brief and `insights` (MCP):
  objects with a seasonal normal carry `Seasonal`, `Score`, `BandMs`; the rest `Learning`.
- VM page latency chart: a dashed "Normal this hour" line (same hour, last 5
  weeks) and the shaded band up to the alert edge. Read from the stored hourly
  normals: two small range reads, no history scan.
- Device page (`/luns/<naa>`): "Storage group latency" (or PowerFlex / NetApp volume) chart, write and
  read with the same "Normal this hour" line and band. `GET /api/luns/{naa}/latency?range=6h`: four small
  range reads (write, read, normal, spread). A PowerMax device is charted on its first storage group.
  Hidden for devices with no such object.
- Capacity > Owners: "Off normal by owner", every off-normal object counted per owner (the capacity owner
  rule, docs/capacity.md) with the one furthest off. Sent in `/api/insights` as `ByOwner` (top 15) and
  `ByOwnerTotal`. NetApp volumes are not in the capacity breakdown: they count under their SVM
  (`cluster / svm`).
- Grafana: rule `SansetOffHourOfWeekNormal` (`sanset_anomaly_score > 3` for 15 min).
- Collector self-metrics: `sanset_anomaly_normals`, `sanset_anomaly_learning`, `sanset_anomaly_off_normal`.

## Load

About 36k VM normals and scores: ~110k extra series (mean, std, score), written
hourly (normals) or every 5 minutes (scores), all re-emitted as state. No
source is read; only VictoriaMetrics.

## Not done / later

- VMs are not counted by owner (owners are a storage idea); off normal by owner covers storage objects only.
- No EWMA band: the pooled 5-week spread plays that part.
