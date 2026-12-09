# PowerMax inventory through Unisphere: what the vendor's own code says

Sources read (read only, never run), 2026-12-09:
- `github.com/dell/gopowermax/v2@v2.15.0` (Dell's Go client, used by csi-powermax): `sloprovisioning.go`,
  `system.go`, `types/v100/{volume.go,types.go,masking_view.go}`, `mock/mock.go`. Also `@v2.0.0` for history.
- `github.com/dell/csi-powermax/v2@v2.19.0` (who calls what).
- PyU4V (Dell's Python client) `9.2.1.6`, `10.1.0.2`, `10.2.0.2`, `10.3.0.0`: `PyU4V/volumes.py`, `enhanced_api.py`,
  `common.py`, `version.py`, `utils/constants.py` (`VOLUMES_METADATA`).

## Versions
| Unisphere | `/univmax/restapi/version` | Enhanced API (`/univmax/rest/v1`) | SANset |
|---|---|---|---|
| 9.2 | `{"version":"T9.2.1.6", ...}` (`api_version` 92) | none (PyU4V 9.2.1.6 has no `enhanced_api.py`) | refused: "unisphere T9.2.x has no enhanced API; SANset needs 10.1 or later" (collector error and probe) |
| 10.0 | `api_version` 100 | partial | refused, same text |
| 10.1 / 10.2 / 10.3 | `{"version":"T10.1.0.468","api_version":"101","supported_api_versions":["101","100","92"]}` (PyU4V common.py) | `v1` (`ENHANCED_API_VERSION = 'v1'` in all three) | supported |

## Enhanced-API lists (`GET /univmax/rest/v1/systems/{id}/{object}`)
Objects (PyU4V `enhanced_api.py`): directors, hosts, initiators, ip-interfaces, ip-routes, masking-views, port-groups,
ports, rdf-groups, storage-groups, volumes. Query: `select=a,b,c.d`, `filter=<attr> <op> <value>` (eq ne gt ge lt le like
ilike), metadata at `GET /univmax/rest/v1/systems/{object}/metadata`.

**Paging** (gopowermax `GetVolumesCapacityBulk`, `GetVolumesByIdentifierMatch`, `types/v100/volume.go`):
```
{"volumes": [...], "paging": {"resume_token": "...", "total_instances": 5000, "remaining_instances": 4000}}
```
Next page: same URL plus `&resume_token=<token>` (gopowermax also sends `limit=1000&expiration_delay_secs=30`).
Stop when `remaining_instances` is 0 or the token is empty. The default page size without `limit` is not in either client.
SANset read page 1 only until round 3 (`internal/sources/unisphere/enhanced.go` `getList` now follows every page,
bounded at 2000 pages, a repeating token is an error, and objects that vanish mid-paging are logged, not an error).

**Volume attributes, 10.1 = 10.2 = 10.3** (PyU4V `VOLUMES_METADATA`, top level): id, resource_type, type, system,
emulation, status, identifier, ssid, nguid, wwn, effective_wwn, has_effective_wwn, mobility_id_enabled, encapsulated,
snapvx_source, snapvx_target, num_of_storage_groups, storage_groups[].id, num_of_masking_views, masking_views[] (host,
port_group, storage_group), uuid, last_update_time_ms, num_of_initiators, snapshots, cap_gb (Double), tracks, track_size,
clones, rdf_infos (remote_volume, local/remote_rdf_group, state, mode, async, metro), cap_tb, cap_mb, cap_cyl,
unreducible_data_gb, data_reduction_ratio_to_one, data_reduction_enabled, **effective_used_capacity_gb** (Double), srp.id.
**There is no `allocated_percent`** (that is a classic `/sloprovisioning/.../volume/{id}` field). PyU4V excludes
`rdf_infos` and `snapshots` by default "as these can extend the running of the API call".
gopowermax `VolumeEnhanced`: id, type, system, identifier, storage_groups[].id, masking_views[].id, cap_cyl, cap_gb,
effective_used_capacity_gb, volume_host_paths, num_of_masking_views, srp.id.

## Errors
gopowermax `types/v100/types.go Error`: `{"message": "...", "httpStatusCode": 400, "errorCode": 0}`; any status outside
2xx is an error (`system.go checkResponse`). The exact text Unisphere gives for an unknown select attribute is not in
either client (sansim answers `Invalid select attribute: <name>`).

## Classic objects SANset still reads
- Arrays: `GET /univmax/restapi/{ver}/sloprovisioning/symmetrix` -> `{"symmetrixId": [...]}`; local flag and `ucode`
  from `/sloprovisioning/symmetrix/{id}`.
- SRP: `/sloprovisioning/symmetrix/{id}/srp/{srp}` -> `srp_capacity` {`subscribed_allocated_tb`, `subscribed_total_tb`,
  `usable_total_tb`, ...} (gopowermax `SrpCap`), older `fba_srp_capacity`.
- Ports (classic): `symmetrixPortKey {directorId, portId}`, `identifier` = WWPN for FC, `port_status`,
  `director_status`, `port_interface`, `iscsi_target`, `ip_addresses`, `num_of_masking_views` (gopowermax
  `SymmetrixPortType`).
- Port groups (classic): `portGroupId`, `symmetrixPortKey[]`, `num_of_ports`, `maskingview[]`, `port_group_protocol`.
- Masking views / hosts (classic): `maskingViewId`, `hostId`, `hostGroupId`, `portGroupId`, `storageGroupId`,
  `initiatorId[]`.

## Bugs found against this (round 3)
1. Enhanced lists are paged; SANset read page 1 only (devices past it: no NAA; groups, views, ports cut). sansim `unisphere-paging`.
2. `allocated_percent` asked on the enhanced volume list: not an attribute in 10.1-10.3, so (on a strict server) a 400 +
   metadata + retry per array per hour, and no reclaim space for any PowerMax device. Now `effective_used_capacity_gb`
   (`allocated_percent` still read when present) and a refused select is remembered. sansim `unisphere-strict-select`.
3. Masking views and front-end ports that could not be read were only in the log; now in the cycle's error
   (Settings > Sources, probe) with what is kept.

## Not known from vendor code (ask on site)
- Default page size of an enhanced list without `limit` (decides how many devices were missing before the fix).
- Whether effective_used_capacity_gb is the space the SRP gives back on delete (pre- or post-reduction).
- Storage-group enhanced attribute names for data reduction (`sgReductionFields` are guesses; a 400 there falls back to ids).
