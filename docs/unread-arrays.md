# Unread arrays and clusters

An array a source lists but SANset could not read must show as "unread", never as absent.

- Unisphere inventory (`powermax-<source>.json`) has `unread`: `{array, state, reason, since}`.
  State `failed` (volume read failed, no earlier good copy), `not_registered` (401/403/404: no role on it),
  `pending` (listed, not reached yet). An array with an earlier good copy keeps it (not unread).
- ONTAP inventory (`ontap-harvest.json`) has `unread`: clusters Harvest names (node_labels, cluster status, LUN
  performance) but sends no LUN, volume or FC LIF labels for. State `no_inventory`. One extra small read an hour.
  A cluster Harvest sends nothing at all for cannot be named (only its devices on ESXi show).
- Topology (add-only, no schema bump; older snapshots lack the tables):
  `arrays_unread(platform, array, source, state, reason, since)`, `lun_unread(lun_id, platform, array)`
  (devices whose PowerMax NAA carries an unread array's serial), issues `array_unread` and `cluster_unread`.
  Readers: `Snapshot.UnreadArrays`, `Snapshot.UnreadArrayOf`.
