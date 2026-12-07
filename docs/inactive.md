# No I/O for 30 days

Reclaim page (`/reclaim`), section "No I/O for 30 days". API `GET /api/reclaim/idle?platform=&q=&sort=&offset=&limit=`,
MCP tool `idle_storage`. Storage that still holds space but did no I/O for a month: the next place to look for
space after the orphan LUNs, and a list to send to owners.

## What is listed

| Platform | Object | IOPS series (already stored) | Size | Written |
| --- | --- | --- | --- | --- |
| PowerMax | storage group | `sanset_powermax_storage_group_host_ios` (Unisphere `HostIOs`) | sum of its device sizes (topology) | `sanset_powermax_storage_group_allocated_capacity` |
| PowerFlex | volume (snapshots too) | `sanset_powerflex_volume_read_iops` + `_write_iops` | volume size (topology) | not given |
| NetApp | LUN | Harvest `lun_total_ops` | `lun_size` | `lun_size_used` |
| NetApp | volume without LUNs (NAS, Trident NFS) | Harvest `volume_total_ops` | `volume_size` | `volume_size_used` |

An object is **idle** when:

1. its IOPS stayed under 1 at every sample in the last 30 days: `max_over_time(…[30d]) < 1`;
2. its series reaches back 30 days: `count_over_time(…[1d] offset 29d)` has samples. A volume made two weeks
   ago and quiet since is **too new**: counted in the footer, never listed;
3. it holds space: size over 0, and written over 0 where the source gives a written figure.

Objects with no IOPS series are counted as "no I/O numbers", never listed. A gap in collection does not
make anything idle: the peak is over whatever samples exist, and rule 2 needs samples from a month ago.

Left out on purpose:

- NetApp SnapMirror destinations (`volume_labels{type="dp"}`) and their LUNs: no client I/O by design.
- NetApp root volumes (`vol0`, `*_root`, `root_*`).
- NetApp volumes that hold LUNs: their LUNs are judged one by one.
- A PowerMax child group whose devices all sit in a bigger idle group (cascaded SGs): folded into the parent
  row ("Includes child group …"), so its space is not counted twice.

SRDF R2 devices and snapshot targets get no host I/O either; SANset cannot tell them apart from the
storage group metric, so each PowerMax row says to check replication first.

## Who uses it

From the topology snapshot, for the idle objects only: hosts that see the devices, VMs with a path to them
(datastore or RDM), datastores, OpenShift PVs (by LUN, PowerFlex volume or Trident ONTAP volume) and
PowerFlex SDCs that are not ESXi hosts. NetApp LUNs join by NAA (`naa.600a0980` + `lun_labels{serial_hex}`).
Owner: the `api.owners` rules on the group name, else who uses it, as on the Capacity page.

The note says what to do first: VMs that still have it (ask the owner), hosts it is still masked to
(unmask and rescan), or the platform check.

## Cost

About 16 instant queries (two 30-day windows per metric) plus a few small topology queries per idle object.
The answer is cached for an hour per topology snapshot and served stale while one refresh runs, so the
30-day queries run at most once an hour per API replica. No source is called.

## Sort and filter

`sort`: `-size` (default), `-used`, `name`, `array`, `owner`, `-vms`, `-hosts`, `platform`. `q` matches
name, array, SVM or pool, owner, device and users. The page's Export button writes the filtered list as CSV.

## To check on site

- Unisphere returns `HostIOs` = 0 (not a missing value) for a storage group with no I/O.
- The PowerFlex collector keeps exporting 0 IOPS for idle volumes.
- Harvest RestPerf exports `lun_total_ops` and `volume_total_ops` as 0 for idle objects, and `lun_labels`
  carries `serial_hex`; `volume_labels` carries `type`.
- VictoriaMetrics retention is at least 31 days (otherwise nothing passes rule 2 and everything is "too new").
