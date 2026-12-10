# Aria / vRealize / VCF Operations: endpoints SANset reads, by version

Supported: vRealize Operations 8.x, Aria Operations 8.12-8.18, VCF Operations 9.x. Code: `internal/sources/aria`
(`alternatives.go` holds the alternatives and the per-server memory). Sim faults: `aria-list-no-get`, `aria-list-html`,
`aria-no-version`, plus the earlier `aria-*` modes.

"Not here" = 404, 405, 501, 303 with no Location (or any redirect not followed), or a 2xx HTML/non-JSON page (a
load balancer's login page). 400 on the list also tries the next way. What worked is kept per server for one hour; a
failure of the kept way forgets it at once. A refused optional read never fails the source.

| Read | Primary | Alternatives, in order | Confirmed by |
|---|---|---|---|
| Release (log only) | `GET /suite-api/api/versions/current` (`releaseName`, `major`, `minor`) | none; failure ignored | Aria docs, unconfirmed on site |
| Token | `POST /suite-api/api/auth/token/acquire` `{username,password,authSource?}` -> `{token}` | none (a refused password is held 30 min, AD lockout) | VMware aria-ops integration SDK 1.1.0 (PyPI `vmware-aria-operations-integration-sdk-lib`, `suite_api_client.py`) |
| Auth header | `Authorization: OpsToken <t>`, on 401 `vRealizeOpsToken <t>`, kept | token re-acquired on a later 401 | SDK uses `vRealizeOpsToken` (all 8.x); `OpsToken` 8.14+/9.x: docs, unconfirmed |
| Token release | `POST .../auth/token/release` | none | |
| Resource list (VM, adapter instance) | `GET /api/resources?adapterKind=VMWARE&resourceKind=K&page&pageSize` | `POST /api/resources/query` body `{adapterKind:[VMWARE],resourceKind:[K]}` with page/pageSize in the query; then `GET` with resourceKind only | POST + `pageInfo.totalCount` + `resourceList`: SDK (`getMatchingResourcesUsingPOST`) |
| VM identifiers | `resourceKey.resourceIdentifiers` `VMEntityVCID`, `VMEntityObjectID`, `VMEntityName`; adapter instance `VCURL`, `VMEntityVCID` | VCID fallbacks by kuparashit name (`vcfallback.go`) | site 2026-12-10 |
| Stats | `POST /api/resources/stats/query` `{resourceId,statKey,begin,end,rollUpType:AVG,intervalType:MINUTES,intervalQuantifier:5,metrics:true}`; answer `values[].stat-list.stat` or `.stats.stat` | on 400 naming `metrics`: asked again without it (kept 1 h); batch split on 400/404/422/500 | answer shapes: site; `metrics` field: unconfirmed |
| Stat key missing | configured key | `virtualDisk:Aggregate of all instances|<stat>` found via `GET /api/resources/{id}/statkeys` (`keyalias.go`) | site 2026-12-10 |

Answers are always requested as JSON (`Accept: application/json`); an XML or HTML answer is reported as "not JSON", never decoded as data.

## Stat keys for the slow-VM diagnosis (checked 2026-12-10 against VMware docs)

| Key | Object | Use | Source |
|---|---|---|---|
| `virtualDisk|totalReadLatency_average`, `virtualDisk|totalWriteLatency_average`, `virtualDisk|vDiskOIO` | VM (aggregate of its virtual disks) | VM latency, outstanding I/O | Aria Operations 8.18 docs, Virtual Machine metrics |
| `virtualDisk:<scsi_controller>|...` (Read/Write Latency, IOPS) | VM, per virtual disk | not read: listed under "Disabled Instanced Metrics" (no data by default); no key maps a virtual disk to its datastore or RDM | same page |
| `storageAdapter|totalReadLatency_average`, `totalWriteLatency_average`, `queueLatency_average`, `commandsAveraged_average`, `outstandingIOs_average`, `queueDepth_average` | ESXi host, instanced per `vmhbaN` | per-HBA latency (`sanset_esx_hba_*`) | Aria Operations 8.12 docs, Host System metrics; instanced storage adapter metrics are off by default |
| `disk|deviceLatency_average`, `kernelLatency_average`, `queueLatency_average`, `totalLatency_average`, `maxQueueDepth_average`, `commandsAveraged_average` | ESXi host, instanced per device (`disk:<naa>`) | DAVG, KAVG, QAVG, total, queue depth (`sanset_esx_lun_*`; queue depth hourly) | same page; instanced disk metrics are off by default |

The instance spelling (`storageAdapter:vmhba2|...`, `disk:naa.…|...`) is not in the docs; SANset learns the keys from one
host's stat key list every hour (`hosts.go`, `hostqdepth.go`) and `sanset probe` shows what was found
("aria HBA metrics", "aria per-LUN DAVG/KAVG", "aria LUN queue depth"). To confirm on site.

## Stays unconfirmed (needs a site capture)
- `/versions/current` body fields and whether it needs a token on 8.x.
- Path prefix on VCF Operations 9.x (assumed unchanged `/suite-api`), and `authSource` names there (vIDB/SSO sources).
- Whether 8.x accepts `OpsToken` (before 8.14), and the exact 9.x header.
- `metrics` is not a field in the public StatQuery docs we could check offline; harmless if ignored.
- Stat key names that differ by version beyond the aggregate form (`virtualDisk|totalLatency` vs `totalReadLatency_average`): not aliased, since they are different counters; empty keys are reported per key.
- Token acquire answered as XML when Accept is dropped by a proxy: not decoded.
