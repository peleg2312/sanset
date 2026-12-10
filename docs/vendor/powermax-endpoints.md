# PowerMax through Unisphere: every read, every version (sweep of 2026-12-10)

Rule: SANset reads each thing the first way below; when the answer is "not on this version" it tries the next, and
remembers per server (and array) which one worked for an hour (`Client.learn`). "Not on this version" = 404, 405, 501,
303 (with or without Location), any redirect, or a 2xx that is not JSON. A 400 on an optional select drops the refused
fields (named in the text, else all optional ones) and asks again (`selectList`). A refused optional read never fails the
source: it is said once in plain words (Settings > Sources, probe) and the last good copy is kept.
No read is refused by version number any more (it used to refuse everything under 10.1).

Sources: PyU4V 10.5 (unpacked at /home/claude/vend/pyu4v), PyU4V 9.2.1.6 / 10.x as in powermax-inventory.md,
gopowermax v2.15.0, earlier site captures (`unisphere-303-paths`).

| Read | 1st way | then | Remembered as | Code |
|---|---|---|---|---|
| Version | GET /univmax/restapi/version; `api_version` text or number, else highest of `supported_api_versions`, else from the text (T10.1 -> 101), else 101 | - | - | `Version.APIVer`, `UnmarshalJSON` |
| Array list | /{ver}/sloprovisioning/symmetrix `symmetrixId` | /{ver}/system/symmetrix (PyU4V `get_array_list`), each under every supported REST version | `arrays-<family>|<ver>` | `ArraysAny` |
| Array detail (local, model, ucode) | /sloprovisioning/symmetrix/{id} | /system/symmetrix/{id} (PyU4V `common.get_array`) | `array-detail-slo` | `arrayDetail` |
| Devices | enhanced /systems/{id}/volumes (select, paged) | select dropped field by field, then metadata, then none; missing path or 400 without select: classic list /sloprovisioning/.../volume (iterator, `volumeId`) + GET .../volume/{id} per device (wwn, effective_wwn, cap_gb, allocated_percent, storageGroupId), at most 4000 details per array per pass, 6 h detail cache; devices without a detail get the derived NAA | `<array>|volumes-enhanced-missing` | `Volumes`, `volumesClassic` |
| Storage groups (ids + data reduction) | enhanced /storage-groups with reduction select (`selectList`) | plain id select; missing path: classic /sloprovisioning/.../storagegroup `storageGroupId` (no reduction numbers) | `<array>|storage-groups-enhanced-missing` | `StorageGroups` |
| Front-end ports | enhanced /ports | classic port list, then system director list + per-port details (system first on 10.x, sloprovisioning on 9.x) | `ports-*` | done earlier today |
| Masking views, port groups, hosts, host groups | enhanced lists (select dropped when refused) | missing path (any kind), 400 or 500: classic maskingview / portgroup / host / hostgroup, one GET each, cached | `<array>|masking-enhanced-missing` | `Masking` |
| Initiator ids | `10000090fa123456`, `10:00:...`, `FA-1D:4:10000090fa123456` -> last 16 hex digits; iqn / nqn / eui / naa names are not WWPNs and are skipped | | | `initiatorWWPN` |
| SRP capacity | /sloprovisioning/.../srp, /srp/{id} (`srp_capacity`: usable_total_tb, usable_used_tb, subscribed_total_tb; or `*_cap_gb`) | none found in vendor code; a failure keeps last hour's | | `SRPs` |
| Replication | /replication/... | sloprovisioning storagegroup list, 500 fallbacks (earlier today) | | `Replication` |
| Performance registration | /performance/Array/registrationdetails/{id} `diagnostic` | /performance/Array/registration/{id} `isRegistered` | | `PerfRegistration` |
| Performance numbers | enhanced /systems/{id}/performance-categories/{cat} (`metric_type=All`, else without) | missing path (and no enhanced performance read worked before on this server): classic `POST /performance/{cat}/keys` + `/metrics` per instance (StorageGroup, FEDirector, FEPort, SRP, Array), at most 250 per category per read, rotating; RDFA and RDFS have no classic reading and are skipped with a plain line | `<array>|perf-enhanced-missing` | `categoryAsk`, `categoryClassic` |
| Device numbers | POST /performance/Volume/metrics (`systemId`; ranged, iterator pages) | - (same on every version) | | `DeviceRangeMetrics` |

Classic performance request bodies (PyU4V performance.py + performance_constants.py): `symmetrixId` (Volume uses `systemId`),
`storageGroupId` | `directorId` | `directorId`+`portId` | `srpId`, `dataFormat` "Average", `startDate`/`endDate` epoch ms,
`metrics` list; keys answers `storageGroupInfo`, `feDirectorInfo`, `fePortInfo`, `srpInfo`, `arrayInfo`; metric names are the
same as the enhanced ones (powermax-performance.md). Timestamps are epoch ms, stored as the source time.

## Not verified on a live Unisphere (needs a site capture)
- Classic `volume/{id}` field names (`wwn`, `effective_wwn`, `allocated_percent`, `storageGroupId`): from gopowermax
  `types/v100/volume.go` and PyU4V volumes docs, not a capture.
- Classic performance keys/metrics answer shapes on 9.2/10.0: from PyU4V, not a capture.
- Whether a real 10.0 has the enhanced API: both ways are tried on it, nothing assumed.
- Exact text Unisphere gives for a refused select field.
