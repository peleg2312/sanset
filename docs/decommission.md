# Array decommission check

Array page > **Decommission check** (`/arrays/{name}/decommission?platform=`). API
`GET /api/arrays/{name}/decommission?platform=powermax|ontap|powerflex|vast`, MCP tool `array_decommission`.
Research idea N1 (docs/research/2026-12-10-ideas.md, section F). No model; read-only like every page.

For one array (PowerMax array, NetApp cluster, PowerFlex system, VAST cluster) it lists everything that still
touches it, and gives one verdict:

| Verdict | When |
| --- | --- |
| **Empty** | nothing is presented, zoned or replicated, no VM, host or PV uses it, and every device had no I/O for `idle_days` days, **and** every source below was read |
| **Not yet** | something still uses it: the "not yet" list, grouped by owner, with the next step for each item |
| **Cannot tell** | nothing was found, but some data was not read: the page names it ("Not read") |

SANset never says empty while a source is unread. "Not yet" still shows what was not read.

## What is checked

| What | From | Next step (text) |
| --- | --- | --- |
| VMs with a datastore or RDM on it | topology (vCenter export), per VM | Storage vMotion off the named datastores; copy RDM data and remove the RDMs |
| ESXi hosts that see its devices | topology, one line per cluster | unmount and detach the datastores (named when no VM uses them), unmask, rescan |
| OpenShift PVs | topology (by device NAA, PowerFlex volume, Trident ONTAP volume, VAST volume) | copy to another storage class; unbound PVs: delete |
| Masking | PowerMax masking views (Unisphere), ONTAP igroup LUN maps (Harvest), PowerFlex SDC mappings, VAST host mappings | delete the view / unmap |
| Zones | active zones whose members include its FC ports, by pWWN or through an fcalias / device-alias (smart zoning) | remove the array ports or the alias member, activate the zone set on that fabric |
| Host logins | fabric logins of its ports (`fabric_logins`); zoned hosts logged in now; live ESXi FC paths to its ports (vCenter) | rescan after unmask and unzone |
| Replication | SRDF pairs (either side) and SnapMirror (source or destination), the same read as docs/replication.md | suspend and delete the pairs / break and release |
| Snapshots | SnapVX snapshot counts per storage group, ONTAP snapshot counts per volume | terminate after checking restore points |
| Devices | every device / LUN / volume with days since its last I/O | find the user, or wait out the idle window |

Items owned by a person or team come from the owner rules (docs/settings.md, the same rules as Capacity and
Reclaim). Masking, replication and snapshots fall to "Storage team", zones to "Fabric team", unless an owner rule
names the storage group.

## Days since the last I/O

Per device, from series SANset already stores (docs/per-lun.md, docs/inactive.md):

| Platform | Series | Scope |
| --- | --- | --- |
| PowerMax | `sanset_powermax_device_io_rate` (per device, when collected); else `sanset_powermax_storage_group_host_ios` | device, else its storage group |
| NetApp | Harvest `lun_total_ops` (per LUN) | LUN |
| PowerFlex | `sanset_powerflex_volume_read_iops` + `_write_iops` | volume |
| VAST | none | "no I/O numbers": cannot tell |

Two reads per series per array: the peak over the last day (instant `max_over_time(…[1d])`), then one peak per day
over the window (range read, step 24h). A device is:

- **busy**: at least `idle_iops` IOPS in the last day;
- **quiet**: no I/O for some days, fewer than `idle_days` ("no I/O for 4 days": wait N more days);
- **idle**: no I/O for `idle_days` days or more;
- **short**: no I/O seen, but the numbers do not reach back `idle_days` days, or there is a gap: a missing day
  stops the count, because what lies before a gap is no proof. Short devices make the verdict "cannot tell";
- **nodata**: no series at all ("cannot tell").

## Cost

One topology read (a few indexed queries for one array) plus 2 to 4 metric reads per array, cached 10 minutes per
snapshot and settings. The replication read is the shared one of the LUN removal guard (cached). On the demo estate
a cold answer takes well under a second; not yet timed at full scale.

## Config

`api.decommission.idle_days` (default 30, at most 90) and `api.decommission.idle_iops` (default 1), docs/config.md.
Hot-reloaded.

## Demo

PowerMax `000197901300` is half empty: 35% of the cluster's VMs still sit on
`DS_WEB_OLD_*` (busy devices, masking view `MV_WEB_OLD`), wave 1 left 4 days ago and wave 2 two days ago (their
devices are "no I/O for 4 / 2 days", still masked), `SG_WEB_OLD_SPARE` is unmasked and idle, one VM keeps an RDM
there (split), and there is an SRDF group (`WEB_OLD_DR`) and SnapVX snapshots. Its 4 FE ports are zoned with
every host of the cluster in both fabrics. Verdict: not yet.

## Assumptions

- A PowerMax array with no masking views at all in the snapshot is "masking not read" (Unisphere older reads),
  never "no masking"; the same for an ONTAP cluster with LUNs but no LUN maps.
- Zones are matched on the array's FC port pWWNs; FC ports of PowerFlex and VAST (IP only) are not expected.
- PowerFlex replication and VAST replication and snapshots are not read by SANset: such arrays can be "not yet"
  or "cannot tell", never "empty". Say so to the owner of the check.
- R2 devices of SRDF get no host I/O: they show as quiet or idle, but the SRDF pair keeps the verdict at "not yet".
