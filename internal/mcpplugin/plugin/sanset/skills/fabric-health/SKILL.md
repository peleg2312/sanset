---
name: fabric-health
description: Check the Cisco MDS fabrics with SANset - port errors, credit loss, TxWait, slow drain, flapping or logged-out HBAs, optics, switch health, config drift and port-monitor policy.
argument-hint: "[fabric A|B or switch name]"
---

# Fabric health

Scope: $ARGUMENTS (empty = both fabrics)

1. `fabric_health` (with `fabric` or `kind` to narrow): switches, port-channels,
   ports with errors, credit loss or TxWait, slow-drain suspects, logged-out HBAs.
2. `fabric_congestion` and `port_anomalies` (ports off their normal; `switch`
   to narrow).
3. Slow drain: `slow_drain_coverage` (which switches lack protection) and
   `path_latency` with no arguments for slow and imbalanced paths.
4. Optics: `fabric_optics` now and `optics_forecast` for SFPs getting worse.
5. Switches: `fabric_switch_health`, `switch_config_diff` (what changed in the
   config), `port_monitor_audit` (policy gaps).
6. Zoning and redundancy: `health_checks` with area `zoning`, and `failure_pairs`.
7. Drill into one port with mds-mcp only when SANset points at it.

The site's MDS have no ISLs: port-channels are uplinks to UCS FIs. Do not
report ISL or transit problems for them.

## Answer

Problems by severity, each with switch/port, the number (errors/min, TxWait %,
dBm) and the hosts or arrays behind it. Then what is fine.
