# Supported versions

What SANset is built and tested against, and the differences that matter.
`sanset probe` checks each line on site (docs/site-day.md, "Site checks").

| Source | Supported | Not supported | Probe check |
|---|---|---|---|
| Unisphere for PowerMax | 10.1 and later | 10.0 and older (no enhanced API) | `unisphere version`, `arrays (model, ucode)`, `remote arrays` |
| PowerFlex | 3.5 to 4.6 (Gen1; any 3.x build, 3.6 and 3.8 included, reads the same way), 5.x (Gen2) | 6.x not tested | `powerflex version`, `bulk querySelectedStatistics` or `5.x /dtapi metrics query`, the `5.x ...` checks |
| Aria Operations / vROps | 8.6 to 8.18; VCF Operations 9.0 | older vROps | `aria version`, `auth header` |
| Cisco MDS NX-OS | 8.4 to 9.4 | | `nx-os version`, `modules`, `SAN Analytics`, `64G ports`, `NX-API answer size` |
| UCS Central | 2.0, 2.1 (XML API) | IMM (Intersight) domains | `ucs version`, `domains with no servers` |
| ONTAP (through Harvest) | 9.12.1 and later, full | 9.8 to 9.11 partial; ZAPI gone in 9.18.1 | `ONTAP clusters with no serial_hex on lun_labels` |
| OpenShift | 4.12 to 4.17 (Kubernetes 1.25 to 1.30) | | `kubernetes version`, `token expiry`, `csi ...` |
| VictoriaMetrics | single node | | `search.maxQueryLen`, `search.maxQueryDuration`, `retentionPeriod` |

## Unisphere

- 10.1 or later. 10.0 has no enhanced API; SANset refuses it.
- Enhanced API v1 is stable across 10.1 to 10.2.
- The performance API returns KPI metrics only by default. SANset asks `metric_type=All` and falls back to KPI.
- Each array has one local Unisphere. Remote arrays have no performance data on that server:
  make sure every array is local to one Unisphere in the config.

## PowerFlex

- 3.5 to 4.6 (generation 1). 3.x logs in with GET `/api/login`, 4.x with POST `/rest/auth/login`.
  One bulk `querySelectedStatistics` call per cycle. If it fails, the version or the account is the problem.
- 5.x (Gen2, erasure coding). Same login as 4.x and the same `/api/types/.../instances` inventory, but
  `querySelectedStatistics` refuses EC objects: numbers come from `POST /dtapi/rest/v1/metrics/query`.
  SDSs became storage nodes (`Node`), disks sit in device groups. Details: docs/powerflex.md, "PowerFlex 5.x".
- Gen1 or Gen2 is decided per system from the system object (`genType` "EC", or a 5.x
  `mdmCluster.master.versionInfo` / `systemVersionName`), never from the REST API version:
  a 4.5 system behind a 5.x PowerFlex Manager reports API 5.x and stays Gen1. 3.6, 4.6 and 5.x can be mixed.
- The site has no 5.x yet (2026-12-08): run the probe's `5.x ...` checks after the first system is upgraded.
  A system upgraded while SANset runs is picked up on the next cycle (docs/powerflex.md, "PowerFlex 5.x").

## Aria Operations

- vROps / Aria 8.6 to 8.18, VCF Operations 9.0.
- Auth header: `OpsToken <token>`. Old vROps took only `vRealizeOpsToken`. The probe tries `OpsToken`,
  notes a 401, then tries the old one.
- Version: GET `/suite-api/api/versions/current`.
- AD/LDAP users log in with `auth_source` set to the source's name in Aria; without it Aria answers 401 as for a
  wrong password (SANset's error says so when the user name has `@` or `\`).
- Deleted VMs stay listed as `resourceState` NOT_EXISTING until Aria's deleted-objects retention ends; SANset leaves
  them out. Stat keys differ between versions: a configured key with no values for any VM is a `stat_key_empty`
  problem and a probe WARN line.

## Cisco MDS

- NX-OS 8.4 to 9.4. There is no public JSON reference for 8.4: the probe's field check confirms the keys.
- SAN Analytics needs 32G or 64G hardware: 9700 48-port 32G/64G modules (DS-X9648-1536K9, DS-X9748-3072K9),
  9132T, 9148T, 9396T, 9124V, 9148V, 9396V, 9220i. Not on 16G: 9148S, 9250i, 9396S, DS-X9448-768K9.
- RxWait counters: 64G ports only, NX-OS 9.3(2) and later.
- NX-API answers XML instead of JSON past about 1 MB. SANset reads both, but large answers are slow;
  the probe warns past 800 KB.

## UCS Central

- 2.0 and 2.1, XML API.
- Domains managed by Intersight (IMM) do not show their servers in Central. They appear with no vHBA.
  Their host WWNs must come from MDS FLOGI instead.

## ONTAP and Harvest

- 9.12.1 and later: full support through Harvest's Rest and RestPerf collectors.
- 9.8 to 9.11: through Harvest's ZAPI collector. LUN serials do not depend on the ONTAP version: stock Harvest
  has no LUN serial before 26.02, and no `lun_total_ops` before 25.11 (SANset adds read + write ops). Add SANset's
  `sanset_lun_serial.yaml` (docs/vendor/harvest.md) or NetApp LUNs cannot be mapped to ESXi devices.
- ZAPI is removed in ONTAP 9.18.1: use the Rest collectors.
- Harvest labels SANset reads: `lun_*` carry `cluster svm volume lun` (and `node`, `qtree`), never `path` or `serial`.
  `lun_labels` carries `serial_hex` with the Rest collector only. `volume_*`: `cluster svm volume`.
  `namespace_*`: `cluster svm path`. Latency breakdown: `qos_detail_resource_latency` (older Harvest:
  `qos_detail_volume_resource_latency`), from the WorkloadDetailVolume template that Harvest 25.02+ no longer
  ships (the chart brings its own, docs/diagnosis.md). `snapmirror_labels` carries `source_cluster`
  (Rest collector). No exporter `global_prefix`: SANset reads Harvest's plain names (the probe warns). FC port use: `fcp_util_percent`. Headroom: `headroom_aggr_*`, `headroom_cpu_*`.

## OpenShift

- 4.12 to 4.17 (Kubernetes 1.25 to 1.30).
- Token: a service account token secret (type `kubernetes.io/service-account-token`, no expiry) or
  `oc create token <sa> --duration=8760h`. Bound tokens from a pod last 1 hour: do not use them.
  The probe reads the token's `exp` locally and warns under 30 days.
- PowerMax CSI handles must end in `-<12-digit array>-<5 hex device>`. SRDF/Metro handles carry a remote part
  after `:` and are counted as unmapped.

## VictoriaMetrics (what SANset needs)

- `search.maxQueryLen` 256KB or more (default 16KB).
- `search.maxQueryDuration` 5m or more (default 30s).
- `retentionPeriod` 35d or more (default 1 month).

### Vendor behaviour: the Harvest data path (checked December 2026)

- Harvest templates rename ONTAP's `vserver` to `svm` (`^vserver => svm`,
  https://netapp.github.io/harvest/configure-templates). A site template without the rename exports `vserver`:
  SANset's inventory and sizes read it, but latency, IOPS, neighbour and alert queries select `svm`. The Settings
  test and the probe warn ("no 'svm' label: this Harvest template exports 'vserver'").
- Prometheus exporter (https://netapp.github.io/harvest/25.02/prometheus-exporter): `global_prefix` prefixes every
  name (Settings test and probe name it); `port_range` assigns ports by poller order, so a reordered harvest.yml
  moves a poller to another port (a new `instance`, the old series stays in [15m]/[7d] windows). SANset sums
  Harvest IOPS per volume only after one `max by (cluster, svm, vserver, volume, qtree, lun, path)` per LUN, so
  two scrapers or a port move never count a LUN twice (measured on v1.158: 250 -> 150 on a duplicated LUN).
- Same page: "with VictoriaMetrics, `sort_labels` is required, or stale metrics are reported". vmagent writes a
  stale marker for each label order that "disappeared" (https://docs.victoriametrics.com/vmagent.html, staleness
  markers; per-job `no_stale_markers`). Measured on v1.158 with an exporter alternating label order: one NaN row per
  real row. SANset's `harvest` scrape job sets `no_stale_markers: true` (it cannot change the site's Harvest).
- VictoriaMetrics v1.158 refusals (each limit set low and hit): `-search.maxUniqueTimeseries` HTTP 422 "the number
  of matching timeseries exceeds N ... (the most likely limit is -search.maxUniqueTimeseries)";
  `-search.maxSamplesPerQuery` 422 "cannot select more than -search.maxSamplesPerQuery=N samples";
  `-search.maxQueryLen` 400 "too long query; got X bytes; mustn't exceed `-search.maxQueryLen=N` bytes";
  `-search.maxPointsPerTimeseries` 422 "too many points ..."; `-search.maxQueryDuration` 422 "request timeout
  reached". SANset shows "metrics database H refused the query (HTTP 422): the query matches more than N series
  (VictoriaMetrics -search.maxUniqueTimeseries); raise -search.maxUniqueTimeseries there". `/api/v1/series` hits the
  same unique-series limit; `/api/v1/label/.../values` was not limited by it. A site's own (Harvest) database keeps
  the 16KB `maxQueryLen` default unless raised.

## k3s

- k3s certificates last 12 months and renew on restart within 90 days of expiry. Restart each node once a year,
  or run `k3s certificate rotate`.

### Harvest names the SVM `vserver` (some releases and templates)

Harvest's own templates rename it (`^vserver => svm`); ZAPI-era and hand-written ones may export `vserver`. SANset reads both
(`internal/metrics/harvestsvm.go`): on queries over Harvest metrics every label list (`by`, `without`, `on`, `ignoring`,
`group_left/right`) that names `svm` also names `vserver`, and answers get `svm` filled from `vserver` when `svm` is empty. One query is
sent, series with `svm` are grouped as before. `label_replace` is not used: it takes an instant vector (no `[15m]` range selectors) and
runs after the aggregation that drops the label. Exact selectors use MetricsQL's `or` between filter sets
(`{cluster="c",svm="s" or cluster="c",vserver="s"}`, https://docs.victoriametrics.com/victoriametrics/metricsql/ , "or" filters; checked on v1.158.0 by
TestHarvestVserverQueries). Test with `sansim -fault harvest-vserver`.
