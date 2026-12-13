---
name: lun-removal
description: Check whether LUNs or devices (by NAA) can be removed or unmapped safely, with SANset, before a cleanup or reclaim.
argument-hint: "<naa> [naa...]"
---

# Can I remove these LUNs

Devices: $ARGUMENTS

1. For each NAA: `lun` (naa). Read `Delete.Verdict`, `Delete.Reason` and
   `Delete.Missing` (sources not checked yet). Never say "safe" when `Missing`
   is not empty.
2. Who still uses it: datastore and its VMs, RDM owners, OpenShift PVs, hosts
   that still see it, live paths. `recent_changes` with `naa` for what moved lately.
3. Idle? `idle_storage` and the device's days since last I/O.
4. More than a few NAAs: the MCP prompt `lun_removal_check` (naa as a list)
   does the same for all of them.
5. Space this frees: `reclaim` with `safe_only` true for the wider picture.

## Answer

A table: NAA, array/device, verdict (remove / not yet / cannot tell), why
(user, host, path), size. Then the "cannot tell" ones with what SANset could not
read. Removal is done on the array by a person; SANset changes nothing.
