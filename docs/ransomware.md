# Ransomware signals from block storage

A dark site has no CloudIQ. The **Ransomware signals** page (Performance) shows what the arrays already tell:
encrypted data does not compress or dedupe. Read-only, no new heavy calls. A signal shows on Home as a
critical problem and in the morning brief. MCP tool: `ransomware_signals`.

## PowerMax: storage groups that stopped reducing

Unisphere 10.1+ reports per storage group the data it could reduce and could not (UI columns "Reducible DRR" and
"Unreducible Data"). SANset asks for them **in the hourly storage-group id list it already makes** (one call
per array, `select=id,data_reduction_ratio,reducible_data_gb,unreducible_data_gb`), so there is no extra call.
If Unisphere refuses the select (400), SANset reads the plain id list as before and the array shows as a
coverage gap. Metrics: `sanset_powermax_sg_unreducible_bytes`, `..._reducible_bytes`, `..._drr`
(re-emitted every 5 minutes like the other inventory numbers).

The verdict (`internal/api/ransomware.go`):

- **Normal** = each group's median over the last 13 days, leaving out the last day. Groups with less than
  14 days of history are **learning** (the page says what it would flag).
- **Signal**: the unreducible share is up 20 points or more, at least 1.5x its normal, and the group holds at
  least 50 GB more unreducible data. **Watch**: up 10 points and 20 GB.
- Where only the reduction ratio comes back: signal at 60% of the normal ratio, watch at 75% (groups that
  normally reduce under 1.5:1 are skipped).

A signal is a reason to look: a new backup target, a database turning on TDE or a bulk load of compressed files
look the same. The page lists the group's VMs and hosts through the LUN link.

## ONTAP: ARP state and events (through Harvest)

- Every SAN volume (a volume with LUNs in `lun_labels`) with its Autonomous Ransomware Protection state from
  Harvest's `volume_labels`: protected (`enabled`), learning (`dry_run`, ARP/AI evaluation), paused, off.
  ARP/AI covers SAN FlexVols from ONTAP 9.17.1 (2 to 4 weeks of evaluation); older releases cover NAS only.
- ARP events from Harvest's EMS collector (`ems_events`, messages `arw.*` and `callhome.arw.*`) for 7 days.
  `callhome.arw.activity.seen` (an attack suspected) is a critical problem on Home.

## Coverage gaps

The page lists arrays with no reduction numbers, PowerFlex systems (no per-volume reducible data), SAN volumes
with ARP off or unknown, and a missing EMS feed.

## Demo and simulator

- Browser demo: one storage group (array 8) jumped from ~20% to 78% unreducible overnight (signal), one is on
  watch, the last array is still learning, one array returns no reduction numbers (gap); ONTAP volumes are mixed
  enabled, dry_run and disabled, with a few `arw.volume.state` events.
- `sansim`: Unisphere answers the reduction fields on the storage-group list; the first cluster group of the
  first array turns 82% unreducible an hour after start. Harvest volumes carry `antiRansomwareState`.

## Assumptions to check on site

- **Unisphere field names are not verified**: `unreducible_data_gb`, `reducible_data_gb`, `data_reduction_ratio`
  on `/univmax/rest/v1/systems/{id}/storage-groups` are guesses after PyU4V and the classic API. The parser also
  takes `unreducible_capacity_gb`, `unreducible_gb`, `*_tb`, `data_reduction_ratio_to_one`, `drr`. Run
  `sanset probe`: the Field checks list which came back; fix `sgReductionFields` in
  `internal/sources/unisphere/reduction.go` if none did.
- Harvest's volume template exports the ARP state as label `antiRansomwareState` (also read: `anti_ransomware_state`,
  `arw_status`, `arwStatus`). If none is there, add `anti_ransomware.state => antiRansomwareState` to the Rest
  volume template.
- Harvest's EMS collector runs and exports `ems_events{message, volume}` (it is off by default).
- The site's ONTAP versions and whether ARP is licensed (ARP/AI for SAN needs 9.17.1).
