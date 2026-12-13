---
name: morning-check
description: Start-of-day SAN check with SANset - what happened overnight, open problems and incidents, what is slow now, stale sources, pools filling, certificates or licences ending.
---

# Morning check

1. `morning_brief` (hours `12`, or since the last working day): the top 3 to do
   today, root causes overnight, stale sources, pools full within 30 days.
2. `problems` and `list_incidents` with state open. For a big one, `incident`.
3. `slow_now` and `insights` (off normal, filling up).
4. `sources` for anything stale; `metrics_storage` for days left of metric storage.
5. `expiries` for certificates, licences and contracts ending.
6. `health_checks` (summary) for new findings.
7. The MCP prompt `morning_check` is the full plan.

## Answer

Short: the three things to do today, each with the object and number. Then
"overnight" (what started and ended), then "fine" in one line. Leave out what did
not change.
