# ESXi multipathing checks

"Slow VM, array fine" is often the host: a LUN on MRU or FIXED sends all I/O down one path, PowerMax on Round Robin
with the default 1000 I/Os per path, a generic SATP, a dead path, a host with fewer paths than its peers, or a low
device queue depth. SANset reads these from the kuparashit esx export when it carries them, and checks them on every
topology build. No call to ESXi or vCenter.

## Checks (Health checks, area "ESXi multipathing")

One finding per host: how many LUNs, which values, one example device.

| Check | Severity | Finds |
| --- | --- | --- |
| mp_not_rr | warn | PowerMax or NetApp LUN (or PowerFlex LUN ESXi multipaths, i.e. more than one path) not on `VMW_PSP_RR` |
| mp_rr_iops | warn | PowerMax LUN on Round Robin with an IOPS limit other than 1 (Dell KB 000207080) |
| mp_satp | warn | PowerMax LUN not on `VMW_SATP_SYMM`, NetApp LUN not on `VMW_SATP_ALUA` |
| mp_paths_down | crit | LUN with dead paths, or PowerMax LUN with standby paths (PowerMax is active/active) |
| mp_paths_uneven | warn | host with fewer paths to a LUN than another host of its cluster (same vCenter) |
| mp_queue_depth | info | LUN queue depth under `collector.min_queue_depth` (default 32) |

A check whose field no host reports does not run and says "no data: the kuparashit esx export has no ... per LUN",
never "OK". Hosts without records are not checked. Ignore-with-reason works as for every check (docs/checks.md).
PowerFlex LUNs through the SDC are not multipathed by ESXi and are left out.

## In "why is it slow"

Step "ESXi multipathing on <host>": the VM's LUNs with path policy (and IOPS limit), paths by state, SATP and queue
depth. When the VM is slow, the array and fabric explain nothing, and one of its LUNs on PowerMax or NetApp is not on
Round Robin, the cause is `host-psp-not-rr`. Other off values show as "off normal" on the step. Without records the
step is left out and "What SANset cannot see" says so.

## What the parser accepts

Per host (any of these, docs/kuparashit.md):

- records under `multipath`, `lun_paths`, `luns_detail`, `devices`, `storage_devices`, `mpio`, `path_info` or
  `paths`: a list of objects naming their device, or a map device -> object;
- the `luns` list itself as objects (`"luns": [{"naa": ..., "psp": ...}]`);
- one row per path (`{"device": naa, "state": "active", ...}`): states are counted per device.

Record fields (case and `_` ignored): device `naa`, `lun`, `device`, `canonical_name`, `id`; policy `psp`,
`path_policy`, `path_selection_policy`, `policy` (RR, MRU, FIXED, "Round Robin" all read); `satp`; IOPS limit
`rr_iops`, `iops`, `iops_limit`; queue depth `queue_depth`, `dqlen`, `device_max_queue_depth`; paths `paths`,
`path_count`, `num_paths`; states `active`, `standby`, `dead` (counts) or `path_states` / `states` (a list).

HBA details: `hbas`, `hba`, `adapters` or `hba_info` (list or map by WWPN, fields `wwpn`, `model`, `driver`,
`firmware`), or host fields `hba_model`, `hba_driver`, `hba_firmware`. Stored per HBA (`hba_info` table).

## HBA model, driver and firmware

- Host page, "Storage paths by fabric": each HBA row shows model, driver and firmware under the WWPN. Same in
  `GET /api/hosts/{vc}/{name}` (`Fabric[].Model`, `Driver`, `Firmware`, "" when not given) and the MCP `host` tool.
- What the slow VMs share (docs/bubbleup.md): HBA driver and HBA firmware (with the model) are path attributes.
- Check `hba_mixed_cluster` (warn, area hosts): a compute cluster whose hosts run more than one driver or firmware
  for the same HBA model. One finding per cluster: each version with its host count, refs to the hosts not on the
  most common one. "No data" when no HBA has a driver or firmware.
- Demo: every HBA is Cisco VIC 1440, nfnic 5.0.0.43, 5.2(3c); one cluster with no slow VM has a third of its hosts
  on nfnic 5.0.0.37, 5.2(1a). sansim: vc01's 9th host runs the older pair.

Storage: distinct records go to `mp_profiles`; `host_luns.mp` points at one (most LUNs of a host share it), so 1.3M
host-LUN links add a few MB. Topology schema 20.

## Assumptions to check on site

- Whether the esx export has any of this at all (CLAUDE.md open question). `sanset probe` prints a `multipath` note:
  hosts with records, records per field, HBA details, and which key form came; the field check lists
  "esx per-LUN multipath records" and "esx HBA model, driver, firmware" as found or MISSING.
- The key names above are guesses until then.
- Expected SATPs: PowerMax `VMW_SATP_SYMM`, ONTAP FC `VMW_SATP_ALUA`. A site that runs PowerMax with ALUA
  (SRDF/Metro uniform) should ignore `mp_satp` for those hosts with a reason.
- HBA driver and firmware strings compared as given: "nfnic 5.0.0.43" and "5.0.0.43" from two export forms would count
  as two versions.
- Queue depth floor 32 (set `collector.min_queue_depth`); the right value depends on the HBA driver.
- Dell KB 000207080 covers PowerMax; it says nothing about PowerFlex.
