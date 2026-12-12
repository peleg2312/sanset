# Protection coverage gaps: storage with no copy

The **No copy at all** section of the Replication page (`/replication#protection`), `GET /api/protection`
(`platform=powermax|netapp|openshift`, `owner=`, `q=`, `offset`, `limit`), MCP `protection_gaps` and a
section of the daily report list storage that has no copy anywhere, biggest first, grouped by owner (the
capacity owner rules, else who uses it).

| Platform | No copy when | From |
| --- | --- | --- |
| PowerMax storage group | none of its devices is in a group (child or parent) with an SRDF pair or SnapVX snapshots | topology devices and groups; `sanset_powermax_srdf_state`, `sanset_powermax_sg_snapshots` (docs/replication.md) |
| ONTAP volume | in no SnapMirror relationship (source or destination), 0 snapshots, and no snapshot policy (or `none`) | topology ONTAP volumes; Harvest `snapmirror_labels`, `volume_snapshot_count`, `volume_labels{snapshot_policy}` |
| OpenShift PV | its PowerMax device's groups or its Trident FlexVol have no copy: counted on that group's or volume's row (PVs, Claims), not as a row of its own, so "No copy at all" counts each object once (UX audit F118); the platform chip "OpenShift PVs" lists the rows they are on | topology PVs |

DP (mirror destination) volumes and root volumes are left out. A platform whose replication data was not read is
"not checked" (never a gap). The verdicts are SANset's own; nothing extra is asked of any source.

Not checked: PowerFlex (snapshot policies and snapshot ancestry are not read; listed under Not checked).

## Assumptions to check on site

- Harvest `volume_labels` has a `snapshot_policy` label (Rest Volume template). Without it, only the snapshot count
  and SnapMirror decide.
- A SnapMirror source volume is matched by `svm:volume` name on any cluster (Harvest labels name the destination
  cluster only).
- The Unisphere collector reads SRDF and snapshot counts for at most 200 replicated groups per array per hour; a
  group whose snapshot count was never read counts as having none.
- SnapVX snapshot policies (Unisphere 10.x) are not read: a group protected only by a policy that has not yet made
  a snapshot shows as a gap.
