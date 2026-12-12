# Source versions: Aria Operations, Kubernetes/OpenShift, CSI volume handles

What the vendors publish (and what their open source code does), per version, and where SANset's code
disagrees. Read-only research; no Go code changed. Checked 2026-12 against Broadcom developer docs
(suite-api 8.6, 8.10, VCF Operations 9.0), the vSphere metrics page of Aria Operations 8.18,
Kubernetes API docs, and the sources of dell/csi-powermax, dell/csi-powerflex and NetApp/trident (main branches).
"Unverified" marks what could not be read from a vendor page or source and comes from memory of the products.

## 1. Aria Operations / vROps 8.6 - 8.18 and VCF Operations 9

### Token (`POST /suite-api/api/auth/token/acquire`)
- Request: `{"username","password","authSource"?}` (authSource optional, the name of the authentication source;
  needed for AD/LDAP users).
- 200 answer: `token` (string), `validity` (int64, **absolute expiry in epoch milliseconds**, not a duration),
  `expiresAt` (human-readable string, optional), `roles` (array, optional).
- 401 is the only documented error: "Authentication failed", no schema. Bad password, locked user and an LDAP user
  sent without authSource are all 401 (a Broadcom KB "We apologize. You are not authorized for the request" is the
  text seen for a failed token). Error body shape (unverified): JSON with `message`, `httpStatusCode`,
  `apiErrorCode`, `moreInformation`. Do not parse; keep the body as text.
- Lifetime: VCF Operations 9.0 doc says the token is extended after each call and set to 6 hours from the last
  call (sliding). 8.x: same sliding behaviour (unverified), default session 6 h.
- Header: the 8.6/8.10 spec names the scheme `vRealizeOpsToken`; `OpsToken` is the same token accepted under the
  other name (Broadcom KB/blog use it). VCF Operations 9.0 doc leaves the scheme unnamed. Sending either works on 8.x
  (unverified for 8.6-8.13 with `OpsToken`).
- Release: `POST /suite-api/api/auth/token/release`.

### Resources (`GET /suite-api/api/resources`)
- Paging: `page` (0-based), `pageSize`; no default or maximum documented. Answer has `pageInfo`
  {`page`,`pageSize`,`sortBy`,`sortOrder`,`totalCount`}, `links`, `resourceList`. Answer may cap pageSize silently
  (unverified); page until empty.
- `resourceList[].resourceStatusStates[]`: `adapterInstanceId`, `resourceState`, `resourceStatus`, `statusMessage`.
- `resourceStatus` values: NONE, ERROR, UNKNOWN, DOWN, DATA_RECEIVING, OLD_DATA_RECEIVING, NO_DATA_RECEIVING,
  NO_PARENT_MONITORING, COLLECTOR_DOWN.
- `resourceState` values: STOPPED, STARTING, STARTED, STOPPING, UPDATING, FAILED, MAINTAINED, MAINTAINED_MANUAL,
  REMOVING, NOT_EXISTING, NONE, UNKNOWN. **NOT_EXISTING belongs to resourceState, not resourceStatus.**
- No deprecation notice on this endpoint in the 8.10 or 9.0 specs.

### Stats (`POST /suite-api/api/resources/stats/query`)
- Body (all optional): `resourceId[]`, `statKey[]`, `begin`, `end` (epoch ms; begin defaults to end - 24 h),
  `rollUpType` (SUM AVG MIN MAX NONE LATEST COUNT), `intervalType` (SECONDS MINUTES HOURS DAYS WEEKS MONTHS YEARS),
  `intervalQuantifier`, `currentOnly`, `dt`, `metrics`, `latestMaxSamples` (not with rollUpType),
  `wrapStatValues`.
- Answer 200 only documented: `values[]` = {`resourceId`, `stats`:{`stat`:[{`statKey`:{`key`}, `timestamps[]` (ms
  ints), `data[]` (numbers), `values[]`/`statValues[]` (strings), `rollUpType`, `intervalUnit`, ...}]}}.
  The published schema calls the container `stats`; real answers (and older docs) use `stat-list`. Both exist.
- No 429 or rate limit is documented for suite-api. Overload shows as 5xx/timeouts or a 503 from the node; no
  Retry-After documented. (Search found only Broadcom KBs about Aria calling other products at 429.)

### Stat keys and units (vSphere adapter, 8.18 metrics page)
- `virtualDisk|totalReadLatency_average`, `totalWriteLatency_average`: latency, ms (vSphere counter unit; page does
  not state it).
- `virtualDisk|numberReadAveraged_average`, `numberWriteAveraged_average`: IOPS. `commandsAveraged_average`: total.
- `virtualDisk|read_average`, `write_average`: KBps (vSphere counter unit; page does not state it).
- `virtualDisk|vDiskOIO`: outstanding IO count. `readOIO_latest`, `writeOIO_latest` also exist.
- `virtualDisk|readLatencyUS_latest`, `writeLatencyUS_latest`: microseconds, latest value.
- **No `virtualDisk|readLatency_peak` / `writeLatency_peak` key is documented.** Peak latency keys exist only
  under `datastore` (`maxTotalLatency_latest`, `totalLatency_max`) and `disk` (`maxTotalLatency_latest`).
- `cpu|readyPct`: percent.
- `cpu|usage_average`: percent of the VM's configured vCPUs (the VM page's CPU chart, `sanset_vm_cpu_usage_pct`).

### VCF Operations 9 differences
- Same token endpoint and body; sliding 6 h. Auth scheme not named in the doc page. Spec lives under
  `developer.broadcom.com/xapis/vcf-operations-api/9.0/suite-api/`.
- VCF 9 raises API request rates internally (Broadcom KB 438189); no new client limit documented.

## 2. Kubernetes / OpenShift 4.x API

- List paging: `limit` + `continue`. Answer `metadata.continue` (empty on the last page), `metadata.resourceVersion`,
  `metadata.remainingItemCount` (only when no field/label selector; optional, may be absent).
- Expired continue: `410 Gone`, `Status` with `reason: "Expired"` and `metadata.continue` holding a token to
  resume from a fresh list at the same position (client-go ListPager uses it, else restarts the list).
  Token lifetime follows etcd compaction, about 5 minutes (default compaction interval 5 min).
- API Priority and Fairness: `429 Too Many Requests` with `Retry-After` (seconds, normally 1) and headers
  `X-Kubernetes-PF-FlowSchema-UID`, `X-Kubernetes-PF-PriorityLevel-UID`. Body is a `Status` with
  `reason: "TooManyRequests"`, `details.retryAfterSeconds`.
- Status object for errors: `{"kind":"Status","apiVersion":"v1","metadata":{},"status":"Failure","message":...,
  "reason":"Unauthorized"|"Forbidden","code":401|403}`. 403 message names user, verb, resource.
  Unauthorized has no `details`.
- OpenShift OAuth challenging-client flow (for password login, not used by SANset): GET
  `/.well-known/oauth-authorization-server` -> `authorization_endpoint`; GET it with `X-CSRF-Token: 1` and
  `Authorization: Basic`, client_id `openshift-challenging-client`, `response_type=token`; answer 302 whose
  `Location` fragment carries `access_token`, `expires_in` (default 86400 s, 24 h), `token_type=Bearer`.
  OAuth access tokens: 24 h default (`accessTokenMaxAgeSeconds`). Bound service account tokens
  (`oc create token`): 1 h default. Legacy Secret service account tokens: no expiry.

## 3. CSI volume handles

### Dell csi-powermax (controller.go `parseCsiID`)
- Block: `csi-<clusterPrefix>-<volPrefix?>-<name>-<symID 12 digits>-<devID 5 hex>`; split on `-`, device id is the
  last element, array id the one before. Prefix `csi-` + cluster prefix + name (name shortened to fit 64 chars).
- Metro / SRDF: array and device elements carry `local:remote` each: `...-<symL>:<symR>-<devL>:<devR>`; both parts
  of the device element must exist (the source rejects the id otherwise).
- NFS (fs): `csi-<...>-<symID>-<fsUUID>` where the last 5 `-` pieces form the file system UUID (array id is the 6th
  from the end). No block device.
- NVMe/TCP variants use the same handle.

### Dell csi-powerflex (service.go)
- Block: `<systemID>-<volumeID>` (`getCSIVolume`). Legacy drivers: bare `<volumeID>`.
- NFS: `<systemID>/<fsID>`.
- `getVolumeIDFromCsiVolumeID`: last `-` piece (whole id when no `-`). `getSystemIDFromCsiVolumeID`: the part before
  `-` or `/` (only when exactly 2 pieces), looked up as a system **name** first and mapped to its id; else the raw
  prefix. A system name with `-` therefore makes more than 2 pieces and the system id is `""`.
- ids are 16 hex digits in practice (volume id 16 hex, system id 16 hex).

### NetApp Trident (frontend/csi/controller_server.go, ontap drivers)
- `volumeHandle` = the Trident volume name (`pvc-<uid>`). `volumeAttributes`: `backendUUID`, `name`, `internalName`,
  `protocol` (`block`, `file`), `internalID` (only when set, e.g. `/svm/<svm>/flexvol/<name>`).
- `ontap-san`: `internalName` = FlexVol name (`<storagePrefix>_<pvc name with - as _>`), LUN path `/vol/<internalName>/lun0`.
- `ontap-san-economy`: `internalName` = **LUN name** inside a shared FlexVol `trident_lun_pool_<prefix>_<random>`;
  path `/vol/<pool>/<internalName>`. The pool FlexVol is in `internalID` / the backend, not in `internalName`.
- `ontap-san` with NVMe (`protocol` block, backend `sanType: nvme`): `internalName` = FlexVol, namespace under
  `/vol/<internalName>/namespace0`-style path (`createNamespacePath`).
- Storage prefix comes from the backend config (`storagePrefix`, default `trident`), not in volumeAttributes.

## 4. Mismatches with code

| # | Where | Docs say | Code does |
|---|---|---|---|
| 1 | internal/config/config.go:566-567, internal/sources/aria/collector.go:660-661 | `virtualDisk|readLatency_peak` and `writeLatency_peak` are not metric keys of the vSphere adapter (8.18 metrics page); peak keys exist only for datastore/disk. | Asks for them by default and names `sanset_vm_{read,write}_latency_peak_ms`. They return no values (docs/probe-results.md already calls them least certain). Candidates: `readLatencyUS_latest`/`writeLatencyUS_latest` (microseconds, latest). |
| 2 | internal/sources/aria/aria.go:248-258 (listResource.resource) | `NOT_EXISTING` is a `resourceState` value; `resourceStatus` has none of it. | Accepts NOT_EXISTING in either field (a harmless superset). Gone is `resourceState==NOT_EXISTING` for all adapters only; other states (STOPPED, REMOVING) are not treated as gone. |
| 3 | internal/sources/aria/aria.go:165-186 (Login) | Answer has `validity` (absolute epoch ms) and `expiresAt`; sliding 6 h. | Reads only `token`; expiry never tracked, relies on 401 + relogin. Works, but an idle token older than 6 h costs one 401 per cycle start. |
| 4 | internal/sources/aria/aria.go:43-45 | Spec (8.6, 8.10) names `vRealizeOpsToken`; 9.0 names none. Comment says `OpsToken` is "8.14+". | Tries `OpsToken` first, then `vRealizeOpsToken` on a first 401. The 8.14+ claim is unverified; both schemes were seen accepted on 8.x. Harmless: costs one extra 401 on the first call if wrong. |
| 5 | internal/sources/aria/aria.go:455-460 (statsQuery) | Optional `currentOnly`, `latestMaxSamples`; `end` default now, `begin` default end-24h. | Always sends begin/end/rollUp/interval; fine. Does not send `currentOnly` (would skip powered-off VMs). No mismatch in the answer: `stat-list`/`stats`, `timestamps` ms, `data` numbers all read. |
| 6 | internal/sources/ocp/ocp.go:186-188 (goneContinue), 218-232 | 410 Status has `reason: Expired` and `metadata.continue`. | Regex on the body text, resumes with the token; matches. Does not use `remainingItemCount` (fine). The regex would also match a `continue` text elsewhere in the body, harmless. |
| 7 | internal/sources/ocp (no file) | 429 from APF carries `Retry-After` and `X-Kubernetes-PF-*` headers. | Generic httpx handles Retry-After and slows the source (internal/httpx/client.go:341-355); the PF headers are not read or logged (would name the flow schema in the problems list). Minor. |
| 8 | internal/sources/ocp/ocp.go:367 (Resolve, Trident) | `ontap-san-economy`: `internalName` is the LUN name, the FlexVol is the shared `trident_lun_pool_*`. | Stores `attrs["internalName"]` as `ONTAPVolume` (the FlexVol) for every Trident PV. For economy PVs the FlexVol lookup fails or matches nothing; internal/topology/ocp.go:61 (pvLinked) then shows block PVs as unlinked. Should take `internalID` or the economy pool when internalName does not match a FlexVol. |
| 9 | internal/sources/ocp/ocp.go:351 (pmaxHandle) | PowerMax NFS handle ends with `<symID>-<fs UUID>`; metro device element `devL:devR` must have both parts. | The regex does not match NFS handles (correct, no device) but they then show a handle with no device and no "NFS" backend. Metro: accepts an empty remote device (`(:xxxxx)?` and `(...)?` after colon), docs reject it; harmless leniency. |
| 10 | internal/sources/ocp/ocp.go:353-358 (pflexHandle) | NFS handle is `<systemID>/<fsID>`; a system name containing `-` yields no system id in the driver. | Regex needs 16 hex at the end after `-`, so `/` NFS handles are not matched (fine, no block device); a named system with `-` is matched as `(.+)-` and left out by pflexSystemID (fine, volume matched by id alone). No real mismatch. |
| 11 | internal/sources/ocp (no OAuth) | OpenShift password login uses the challenging-client flow (302 fragment, tokens 24 h). | Not implemented; bearer token only. Correct for the design; the token note (token.go) says bound tokens last 1 h, matches. |

## 5. Unisphere for PowerMax 10.5 (added 2026-12-10)

- Version answer `V10.5.x` (api_version `105`); SANset's `Version105()` turns on two reads per array:
  the bulk performance call and the FPIN list. 10.1-10.4 keep one call per category.
- Published: bulk REST for performance metrics in one filter-driven request (up to 14x faster), FPIN
  events in REST, OpenTelemetry export. Not published where SANset could read it: the bulk path and
  answer, the FPIN path and fields. Both are assumed and detected at run time, with a per-call
  fallback. Details, links and assumptions: docs/powermax-105.md.
