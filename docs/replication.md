# Replication health

`/replication` (API `GET /api/replication`, MCP tool `replication_health`) lists PowerMax SRDF pairs, NetApp
SnapMirror relationships and snapshot sprawl, problems first. Read-only: GETs to Unisphere, and Harvest
metrics already in VictoriaMetrics.

API: `?show=problems` (default) or `all`, `kind=srdf|snapmirror|snapshots`, `q=` text, `offset`, `limit`.
Answers are cached for a minute.

## Sources

PowerMax (Unisphere collector, hourly inventory; state re-emitted every 5 minutes):

| Call (GET) | Gives | Metric |
| --- | --- | --- |
| `/univmax/restapi/{ver}/replication/symmetrix/{id}/rdf_group` and `/rdf_group/{n}` | label, remote array and group, mode, devices | `sanset_powermax_rdf_group_devices` |
| `.../storagegroup` (SGs with SRDF or snapshots), `.../storagegroup/{sg}` | `rdf`, `numSnapVXSnapshots` | `sanset_powermax_sg_snapshots` |
| `.../storagegroup/{sg}/rdf_group`, `.../storagegroup/{sg}/rdf_group/{n}` | `states`, `modes`, `volumeRdfTypes`, `totalTracks` | `sanset_powermax_srdf_state` (labels `state` = worst device state, `states`, `mode`, `remote_array`), `sanset_powermax_srdf_invalid_tracks` |
| `/univmax/rest/v1/systems/{id}/performance-categories/RDFA`, every 5 min, only on arrays with an SRDF/A group | cycle times per RDF group | `sanset_powermax_srdf_lag_seconds` (source interval time) |

Cost per array per hour: 2 + RDF groups + at most 200 replicated storage groups x (1, or 3 with SRDF). With more,
each hour reads the next 200 in turn and keeps the others' last state. A failed replication read never fails the
cycle (it keeps last hour's state). The probe prints the counts and one sample SG state per array.

NetApp (Harvest Rest, hourly; the chart now enables the `SnapMirror` object):
`snapmirror_labels` (`healthy`, `unhealthy_reason`, `schedule`, `policy_type`, `relationship_status`, source and
destination svm/volume), `snapmirror_lag_time`, `snapmirror_last_transfer_end_timestamp`,
`snapmirror_last_transfer_size`; `volume_snapshot_count`, `volume_snapshots_size_used`,
`volume_snapshot_reserve_percent`, `volume_size`.

## Delete checks

A LUN in an SRDF pair or a SnapMirror relationship is "replicated": never safe. A PowerMax LUN whose group has
SnapVX snapshots, or a NetApp LUN whose volume has ONTAP snapshots (`volume_snapshot_count` > 0), is "check
first": the snapshots hold its data and may be a restore point.
A NetApp LUN's volume is a SnapMirror destination on the relationship's own cluster, and a source on the cluster
Harvest's `source_cluster` names (by SVM and volume alone when that label is missing). An SVM DR relationship
names no volume: every volume of the SVM counts.

## Rules

| Kind | Problem | Severity |
| --- | --- | --- |
| SRDF | state not Synchronized, Consistent, ActiveActive or ActiveBias: Suspended, Split, Failed Over, Partitioned, TransIdle, Invalid, unknown | critical |
| SRDF/Metro witness | ActiveBias stays healthy here; a Metro pair on bias with no witness, or with a witness set up but not protecting it, is a risk check (`pmax_metro_bias`, `pmax_metro_witness_lost`, docs/checks.md) | — |
| SRDF | SyncInProg, R1 UpdInProg (catching up) | warning |
| SRDF/A | lag over 2 minutes / over 10 minutes | warning / critical |
| SnapMirror | ONTAP says unhealthy | critical |
| SnapMirror | lag over 2x the schedule / over 4x | warning / critical |
| SnapMirror | no or custom schedule: lag over 48 h; sync policies: health only | warning |
| Snapshots | PowerMax SG with 200+ SnapVX snapshots (limit 256 per device) / 240+ | warning / critical |
| Snapshots | ONTAP volume with 200+ snapshots (limit 1023) / 900+ | warning / critical |
| Snapshots | ONTAP snapshots over their reserve (spill into data space), or over 30% of a volume with no reserve | warning |

SRDF/A lag = time since the last cycle switch + last cycle duration when Unisphere gives both, else 2 x average
cycle time. Schedules read: `5min`, `10min`, `hourly`, `8hour`, `daily`, `weekly`, `monthly` and `<n>min|hour|day`.

## Assumptions to check on site

`sanset probe` checks each of these keys in its field check table (found / empty / MISSING). See docs/site-day.md.

From PyU4V and its test data, not yet seen on the site's Unisphere and Harvest:

- Replication API keys: `rdfGroupID[].rdfgNumber`, `remoteSymmetrix`, `remoteRdfgNumber`, `numDevices`, `modes`,
  `async`, `metro`; storage group list key `name`; `rdf`, `numSnapVXSnapshots` / `snapVXSnapshots`; SG RDF list key
  `rdfgs`; `states`, `modes`, `volumeRdfTypes`, `totalTracks` (read as tracks owed). The parser accepts some
  alternatives; `sanset probe` prints what came back.
- RDFA category: instance id = RDF group number; metric names `TimeSinceLastSwitch`, `DurationOfLastCycle`,
  `AvgCycleTime` (seconds). If the names differ, no lag is shown (state still works).
- Snapshot age is not read (one call per snapshot); only counts.
- Harvest: health is the `healthy` label of `snapmirror_labels` (there is no `snapmirror_healthy` metric in the
  Rest template); relationships keyed by `relationship_id`; `volume_snapshot_count` is in the Volume template.
  The NetApp LUN delete check reads it too: when Harvest names it otherwise, the check lists ONTAP snapshots
  under "Not checked".
- Harvest's SnapMirror object polls hourly, so lag can be up to an hour old: a 5-minute schedule's lag is only
  checked to that resolution. Give SnapMirror a shorter Rest schedule in Harvest if that matters.

## Demo and simulator

Demo (`internal/demo/replication.go`): healthy SRDF/S and SRDF/A pairs, RDF group 30 (SG_EXCH_02 and its RDM group)
suspended, SG_VDI_A lagging 4 minutes, SnapMirror `vol_ora_dr_mirror` 3.2 h behind an hourly schedule, `vol_exch_dr`
unhealthy, SG_GEN with 248 snapshots, `vol_ora_arch_rsv` with 310.
sansim serves the replication API and the RDFA category for every array (one suspended group and one SG with 248
snapshots on the first array) and SnapMirror metrics for the fake Harvest's mirror destinations (one lagging).
