---
name: maintenance-impact
description: Tell what breaks if a switch, port, fabric, FI, ESXi host, array port, director or PowerFlex SDS/pool goes down, before a reboot, upgrade or maintenance window, with SANset.
argument-hint: "<switch, port, fabric, FI, host or array port>"
---

# What breaks if X goes down

Target: $ARGUMENTS

1. **Name it the way SANset does.** `search` if unsure. `impact` takes `kind`
   and `value`:

   | kind | value |
   | --- | --- |
   | switch | switch name |
   | port | `switch/fc1/5` |
   | fabric | `A` or `B` |
   | fi | `domain/A` |
   | host | `vcenter/host` |
   | arrayport | `array/FA-2D:4` or the target WWPN (a NetApp LIF by WWPN) |
   | director | `array/1D` |
   | node | NetApp node |
   | sds, pfpd, pfpool, pfgateway | `system/sds`, `system/pd`, `system/pool`, `system` |

2. `impact` (limit 200 for a full list). Report **first** the VMs that lose all
   storage access, then those that drop to one path (lose redundancy).
3. **Already one failure away?** `failure_pairs` for this element: hosts whose
   other path is already down make a one-step change dangerous.
   `health_checks` with check `host_one_fabric` and the host's `ref`.
4. **Several steps in one window?** Write them as a plan and use the
   `change-check` skill (`check_change`): steps safe alone can cut VMs off together.
5. For a whole fabric window, the MCP prompt `before_fabric_window` is the full plan.

## Answer

- Verdict line: "Stop: N VMs lose all storage" or "Go: no VM loses access, M
  drop to one path".
- The VMs cut off, grouped by cluster/application, then the ones losing
  redundancy. Hosts already on one path.
- What SANset could not check (sources missing or stale: `sources`).
