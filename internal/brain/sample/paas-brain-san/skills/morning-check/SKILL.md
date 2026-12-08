---
name: morning-check
disable-model-invocation: true
description: The 08:00 storage check - overnight alerts, slow groups, fabric, capacity under 30 days, replication lag. Run by a person with /morning-check.
---
# Morning check

1. SANset `morning_brief` (hours 14).
2. Replication: SANset `daily_report` replication section.
3. Post the top 3 to the team channel.
