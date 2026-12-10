# PowerMax performance through Unisphere: what the vendor's own code says

Sources read (read only, never run):
- PyU4V 10.2.0.2 and 9.2.1.6 (PyPI sdist): `PyU4V/performance.py`, `performance_enhanced.py`,
  `utils/performance_category_map.py`, `utils/performance_constants.py`, `common.py`, `version.py`.
- `github.com/dell/gopowermax/v2@v2.15.0`: `metrics.go`, `types/v100/performanceMetrics.go`, `mock/mock.go`, `system.go`.
- `github.com/dell/csm-metrics-powermax@v1.12.0`: `internal/service/metric/performance_metrics.go`.

## Endpoints SANset uses

| Call | Shape (vendor) | SANset |
|---|---|---|
| `GET /univmax/rest/v1/systems/{id}/performance-categories` | `{"performance_categories":[{"id":"StorageGroup","metrics":[...]}]}` (PyU4V `get_performance_categories_list`) | not used |
| `GET /univmax/rest/v1/systems/{id}/performance-categories/{cat}` | `{"id","resource_type":"performance-categories","system","metric_instances":[{"id","metrics":[{"Timestamp":<epoch ms>,...}]}]}` (gopowermax `StorageGroupPerfCategoryResult`). Latest diagnostic (5-minute) interval; KPI metrics unless `metric_type=All`. gopowermax asks it with no parameters (KPI). | every cycle per category |
| `POST /univmax/restapi/performance/Volume/metrics` | body `{systemId, volumeStartRange, volumeEndRange` or `commaSeparatedStorageGroupList, startDate, endDate (epoch ms), dataFormat:"Average"/"Maximum", metrics}`. Answer: iterator `{"id","count","maxPageSize","expirationTime","resultList":{"from","to","result":[{"volumeId","storageGroups","volumeResult":[{"timestamp",<metrics>}]}]}}` — **nested per device** (gopowermax `VolumeResult`, read so by csm-metrics-powermax). Max 60 minutes; up to 10,000 volumes or 100 storage groups per call (PyU4V docstring). "Maximum" needs real-time registration. | device metrics (ranged) and the LUN page's live chart |
| `GET /univmax/restapi/performance/Array/registration/{id}` | `{"isRegistered": bool}` (versionless: PyU4V `_build_uri` drops the version for `performance`) | asked only when an array's numbers are refused or empty |
| `GET /univmax/restapi/performance/Array/registrationdetails/{id}` | `{"registrationDetailsInfo":[{"symmetrixId","realtime":bool,"diagnostic":bool,...}]}` | same (diagnostic = the 5-minute data SANset reads) |

Errors: gopowermax `checkResponse` treats any non-2xx as an error with the JSON body `{"message": "..."}`
(`ParseJSONError`); its mock answers 408 for an induced category failure. PyU4V raises on non-2xx with the body text.

## Metric names (PyU4V performance_category_map, identical in 9.2.1.6 and 10.2.0.2)

| Category | all / KPI | SANset reads | Notes |
|---|---|---|---|
| StorageGroup | 134 / 26 | HostIOs, HostReads, HostWrites, HostMBs, ResponseTime, Read/WriteResponseTime, HostIOLimitPercentTimeExceeded (KPI); AllocatedCapacity (All only) | `TotalCapacity` is not a StorageGroup metric |
| FEPort | 13 / 12 | PercentBusy, **IOs, MBs** | FEPort has **no HostIOs/HostMBs** (was a bug) |
| FEDirector | 91 / 11 | PercentBusy, QueueDepthUtilization, HostIOs, HostMBs | all KPI |
| SRP | 28 / 5 | ResponseTime, HostIOs, HostMBs | all KPI |
| Array | 88 / 38 | PercentCacheWP, WPCount (KPI) | also SystemWPEvents, SystemMaxWPLimit |
| RDFS | 85 / 22 | ResponseTime (also RDFS_WriteResponseTime, WriteResponseTime) | no AvgIOServiceTime |
| RDFA | 51 / 8 | TimeSinceLastSwitch (All), **LastCycleDuration** (not DurationOfLastCycle), AvgCycleTime (KPI) | SANset reads both spellings |
| Volume (classic) | from the server | gopowermax/CSM ask MBRead, MBWritten, Reads, Writes, ReadResponseTime, WriteResponseTime, IoRate | SANset also asks ResponseTime and HostMBs: not confirmed by vendor code (question below) |

Units: response times in milliseconds, MB/s, PercentBusy and PercentCacheWP 0-100, timestamps epoch milliseconds
(interval end). PyU4V `recency` default 7 minutes: a diagnostic timestamp older than that is "not current".

## Bugs found from this (round 3)
1. Volume/metrics nested `volumeResult`: SANset read only flat rows: no per-device numbers, LUN page chart empty, no error.
2. FEPort `IOs`/`MBs`: port traffic never stored.
3. StorageGroup newest interval with `metric_type=All` timing out on a big array: partial every cycle for ever.
   Now the key asks KPI only (26 metrics) for a day.
4. Array not registered for performance: answers empty, cycle looked clean. Now registration is read and said.
5. Numeric instance ids (RDF group numbers) failed the whole category answer.

## Inside the array: names verified for the slow-VM diagnosis (2026-12-10)

Source read (read only, never run): PyU4V 10.5.0.1 (PyPI sdist), `PyU4V/utils/performance_category_map.py`.
"KPI" = in `metrics_kpi` (always answered); "All" = only in `metrics_all` (answered with `metric_type=All`, which the
collector asks by default; a slow array read KPI-only lacks them). Collector: `internal/sources/unisphere/deep.go`.

| Category | Name (KPI / All) | Stored as | Used for |
|---|---|---|---|
| StorageGroup | `PercentReadHit` (All); else `HostReadHits` (All) / `HostReads` (KPI) | `sanset_powermax_storage_group_read_hit_percent` | reads missing the cache |
| StorageGroup | `ReadMissResponseTime` (All) | `..._read_miss_response_time` | time a miss takes from the drives |
| StorageGroup | `AvgQOSDelayPerIO` (KPI) | `..._qos_delay_per_io` | time the host I/O limit adds |
| StorageGroup | `AvgWritePacedDelay` (KPI) | `..._write_paced_delay` | SRDF/A write pacing |
| StorageGroup | `WPCount` (KPI), `MaxWPThreshold` (All) | `..._wp_count`, `..._max_wp_threshold` | group at its write-pending limit |
| StorageGroup | `VAAIXCopyMB` (All) | `..._xcopy_mb` | Storage vMotion, clones (unit assumed MB/s: to confirm on site) |
| StorageGroup | `PercentCompressedTracks` (All) | `..._compressed_percent` | shown with read misses |
| Array | `SystemWPEvents` (KPI), `DeviceWPEvents` (All), `SystemMaxWPLimit` (KPI) | `sanset_powermax_array_system_wp_events`, `..._device_wp_events`, `..._system_max_wp_limit` | write-pending limit hits; WPCount of the limit (limit assumed in slots like WPCount: used only when over 1,000) |
| FEPort | `AvgIOSize` (KPI) | `sanset_powermax_fe_port_avg_io_size` | shown per port |
| BEDirector (new call) | `PercentBusy`, `Reqs`, `IOs` (KPI), `CompressedReqs` (All) | `sanset_powermax_be_director_percent_busy`, `..._reqs`, `..._compressed_reqs` | back end saturated, compression load |
| DiskGroup (new call) | `ResponseTime`, `ReadResponseTime`, `PercentBusy` (KPI) | `sanset_powermax_disk_group_*` | drives slow |
| RDFDirector (new call, arrays with SRDF/S or Metro) | `PercentBusy`, `AvgIOServiceTime` (KPI) | `sanset_powermax_rdf_director_percent_busy`, `..._io_service_time` | SRDF/S waiting on its directors |

Real but not read: `RDFPort` `PercentBusy` (a further call per array; the RDF directors carry the signal),
FEDirector `AvgReadMissResponseTime` / `DeviceWPEvents` / `SlotCollisions` (All; the group numbers say the same
per group), StorageGroup `BEDiskReadResponseTime`, `Skew`, the response-time buckets. No SnapVX performance
metric exists in any category (only capacities: Array `SnapCapTB`, SRP `PercentSnapshotSaved`), so snapshot cost
is not a cause, only the snapshot count is shown. Not found in any category: a per-group "compressed read misses"
number (compression load is read on the back-end directors instead).
