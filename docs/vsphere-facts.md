# vSphere facts: datastore space, VMFS, virtual disks, ESXi maximums

What vSphere itself says about space and configuration, next to what the array says. Every number here comes
from properties SANset already reads; **no new call** to vCenter, Aria or kuparashit.

## Where it comes from

| Fact | vCenter property (same property collector filter as before) | Export field (`ds`/`vms` record) |
|---|---|---|
| Datastore free | `summary.freeSpace` (was read, then dropped) | `free` (bytes) |
| Thin provisioning | `summary.uncommitted` (**added to the existing datastore property list**) | `uncommitted` (bytes) |
| VMFS version | `info` → `vmfs.majorVersion`, `vmfs.version` | `vmfs_major`, `vmfs_version` |
| UNMAP | `info` → `vmfs.unmapPriority`, `vmfs.unmapGranularity` (KB) | `unmap_priority`, `unmap_granularity_kb` |
| Virtual disks | `config.hardware.device` (already read): controller bus + unit, `thinProvisioned`/`eagerlyScrub`, RDM `compatibilityMode`, `sharing`, `diskMode`, SCSI controller `sharedBus` | `vdisks[]`: `unit`, `datastore`, `size_kb`, `provision`, `rdm`, `rdm_mode`, `sharing`, `bus_sharing`, `mode` |
| ESXi release | `config.product.version` + `build` (already read) | `esx.build` (`8.0.3-24022510`) |

A **kuparashit** download may carry `free` (also `free_space`, `freespace`), `uncommitted` or `provisioned`
(PowerCLI's `ProvisionedSpaceGB`: uncommitted is then provisioned − used), `vmfs_version`, `unmap_priority`: field
names are a guess, **check on site**. Plain numbers follow the datastore's `size` unit (bytes, or GB/MB when `size`
was read in GB/MB). Without them every number is **not read** (null in JSON), never 0 or fine.

**Aria only:** datastore free and provisioned space are Aria stats of the *Datastore* resource
(`diskspace|freespace`, `diskspace|provisioned`), not of the VM resources SANset asks for; adding them would need a
new stats call per datastore batch. Not added: an Aria-only site shows "not read".

## Topology

Built by `buildVSphere` (internal/topology/vsphere.go), new tables without a schema bump (older snapshots: not read):

- `ds_space` (ds_id, free_bytes, uncommitted, vmfs_version, vmfs_major, unmap, unmap_gran_kb): one row per datastore
  that has any of them.
- `vm_disks` (vm_id, idx, unit, datastore, size_kb, provision, rdm, rdm_mode, sharing, bus_sharing, mode). File paths
  are not kept (size at 36k VMs with 20+ RDMs each).
- `host_esx` (host_id, version, release, build, luns, paths, lun_max, path_max, note): `luns` is the SAN devices the
  host sees, `paths` the sum of their multipath path counts (NULL when the export has none for some device).
- `vsphere_meta`: the thresholds the checks used.

Provisioned = capacity − free + uncommitted (vSphere's "Provisioned space"); overcommit = provisioned / capacity.

## ESXi configuration maximums

Per host, from VMware's Configuration Maximums: **1,024 LUNs** (or NVMe namespaces) and **4,096 paths** on 6.7, 7.0
and 8.0. 8.0 U3 and 9.0 are taken as the same and marked "check on site" (configmax.broadcom.com was not reachable
from here). `collector.vsphere.esx_max_luns` / `esx_max_paths` override every release. Counts are SAN devices only:
local disks and CD-ROMs also count towards the ESXi limit, so the real count is a little higher.

## Where it shows

- **Datastore page** (`/o/datastore`): Used and Free (vSphere), Provisioned (%), Held on the array (and "N more
  than VMFS uses": space freed in VMFS but still held on the LUN, UNMAP not done), VMFS version, UNMAP. Problems
  when over the warn/crit line or overcommitted. The datastore cluster breadcrumb opens Capacity narrowed to it.
- **Capacity** (`/capacity?kind=datastore`): datastore and datastore cluster rows use vSphere's used and free when
  read; the subtitle shows "% provisioned" and "array holds"; state filter **Thin overcommitted**; datastores open
  their page.
- **VM page**, Disks tab: **Virtual disks** table (scsiX:Y, size, thin/thick, RDM physical/virtual, multi-writer,
  bus sharing, mode); `GET /api/vsphere/vm-disks?vc=&vm=` (`Read` false = not read).
- **Host page**: ESXi release and build, "LUNs and paths of max"; over the maximum the status says
  "Paths ready, over the ESXi maximum" and the plain answer is not "healthy". `GET /api/hosts/{vc}/{name}` has `ESXi`.
- **Hosts list**: ESXi column (release, build, near/over the maximum). `GET /api/hosts` rows have `ESXi`.
- **vSphere cluster page**: ESXi fact "12 hosts 8.0U3 build 24022510, 4 hosts 7.0U3 build 21424296"; mixed releases
  are an info line.

## Setup checks (Risks)

| Check | Severity | Rule |
|---|---|---|
| `ds_full` | crit | used ≥ `ds_crit_pct` (95) |
| `ds_filling` | warn | used ≥ `ds_warn_pct` (85) |
| `ds_overcommit` | warn | provisioned > `overcommit_pct` (150) of capacity |
| `esx_config_max_over` | crit | LUNs or paths over the maximum |
| `esx_config_max_near` | warn | at 85% of either |
| `ds_vmfs5` | warn | VMFS major version below 6 |
| `ds_unmap_off` | warn | UNMAP priority `none` |

The datastore checks show "not read" (did not run) when no datastore has the field.
