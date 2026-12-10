# Harvest: metric and label names per release (what SANset reads)

Source: NetApp's own templates and plugins, read at each release tag of
`github.com/NetApp/harvest` (Go module `github.com/netapp/harvest/v2`, pseudo-versions
v2.0.0-20220819121247-93db10ac9a15 = v22.08.0, ...-874a1f870042 = v23.08.0, ...-af584bb1b3a9 = v24.05.0,
...-c86d525ee773 = v25.02.0, ...-5d5ebbfe2f21 = main 2026-12-09; other tags read with git at
v22.02.0 .. v26.11.0). Files: `conf/rest/9.12.0/*.yaml`, `conf/zapi/cdot/9.8.0/*.yaml`,
`conf/restperf/9.12.0/*.yaml`, `conf/zapiperf/cdot/9.8.0/*.yaml`, `conf/keyperf/9.15.0/*.yaml`,
`conf/*/default.yaml`, plugins `cmd/collectors/{restperf,zapiperf}/plugins/{fcp,headroom}`.

Harvest exports `<object>_<counter>` with the template's `export_options.instance_keys` as labels
(plus `cluster`, `datacenter`), and `<object>_labels` = 1 with instance_keys + instance_labels.
Labels not listed there (e.g. `path`) are NOT exported. A `global_prefix` in the exporter
(`netapp_lun_labels`) breaks every SANset read: the probe says so (PrefixCheck).

## The findings that matter

| What | Releases | Effect in SANset | Fixed |
|---|---|---|---|
| `lun_labels` has **no serial** (`serial_hex`) | every Harvest **before 26.02**, Rest and ZAPI alike (Rest lun.yaml read `api/storage/luns` without `serial_number`; 26.02 moved it to `api/private/cli/lun` with `^serial_hex`) | 0 NetApp NAAs: no LUN maps to an ESXi device, whatever the ONTAP release. (Our docs said "ONTAP < 9.12.1 or ZAPI": wrong.) | inventory counts it and says why (`NoSerial` line in Settings > Sources and probe); reads `lun_serial_labels` from SANset's template below |
| **no `lun_total_ops`** | RestPerf and ZapiPerf lun.yaml **before 25.11** (25.11 added `MetricAgent total_ops ADD read_ops write_ops`) | every NetApp LUN IOPS empty: arrays page, LUN list, LUN stats, contention, neighbours, estate, diagnose, ask list; reclaim shows NetApp LUNs as "no data" | `naOps` (internal/api/ontaplabels.go): `lun_total_ops or (lun_read_ops + lun_write_ops)` in every read |
| qtree LUN named after its qtree | Rest/ZAPI lun.yaml `split: path / ,,,lun` and ZapiPerf `,,volume,lun` **before 24.02** | `/vol/v/q1/lun1` exports `lun="q1"`; all LUNs of one qtree fold into one | not recoverable from labels: counted and said (`QtreeName` line); upgrade Harvest or use the template below |
| RestPerf lun latency names `lun_average_read_latency`, `lun_average_write_latency` | RestPerf **22.02 .. 22.08** (`avg_` from 22.11); RestPerf had no Lun object in default.yaml before 23.x | LUN latency empty with RestPerf on those releases | not fixed (ZapiPerf has `lun_avg_*` on every release); sansim `-harvest-version 22.08` shows it |
| `fc_lif_labels` (WWPN of NetApp FC LIFs) | **never** in Harvest: SANset's own `sanset_fc_lif.yaml` | a site's own Harvest without it: no NetApp front-end ports on the path | already said by the inventory (lifNote) |

## Per object (labels on every series; `_labels` extra labels in brackets)

| Object | Rest (22.08 .. 25.11) | Rest 26.02+ | ZAPI (all) | Perf |
|---|---|---|---|---|
| lun | `cluster lun node qtree svm volume` [`state`]; `lun_size`, `lun_size_used` | same keys [`serial_hex state`], from `api/private/cli/lun` | same keys [`state`], no serial | RestPerf/ZapiPerf: `lun svm volume` (no qtree, no node); `lun_read_ops lun_write_ops lun_read_data lun_write_data lun_avg_read_latency lun_avg_write_latency lun_queue_full lun_remote_ops` (µs); `lun_total_ops` 25.11+. KeyPerf (25.02+): `lun svm volume`, has `total_ops` |
| volume | `aggr node style svm volume` [`type snaplock_type`]; `volume_size size_used snapshots_size_used snapshot_reserve_percent snapshot_count` (24.05+ from private CLI `volume`; aggr = `aggr_list`) | same | `svm` from owning-vserver | RestPerf/ZapiPerf/KeyPerf(25.11+ default): `aggr node style svm volume`; `volume_total_ops volume_write_latency` (µs) |
| aggr | `aggr node` ; `aggr_space_used aggr_space_total` | same | same | headroom_aggr: `aggr disk_type node` (Headroom plugin splits `DISK_SSD_<aggr>_<uuid>`) |
| node | `node` [`version`, 24.05+ `bmc_firmware_version`] | same | same | headroom_cpu: `headroom node` |
| fcp (port) | Rest FCP (24.05+ default): `node port` [`fabric_name fabric_port_address fabric_switch_port state speed_configured ...`], no WWPN | same | - | RestPerf/ZapiPerf FcpPort: `node port speed`; `fcp_util_percent` from the Fcp plugin on every release |
| fcp_lif | - | - | - | RestPerf FcpLif (default since 22.x): `lif node port svm`; `fcp_lif_total_ops`; no WWPN |
| lif | IP LIFs only (`api/network/ip/interfaces`): `address lif svm` [`home_node home_port node port status ...`] | same | ZAPI lif includes FC LIFs but `address` is not exported as WWPN | - |
| qos_detail | not in default.yaml; 25.02+ ships no WorkloadDetailVolume template: the chart brings 24.11's (`qos_detail_resource_latency`) | | | |
| ems | `ems_events` (EMS collector, labels per event bookend) | | | |

## SANset's LUN serial template for a Harvest before 26.02

Put it in Harvest as `conf/rest/9.12.0/sanset_lun_serial.yaml` and add `LunSerial: sanset_lun_serial.yaml`
under `objects:` of the Rest collector (custom.yaml). One read-only `GET /api/storage/luns` per hour.
The object is `lun_serial` (not `sanset_`: that prefix routes a read to SANset's own database).

```yaml
name:   LunSerial
query:  api/storage/luns
object: lun_serial
counters:
  - ^^uuid
  - ^name                 => path
  - ^svm.name             => svm
  - ^location.volume.name => volume
  - ^location.qtree.name  => qtree
  - ^serial_number        => serial_number
plugins:
  - LabelAgent:
      split_regex:
        - path `^/[^/]+/([^/]+)(?:/.*?|)/([^/]+)$` volume,lun
export_options:
  instance_keys: [lun, qtree, svm, volume]
  instance_labels: [path, serial_number]
```

SANset joins `lun_serial_labels` to `lun_labels` by cluster, svm, volume, qtree and LUN name and takes the
NAA as `naa.600a0980` + hex of the 12-character serial.

## Simulator

`sansim -harvest-version 24.05` (or 22.08, 25.08, ...) makes every fake Harvest exporter serve that release's
shapes; fault modes `ontap-harvest-old` / `ontap-harvest-old-template` do it for ntap-01 only (without / with the
template above). internal/sim/faults_harvest3.go.

## Reads SANset makes from the database, required or optional (sweep 2026-12-10)

| Read | Where | Needed? | If it fails |
|---|---|---|---|
| `lun_labels` / `lun_serial_labels` (6 h, then 2 h) | hourly inventory (`ontap.FromHarvest`) | required | the inventory cycle fails; the last saved inventory stays |
| `lun_size`, `volume_labels`, `volume_size` | same | optional | noted in the problems list, the last good sizes and labels are kept |
| `fc_lif_labels` and its alternatives, `fcp_lif_*` | same | optional | "0 FC LIFs with a WWPN" with the reason; LIFs are left off the path |
| `lun_total_ops` per cluster | same | optional | cluster health note only |
| NetApp datacenters, excluded SVMs | same job | optional | warning, last values kept |
| `ems_events` | own job every 15 min | optional | only the EMS list stops; after a timeout the next read asks for a quarter of the window (at least 1 h), and grows back |

Timeouts: every read to the database is bounded by the cycle's own deadline and sent with the matching
`timeout` parameter; it is never sent twice in one cycle. After a timed-out inventory read the 10-minute
recheck stays quiet until the hourly read (a shorter deadline would only repeat the same load).

## Igroups: the transport of a NetApp LUN (day hunt 8)

SANset reads `igroup_labels` (Harvest's default Rest Igroup object, `conf/rest/9.12.0/igroup.yaml`: labels `igroup`, `svm`,
`protocol` = fcp / iscsi / mixed, `initiator` = the initiators joined by commas) once an hour, best effort (one more
query per ONTAP read; a failure keeps the last good list). Harvest has no LUN-to-igroup map, so the protocol is read per
host HBA: a WWPN in an FC igroup of the LUN's SVM means FC; a host HBA in none means the LUN is not reached over FC
(iSCSI or NVMe), and the path shows one line without HBA, fabric or array ports. Without igroups the zoning decides: zoned
to NetApp FC LIFs is FC; zoned only to another vendor's ports is "path type not known" (no lanes). An `eui.` device with no
PowerFlex or PowerMax record also gets "path type not known". A short PowerMax serial from OpenShift handles or alert text
("0001", or without leading zeros) is matched to the one known array that ends with it, never padded with zeros; none or
several is said in the PV's reason or the alert error.

## LUN maps: which LIFs really serve a LUN (Selective LUN Map)

ONTAP answers for a LUN only on LIFs of its reporting nodes (Selective LUN Map,
by default the owning node and its HA partner), whatever the zone or igroup says.
SANset draws a NetApp disk's paths only through those LIFs; zoned LIFs on other
nodes are folded as "node not reporting". Stock Harvest has no LUN map object,
so add this REST template (works next to a ZAPI poller too):

`<harvest>/conf/rest/9.12.0/sanset_lun_map.yaml`

```yaml
# SANset: LUN maps with their reporting nodes (exports lun_map_labels).
name:   LunMap
query:  api/protocols/san/lun-maps
object: lun_map
counters:
  - ^^svm.name              => svm
  - ^^lun.name              => lun
  - ^^igroup.name           => igroup
  - ^reporting_nodes.#.name => reporting_nodes
export_options:
  instance_keys:
    - svm
    - lun
    - igroup
  instance_labels:
    - reporting_nodes
```

Add `LunMap: sanset_lun_map.yaml` under `objects:` in `conf/rest/custom.yaml`. A
ZAPI-only poller: add a Rest collector limited to this file in harvest.yml
(`collectors: [Zapi, {Rest: [sanset_lun_map.yaml]}]`, or a second poller for the
same cluster with only that collector). Hourly is enough (`schedule: - data: 1h`).
Without it SANset counts every zoned LIF, as before. `reporting_nodes` may come as
"n1,n2" or as a JSON array; both are read.

## NVMe namespaces and the LIF's current node (day hunt 11)

- `namespace_labels` (stock Harvest Rest/Zapi `Namespace`; chart `restObjects.Namespace`): path, svm, volume, uuid, node, nsid, subsystem. No NGUID/EUI-64 is exported, and ONTAP does not document how it builds one, so SANset tries every form against the ESXi `eui.<hex>` (or bare `naa.<hex>`): UUID as hex, first three groups byte-swapped, fully reversed, either 8-byte half, and any `nguid`/`eui`/`eui64`/`serial` label a site template adds. The build issue `nvme_namespaces` says how many linked and by which form (a guess until a real site shows which).
- NVMe/FC or NVMe/TCP is told per HBA: zoned to the cluster's FC LIFs = FC, zones read and none = NVMe/TCP.
- `fc_lif_labels` now also carries `node` and `port` (REST `location.node/port`: where the LIF is now); ALUA and the Selective LUN Map use that node, the home node only when it is absent. Without the labels the default RestPerf `fcp_lif_*` series (node, port) are read once.

## NVMe namespace performance (day hunt 12)

- RestPerf `conf/restperf/9.12.0/namespace.yaml` (read from NetApp's repo): `namespace_avg_read_latency`, `namespace_avg_write_latency`, `namespace_avg_other_latency` (µs), `namespace_read_ops`, `namespace_write_ops`, `namespace_other_ops`, `namespace_read_data`, `namespace_write_data`, `namespace_remote_*`; labels svm, volume, namespace, path (`/vol/<volume>/<namespace>`). No `namespace_total_ops`.
- SANset reads them like `lun_*` (LUN list sort, LUN and device latency, "Why is it slow"): `average_` spellings and `namespace_total_ops` are accepted too (a guess for ZapiPerf and own templates; sansim `ontap-namespace-names`). The key is the path, so a template without the volume or namespace label still matches.
- Maintenance impact of an ONTAP node, and the LIF list of an array, use the LIF's current node (`ontap_lifs.node`), else its home node. The `hba_one_director` check still groups by home node.
