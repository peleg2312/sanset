---
name: powermax-performance
description: Explain a slow PowerMax storage group or device - front-end port and director busy, response time by read/write, SRDF/S write penalty - with the team's thresholds. Triggers - "SG is slow", "powermax latency", "FA busy"
---
# PowerMax performance

1. SANset `diagnose_vm` or `slow_now` first: it names the cause code and the hop.
2. Live check: powermax `get_storage_group` (response time, IOPS, MB/s now) and `get_array_health`.
3. Compare with references/thresholds.md. Write latency above 2 ms on an SG whose normal is under 1 ms is the team's "look now" line.
4. Front-end busy above 70% on a director: name the other storage groups on the same ports (SANset `neighbours`).
