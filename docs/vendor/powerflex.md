# PowerFlex REST API, per version, from Dell's own clients

Read-only notes for SANset's PowerFlex collector (internal/sources/powerflex). Sources, all vendor-authored:

- `github.com/dell/goscaleio@v1.25.0` (latest) and `@v1.4.0`, `@v1.10.0` (old): `types/v1/types.go`,
  `types/v1/code.properties.go`, `types/v1/vTreeTypes.go`, `system.go`, `volume.go`, `sdc.go`, `nvme_host.go`, `api.go`.
- `github.com/dell/csi-vxflexos/v2@v2.19.0`: `service/controller.go`, `service/controller_extension.go`,
  `service/collectors/*.go`, test fixtures (`*_test.go`) for real error bodies.
- PyPI `PyPowerFlex==2.0.1`: `PyPowerFlex/constants.py`, `base_client.py`, `objects/gen1|gen2|common/*.py`.

## Versions and how to tell them apart

| Version | Login | Statistics | Gen2 signal |
|---|---|---|---|
| 3.x (3.5, 3.6) gateway | `GET /api/login` basic auth -> token string; token used as basic-auth password | `querySelectedStatistics` (bulk and per type) | none |
| 4.x (4.5, 4.6) PowerFlex Manager | `POST /rest/auth/login` -> `access_token` (bearer) | same | none; NVMe/TCP hosts appear (4.5+) |
| 5.x (Gen2, erasure coding) | same as 4.x | `POST /dtapi/rest/v1/metrics/query`; `querySelectedStatistics` refuses EC objects | `genType: "EC"` |

- `genType` is a field of **ProtectionDomain, StoragePool and Volume** only (`types.go` lines ~563, ~996, ~1129).
  The `System` struct has **no `genType`** and **no `mdmCluster`** (that is a separate call, `queryMdmCluster`).
  csi-vxflexos decides Gen2 from protection domains' `genType` (`collectors/powerflex_volume_client.go isGen2System`).
  SANset checks the system's version strings and, since round 3, the pools' `genType` (fault `pflex-gen2-plain-system`).
- `systemVersionName` is a string such as "DellEMC PowerFlex Version: R4_6.0.0"; format on 5.x not seen in vendor code.

## Inventory objects (GET /api/types/<Type>/instances)

- **System**: `id`, `name`, `systemVersionName`, `mdmClusterState`, `maxCapacityInGb` (a string), `perfProfile`.
- **Volume**: `id`, `name`, `sizeInKb` (int in goscaleio; sites send strings too), `storagePoolId`, `volumeType`,
  `vtreeId`, `ancestorVolumeId`, `mappedSdcInfo[]` {`sdcId`, `sdcIp`, `sdcName`, `accessMode`, `hostType` (4.5+: SdcHost / NVMeHost),
  `limitIops`, `limitBwInMbps`}, **`mappingToAllSdcsEnabled`** (bool, since v1.4.0), `genType`, `creationTime` (epoch s),
  `dataLayout`, `compressionMethod`, `volumeReplicationState`. Unchanged names from v1.4.0 to v1.25.0; only fields added.
  `mappingToAllSdcsEnabled` true may come with an empty `mappedSdcInfo`: the volume is reachable by every SDC
  (fault `pflex-map-all`; before round 3 SANset called such a volume "safe to unmask").
- **Sdc**: `id`, `name`, `SdcIp` (capital S in the tag; Go decoding ignores case), `SdcIps[]` (newer), `sdcGuid`,
  `mdmConnectionState`, `osType`, `hostType`, `perfProfile`, `onVmWare`. NVMe hosts (4.5+) are in the same list with
  `hostType: "NVMeHost"` and `nqn` (goscaleio `GetAllNvmeHosts` filters `/relationships/Sdc` by hostType).
- **StoragePool**: `id`, `name`, `protectionDomainId`, `sparePercentage`, `genType`; 5.x adds `deviceGroupId`,
  `protectionScheme`, `spHealthState` (from SANset's earlier 5.x reading of PyPowerFlex/Ansible).
- **ProtectionDomain**: `id`, `name`, `protectionDomainState`, `genType`.
- **VTree** (`vTreeTypes.go`): `id`, `name`, `rootVolumes[]`, `storagePoolId`, `inDeletion`. Statistics names for VTree
  are not in any Dell client: `netCapacityInUseInKb` stays an assumption (probe checks it).

## Gen1 statistics (3.x, 4.x)

- Bulk: `POST /api/instances/querySelectedStatistics` `{"selectedStatisticsList":[{"type","ids","properties"}]}` ->
  `{"<Type>":{"<id>":{"<prop>":value}}}`.
- Per type: `POST /api/types/<Type>/instances/action/querySelectedStatistics` `{"ids":[...],"properties":[...]}`
  (or `"allIds":""`) -> `{"<id>":{...}}` (goscaleio `QuerySelectedVolumeStatistics`, PyPowerFlex `_query_selected_statistics`).
- BWC window: `{"totalWeightInKb","numOccured","numSeconds"}` (ints in goscaleio; misspelling "numOccured" is the real name).
  KB/s = totalWeightInKb / numSeconds (csi-vxflexos `bwcToKBps`).
- Volume properties (PyPowerFlex `VolumeConstants`): `userDataReadBwc`, `userDataWriteBwc`, `userDataTrimBwc`,
  `userDataSdcReadLatency`, `userDataSdcWriteLatency`, `userDataSdcTrimLatency`, `mappedSdcIds`, `numOfMappedSdcs`, ...
- StoragePool properties (`StoragePoolConstants`): every name SANset asks exists there (`maxCapacityInKb`,
  `capacityInUseInKb`, `capacityAvailableForVolumeAllocationInKb`, `netCapacityInUseInKb`, `netUnusedCapacityInKb`,
  `primaryRead/WriteBwc`, `fwd/bck/normRebuildRead/WriteBwc`, `rebalanceRead/WriteBwc`, `degradedHealthy/FailedCapacityInKb`,
  `failedCapacityInKb`). Above 3.5 adds `thinCapacityAllocatedInKm` (sic), `thinUserDataCapacityInKb`.
- Capacity units: `*InKb` are KiB; csi-vxflexos exports `* 1024` as bytes. SANset does the same.
- Device latency names `avgReadLatencyInMicrosec`/`avgWriteLatencyInMicrosec` are in no Dell client (assumed; best effort).
- Per SDC per volume I/O exists: `POST /api/instances/Sdc::<id>/action/queryVolumeSdcBwc` -> `[{volumeId, sdcId,
  readBwc, writeBwc, readLatencyBwc, writeLatencyBwc, trimBwc, trimLatencyBwc}]` (goscaleio `Sdc.GetVolumeMetrics`).
  One call per SDC: a possible answer to "per-path I/O", not used (load rules).

## 5.x metrics (/dtapi)

- `POST /dtapi/rest/v1/metrics/query` `{"resource_type":"volume|storage_pool|storage_node|device_group|system","ids":[...],"metrics":[...]}`.
  `metrics` is optional: goscaleio `GetMetrics` and csi-vxflexos send none and get every metric of the type.
- Answer: `{"format","resource_type","timestamps":[...],"resources":[{"id","metrics":[{"name","values":[...]}]}]}`;
  values may be numbers or strings (goscaleio `Metric.UnmarshalJSON` handles both).
- Volume metrics (PyPowerFlex `VolumeConstantsGen2`): `host_read/write/trim_iops`, `host_read/write/trim_bandwidth` (KB/s:
  csi-vxflexos puts them in `ReadBandwidthKBps`), `avg_host_read/write/trim_latency`, `logical_provisioned`, `logical_used`.
- Storage node metrics (`StorageNodeConstants`): `avg_device_read/write_latency`, `storage_fe_*`, `device_local/remote_*`,
  `total_device_*`, `raw_total`, ...
- Pool metrics in Dell code: only `physical_free` and `physical_used` (bytes; csi-vxflexos converts with /1024 to KiB).
  `physical_total`, `logical_used`, `raw_used` on pools are SANset assumptions. Since round 3 a 400 on the named list makes
  SANset ask once with no list and keep that form (fault `pflex-gen2-strict-metrics`).

## Errors

Shape (goscaleio `types.Error`): `{"message": "...", "httpStatusCode": N, "errorCode": N, "details": [{"error": "<MDM code>", "rc": N, "errorMessage": "..."}]}`.
When `message` is `"Error with details"` the real reason is `details[0].errorMessage`, else the MDM code in `details[0].error`
(translated by `code.properties.go`). Seen in vendor code and tests:

| Case | Answer |
|---|---|
| expired / bad token | 401 `{"message":"Unauthorized","httpStatusCode":401,"errorCode":0}` (goscaleio re-authenticates on 401 only) |
| deleted volume | `"Could not find the volume"` (MDM `VOL_NOT_FOUND`; csi-vxflexos `sioGatewayVolumeNotFound`), `{"message":"Volume not found","httpStatusCode":404,"errorCode":79}`, or bare `{"message":"Not found","httpStatusCode":404,"errorCode":0}` |
| malformed id | message contains "must be a hexadecimal number" (csi-vxflexos treats it as not found) |
| unknown route | `{"message":"no route handled","httpStatusCode":400,"errorCode":0}` |
| other not-found MDM codes | `VTREE_NOT_FOUND` "The VTree was not found", `VTREE_ID_NOT_FOUND`, `TGT_DEVICE_NOT_FOUND` "Could not find the SDS device", `STORAGE_POOL_NOT_FOUND`, `INI_NOT_FOUND` "Could not find the SDC" |
| bad statistics property / metric name | no vendor sample; sansim uses a 400 with a plain message |

SANset reads a not-found answer by its text or, since round 3, by the MDM code alone (fault `pflex-error-details`).
A bare "Not found" is not read as a deleted volume: on the bulk statistics path it cannot be told from a missing route.

## Sweep 2026-12-10: every endpoint SANset reads, per version, and the alternatives

Sources: goscaleio v1.25.0 (`sdc.go`, `nvme_host.go`, `sds.go`, `device.go`, `instance.go`, `storagepool.go`, `api.go`),
PyPowerFlex 2.0.1 (`base_client.py`: base URL is `https://host:port/api`, login `/rest/auth/login`, metrics `/dtapi/rest/v1/metrics/query`;
`objects/gen2/storage_node.py`: the 5.x node entity is `Node`). No vendor code uses `/rest/api` or any other API prefix: 4.x and 5.x
serve data under `/api` and only the login under `/rest/auth`; SANset does not try other prefixes.

"Missing" below = 404, 405, 501, 303 (any redirect without a usable Location), 3xx, a 2xx HTML page, or the gateway's
400 `no route handled` (code `isMissing`, `internal/sources/powerflex/sweep.go`). A missing way goes to the next one; a 401/403/5xx
or other 400 does not (it is a real error). A 404 that names a deleted volume is not "missing" (gone.go). 501 is never retried.

| Read | Ways, in order | Needed? | When all are missing |
|---|---|---|---|
| Login | `POST /rest/auth/login` (4.x, 5.x), then `GET /api/login` (3.x) | yes | source fails (login error) |
| System | `GET /api/types/System/instances` | yes | source fails, text says wrong address |
| REST version | `GET /api/version` (only when System has no version string) | no | version blank |
| ProtectionDomain | `/api/types/ProtectionDomain/instances`, `/api/instances/System::<id>/relationships/ProtectionDomain` | no | line in Problems, domains shown by id |
| StoragePool | `/api/types/StoragePool/instances`, then per domain `/api/instances/ProtectionDomain::<id>/relationships/StoragePool` | yes | source fails |
| Volume | `/api/types/Volume/instances`, then per pool `/api/instances/StoragePool::<id>/relationships/Volume` | yes | source fails |
| Sdc (and NVMe hosts, `hostType` NVMeHost, 4.5+) | `/api/types/Sdc/instances`, `/api/instances/System::<id>/relationships/Sdc`, `/api/types/Host/instances` | yes | source fails |
| Sds (3.x/4.x) | `/api/types/Sds/instances`, then per domain `.../ProtectionDomain::<id>/relationships/Sds` | no | Problems line; SDS-down impact lost |
| Device (3.x/4.x) | `/api/types/Device/instances`, then per pool `.../StoragePool::<id>/relationships/Device` | no | Problems line; per-disk latency lost |
| Node (5.x) | `/api/types/Node/instances`, `/api/types/Sds/instances` | no | Problems line |
| Device (5.x) | as Device | no | Problems line |
| Statistics (3.x/4.x) | bulk `POST /api/instances/querySelectedStatistics`; per type `POST /api/types/<T>/instances/action/querySelectedStatistics`; pools only `GET /api/instances/StoragePool::<id>/relationships/Statistics` | yes (volumes, pools) | cycle error; pool health lost when optional |
| Metrics (5.x) | `POST /dtapi/rest/v1/metrics/query`, then the Gen1 statistics above | yes | cycle error |

Memory: per client (one per server), an hour: the way that worked is asked first (list ways, per-type or per-pool statistics, `/dtapi`
missing). Any failure of the remembered way forgets it and the whole list is tried again. An HTML answer signs in again only when a
read of the System list also fails (before: every missing path on a gateway that answers its web page signed in again).

Sim: `-fault pflex-old-paths` gives each type list one of these answers (Sdc 303 with no Location, Sds HTML, Device 400 no route,
StoragePool 404, Volume 501, ProtectionDomain 405, bulk statistics 405) and serves the same objects through the relationship paths.

Not confirmed by any vendor code (needs a site capture): per-type names of VTree statistics; whether 4.x `/api/types/Sdc/instances`
lists NVMe hosts or only `Host` does; the 5.x version string; `/api/version` content on 5.x.
