---
name: array-upgrade
description: Prepare an array code upgrade (NDU) or decommission with SANset - advisories for the running version, interop of the hosts, paths and redundancy, headroom, and what still lives on the array.
argument-hint: "<array or cluster>"
---

# Array upgrade or decommission

Array: $ARGUMENTS

## Upgrade readiness

1. `advisories` with the product (powermax, ontap, powerflex): advisories that
   match the running version and end-of-support dates.
2. `interop_check` with component (`powermax`, `ontap`, `powerflex`) and verdict
   `bad` / `off_list`: hosts whose HBA, driver or ESXi build the new code may not
   support.
3. Redundancy: `impact` with kind `director` (and `node` for NetApp) for each
   director/node the upgrade reboots; hosts on one path go first in the answer.
4. Headroom: `perf_headroom` with `array`: an NDU runs on half the directors or
   nodes for a while.
5. `replication_health` for SRDF / SnapMirror pairs on it.
6. The MCP prompt `array_upgrade_readiness` is the full plan.

## Decommission

1. `array_decommission` (array, platform). Verdict empty, not_yet (with what is
   still on it, by owner, and the next step), or cannot_tell (with `Missing`).
2. `migration_status` for moves under way.

Answer with a go / not yet line, the blockers with owners, and what SANset could
not check. SANset changes nothing on the array.
