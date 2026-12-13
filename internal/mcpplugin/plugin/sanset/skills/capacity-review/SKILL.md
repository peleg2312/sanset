---
name: capacity-review
description: Review SAN capacity with SANset - pools filling up and days left, growth, capacity by owner, surges, space to reclaim, idle storage and performance headroom. Use for month-end capacity reviews and "when will pool X be full".
argument-hint: "[month or array]"
---

# Capacity review

Scope: $ARGUMENTS (empty = the whole estate)

1. **Runway.** `capacity` (window `90d`): every pool with used, total,
   subscribed, growth per day and days until full with its band. Lead with the
   pools full within 90 days.
2. **What jumped.** `capacity_surges` (last 3 hours) and `insights` (filling up,
   off normal).
3. **Who uses it.** `capacity_by_owner`; with `view` `groups` and `owner` for
   one owner's storage groups / volumes.
4. **Space to give back.** `reclaim` with `safe_only` true, `idle_storage`
   (no I/O for 30 days), `netapp_volume_sizes` for over-sized NetApp volumes,
   `pvc_fullness` for OpenShift claims barely used.
5. **Performance, not only space.** `perf_headroom` with state `risk`: directors,
   ports, nodes and pools whose busy hour nears its limit.
6. The MCP prompt `month_end_capacity` (month) is the full monthly plan.
7. For a long review, hand it to the `capacity-planner` agent.

## Answer

Pools by days left (with the band), top growers, owners by allocated GB, and
reclaim candidates with their total. Say which numbers come from which source
and flag any stale source (`sources`).
