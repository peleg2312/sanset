---
name: slow-vm
description: Find why a VM or application is slow on the SAN with SANset (host, path, fabric, array, contention), and what to change. Use for "why is VM X slow", "users complain app Y is slow", latency spikes.
argument-hint: "<vm name> [vcenter]"
---

# Why is this VM slow

The VM: $ARGUMENTS (when empty, ask which VM, or start from `slow_now`).

1. **Find it.** `search` with the name. If two vCenters have it, pass `vcenter`
   from here on.
2. **Verdict first.** `diagnose_vm` (name, vcenter). Read `Verdict.Title`,
   `Verdict.Case` and `Verdict.Next` before any number. `Layers` splits the
   latency into host, path, array and unexplained.
3. **New, recurring or over?** `vm_latency` with range `24h` (and `7d` when it
   might recur). `recurring_patterns` for a busy hour that comes back.
4. **Where the time goes over time.** `latency_budget` with range `6h` (or the
   span of the complaint). Name the layer at fault with its ms.
5. **Self-inflicted or a neighbour?** `who_is_hurting` with kind `vm`. Report
   self-inflicted (its own load rose) or the top neighbours with what rose first.
6. **Path side** when the verdict names a host port, array port or flows:
   `path_latency` with `vm` (window `1h`). An imbalanced path is a path problem,
   not the array. Then `fabric_health` and `port_anomalies` for that switch.
7. **Many VMs slow at once?** `rank_causes` (window `3h`) and `slow_vms_share`.
8. **Seen before?** `similar_incidents` with the VM and `Verdict.Case`.
9. **Drill into one box** only where the verdict points (powermax-mcp,
   powerflex-mcp, ontap/harvest, mds-mcp, ucsc-mcp).

## Answer

- One line: the cause and the layer, with the numbers (e.g. "Array service time
  4.1 of 5.3 ms, FE director 1D at 92% busy").
- What was ruled out, each with its number (host KAVG, path ECT-DAL, fabric
  TxWait...). Say "not collected" for hops SANset cannot see.
- What to change and on which system. SANset changes nothing.
- If it matches a past incident: its id, date and the fix the team wrote.
