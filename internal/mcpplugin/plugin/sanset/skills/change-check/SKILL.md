---
name: change-check
description: Check a change plan or CAB ticket with SANset before the window (which VMs lose paths, LUNs still in use, steps unsafe together), and verify after the window that the change did what the ticket said.
argument-hint: "<plan text or ticket id>"
---

# Check a change

Input: $ARGUMENTS

## Before the window

1. Pass the whole plan text to `check_change` (`plan`; add `from` and `to` as
   RFC 3339 when the window is known, to find other saved plans in it).
2. Report **Stop** steps first (VMs that lose every path, LUNs still in use),
   then the "together" row (steps safe alone but not in one window), then
   **Check** steps. Say which steps SANset could not check.
3. Include what the plan misses and the quietest windows SANset suggests.
4. For a single element, `impact` gives the detail behind a step.

## After the window

1. `verify_change` with the ticket id (empty lists the saved plans).
2. Per step: done, partly (which LUNs did not move), not done, no trace. Then
   changes on the same objects that no step names, and regressions (problems that
   appeared, latency after vs before).
3. `recent_changes` with `since` the window start for anything else that moved.
4. The MCP prompt `after_change_verify` is the full plan.

SANset is read-only: it never runs a step. Advise which system to change.
