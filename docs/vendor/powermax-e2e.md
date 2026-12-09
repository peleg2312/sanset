# PowerMax end to end: which Unisphere call feeds which page, and what each page shows when that call fails

Round 3 of the real-site bug hunt. This doc covers what happens AFTER the Unisphere read: inventory file, topology, API, pages.
The Unisphere calls and their versions are in docs/vendor/ (the pmax-inv and pmax-perf notes) and docs/sources.md.
The tests are `internal/api/pmaxe2e_test.go` (`TestPmaxE2E*`). They run the sansim estate through the real kuparashit loader,
the MDS and Unisphere collectors, `topology.Build` and the API handlers.

Vendor source read: `github.com/dell/gopowermax/v2@v2.15.0`. `types/v100/types.go` `Error{message, httpStatusCode, errorCode}`
is the error body every Unisphere REST error carries. The mock's messages, such as "Storage Group ... cannot be found",
"Port not found" and "Symmetrix not found", are the texts sansim now sends.

## Where each page gets its data

| Page / answer | Unisphere call (hourly inventory unless noted) | Saved as | If the call fails or returns nothing |
|---|---|---|---|
| Device rows, NAA, size, SGs (LUN page, LUN list, VM path "Array/Device") | `GET /univmax/rest/v1/systems/{id}/volumes?select=...` | `powermax-<src>.json` `arrays[].volumes` -> `pmax_volumes`, `pmax_vol_sgs` | Last good inventory kept (`array_inventory_kept`). An array never read has no devices: its LUNs show no PowerMax part, and the delete check lists "replication (array not polled)" under Missing. |
| NAA when the answer has no WWN | (derived: `naa.60000970` + serial + `53` + device id hex) | `naa_from: derived` | The device still links to ESXi. The probe line names the field set. |
| Storage groups, data reduction | `GET .../systems/{id}/storage-groups` | `sgIDs`, `sanset_powermax_sg_*` | Same as the device rows (core stage). |
| Masking ("can I remove": non-VMware hosts) | `.../masking-views`, `.../port-groups`, `.../hosts`, `.../host-groups` (classic fallback) | `arrays[].masking` -> `pmax_mviews`, `pmax_pg_ports`, `pmax_ig_wwpns`, `pmax_masking_read` | No `pmax_masking_read` row, so the delete check keeps "non-VMware hosts in masking views" under Missing. |
| FE ports on the SAN path, array page ports, what-if array/director/port | `GET .../systems/{id}/ports`, else classic `sloprovisioning/symmetrix/{id}/port` + one per port | `arrays[].ports` -> `pmax_ports` | **Fixed here:** see "Ports not listed" below. |
| SRDF pairs and SnapVX (delete guard, Reclaim, Protection, Replication page) | classic `replication/symmetrix/{id}/rdf_group[/n]`, `/storagegroup[/sg[/rdf_group[/n]]]` | `sanset_powermax_srdf_state`, `_sg_snapshots`, `_rdf_group_devices` (re-emitted every 5 min) and **new** `sanset_powermax_replication_read{array}` | **Fixed here:** see "Replication refused" below. |
| Capacity (array page pools, Capacity page) | classic `sloprovisioning/symmetrix/{id}/srp[/SRP_1]` | `sanset_powermax_srp_*_bytes` | Last hour's numbers kept. An array never read has Total 0, and the page shows "not known". |
| Latency, IOPS, busy (array page units, directors, ports, VM hops) | 5-minute `performance-categories/{StorageGroup,FEDirector,FEPort,Array}` | `sanset_powermax_storage_group_*`, `_fe_director_*`, `_fe_port_*` | **Fixed here:** see "Performance refused" below. |
| Per-device numbers (LUN page, PR 251) | 5-minute ranged `performance/Volume/metrics` (`unisphere.device_metrics: true`) | `sanset_powermax_device_*` | `sanset_powermax_device_missing{array}`. On-demand reads need `api.collector_url`. |

## What each degraded state shows now

| State (sansim mode) | Before | Now |
|---|---|---|
| Replication refused on one array (`unisphere-repl-refused`, 403 + vendor error body) | The other arrays' SRDF series made the API treat all of SRDF as read. A device in an SRDF R1 group got "Checked: SRDF per storage group" and no SRDF hold, so a device with no datastore was told "unmask first, then delete". Reclaim could mark it safe. Protection listed its SRDF groups (SG_CL-001 in sim) as **unprotected**. Only a WARN log line recorded the failure. | The collector emits `sanset_powermax_replication_read{array}` (1 when the last read is under 150 min old, else 0) and reports `kind="replication_unread"`. The LUN page lists "SRDF and SnapVX (Unisphere did not answer ... array X)" under Missing, and a weak verdict becomes "check first". Reclaim marks the device not safe ("SRDF and SnapVX not checked"). Protection skips the array's groups and PVs and names the array under Not checked. Probe prints "array X: SRDF and SnapVX not read (...)". |
| Ports not listed (`unisphere-ports-none`; also a port list answering only iSCSI, or classic 404) | Array page: `FEPorts: []`, directors with `Ports: 0`, no reason. VM SAN path: zoned PowerMax targets with `Array: ""` and `FEPort: ""`. What-if "director 1D": 404 "unknown director". | Array page: a "Partly read" line names the array, the ports are listed from their FEPort numbers (busy %, no WWPN), and the directors count them. VM path: each such target has a `Note` that says why it has no FA port. What-if: "cannot judge director ...: Unisphere did not list its front-end ports (see Settings > Sources)". |
| Performance refused or not pulled (`unisphere-perf-refused`, 400 "not registered for performance") | Array page: `Measured 0`, `Slow 0`, `Busy null`, `Errors []`, so it read as a quiet, healthy array. | Array page: "No performance numbers for array X in the last 15 minutes ... unknown, not zero". The list row is marked `Uncertain`, so its score shows "?". |
| Array offline (`unisphere-array-503`), never read | The array is not on the Arrays list. Its LUNs have no PowerMax part. | Unchanged. The delete check already lists "replication (array not polled)", and the Sources page shows the partial cycle. |

## Gaps still open (not fixed here)
- `Replication.Failed > 0`: some replicated storage groups' details were not read, but the array still counts as read. A device in one
  of those groups gets no SRDF hold. It needs per-group "unread" state: a `sanset_powermax_replication_unread_sgs` list, or
  `srdf_state` with state "unknown".
- Settings > Sources "Why" comes only from timestamps and progress (`classify` in internal/api/sources.go). The
  `sanset_source_problems_total{kind}` counters (`replication_unread`, `fe_ports_none`, `array_perf_refused`, ...) are logged but not shown
  there. The hunt3/conn thread owns the Sources page.
- The per-device LUN-page numbers need `api.collector_url` for on-demand reads. Without it the LUN page's device-latency answers 502
  "on-demand reads need api.collector_url" (this is labelled).
