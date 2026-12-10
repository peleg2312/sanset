# MDS port-monitor policy audit

The port-monitor policy is what makes an MDS switch raise an alert (and, with portguard, act) when a
port sees slow drain, credit loss, link resets or bad frames. A policy that is missing, not active on the
right port type, or set much looser than Cisco's sample lets a slow-drain host go unseen. This audit
reads every switch's policies from the daily config backup ([config-backup.md](config-backup.md)) and
says what is off, in plain words, with the config lines that would fix it.

- **No new switch call.** Everything comes from the `show running-config` copy SANset already takes once
  a day: the policies, which one is active per port type, `port-monitor enable`, slowport-monitor and the
  drop timeouts are all in it. (The built-in `default` policy's values are not; see below.)
- **Computed by the collector** at each topology build, from the newest copy of each switch (tables
  `pmon_switches`, `pmon_findings`, `pmon_meta`, added without a schema bump). The API only filters.
- **SANset applies nothing.** Fix lines are text for the engineer to review and paste.

## Where it shows

- **Switch configs > Port monitor** (`/switch-config?tab=pmon`): one row per switch (release, active edge
  and core policy, slowport-monitor, counts), the findings with filters (fabric, severity, finding kind,
  switch, text) and the config lines per finding, and the reference table.
- **Health checks**: `mds_port_monitor` (area Switches), one row per switch and port type with a critical
  or warning finding.
- API: `GET /api/fabric/portmonitor?switch=&fabric=A|B&severity=crit|warn|info&site=`. With `switch` the
  answer also carries that switch's parsed policies (`detail`).
- MCP tool `port_monitor_audit` (switch, fabric, severity).

## What is parsed

Per NX-OS 6.2 to 9.4 syntax (Cisco MDS 9000 Interfaces Configuration Guide 8.x/9.x, Command Reference 9.x,
and Cisco's "Sample MDS port monitor policy for alert" note):

| Lines | Notes |
| --- | --- |
| `port-monitor name <p>` | a block; a new policy covers all port types and the 16 default counters until said otherwise |
| `logical-type edge\|core\|all` | 8.1(1)+; older `port-type access-port\|trunks\|all` maps to edge, core, all |
| `counter <c> poll-interval <s> delta\|absolute rising-threshold <n> event <e> falling-threshold <n> event <e>` | keywords in any order |
| `... alerts syslog rmon obfl`, `warning-threshold <n>` | 8.5(1)+; no `alerts` keyword = the release's default |
| `... portguard errordisable\|flap\|cong-isolate\|cong-isolate-recover\|dirl\|fpin` | one action per counter |
| `... datarate <pct>` (rx/tx-datarate-burst), `percentage <pct>` (SFP counters) | 8.5(1)+ |
| `counter txwait warning-signal-threshold <n> alarm-signal-threshold <n> portguard congestion-signals` | FPIN congestion signals, 8.5(1)+ |
| `monitor counter <c>`, `no monitor counter <c>` | err-pkt-*, burst and SFP counters need `monitor counter` |
| `port-monitor activate [<p>]`, `no port-monitor activate <p>`, `[no] port-monitor enable`, `port-monitor check-interval <s>` | one active policy per port type |
| `system timeout slowport-monitor\|congestion-drop\|no-credit-drop <ms> logical-type core\|edge` | 8.1(1)+; older `mode E\|F` maps to core, edge; `fcoe` forms are ignored (not FC ports) |
| `feature fpm`, `fpm ...` (with sub-lines), `port-monitor fpin\|dirl\|cong-isolation-recover ...`, `feature congestion-isolation`, `congestion-isolation ...` | FPIN, DIRL and congestion isolation (FPM 8.5(1)+, the older congestion-isolation commands were deprecated in 8.5(1)); listed, not judged |
| `interface ...` / `switchport logical-type auto\|core\|edge` | per-port type overrides (8.1(1)+), listed |
| `version x.y(z)` | the release, for the fix syntax |

Unknown lines inside a policy, unknown keywords on a counter line and unknown `port-monitor` lines are
kept and listed in one note finding per switch, never dropped silently; the rest of the audit still runs.

Version differences that matter: `logical-type` came with 8.1(1) (before: `port-type`, `mode E|F`);
`alerts`, `warning-threshold`, the burst and SFP counters, DIRL and FPIN came with 8.5(1); 9.4(3) added
`tx-overutilization`. Fix lines are written in the switch's own release syntax (no `alerts` before 8.5(1),
`port-type` and `mode E|F` before 8.1(1)).

Which policy is active for a port type: a policy activated for that exact type, else one activated for
`all`, else the switch's built-in `default` policy unless `no port-monitor activate default` is in the
config. `no port-monitor enable` turns the whole feature off.

## Reference

One table in code (`internal/sources/mds/portmonitor_ref.go`): Cisco's sample **EdgePorts** and
**CorePorts** policies from the MDS monitoring quick start guide
(https://www.cisco.com/c/en/us/td/docs/dcn/whitepapers/qsg-monitoring-alerting-cisco-san-100.html,
written for NX-OS 8.4(2)). Rising / falling (event), poll interval:

| Counter | Edge | Core |
| --- | --- | --- |
| link-loss, sync-loss, signal-loss, invalid-crc | 5 / 0 (4), 60 s delta | same |
| invalid-words | 1 / 0 (4), 60 s | same |
| tx-discards, timeout-discards | 50 / 10 (3), 60 s | 100 / 10 (3), 60 s |
| lr-rx, lr-tx | 5 / 1 (2), 60 s | same |
| credit-loss-reco | 4 / 0 (2), 60 s | 1 / 0 (2), 60 s |
| tx-credit-not-available | 10 / 0 (4), 1 s | same |
| tx-datarate | 80 / 79 (4), 10 s | same |
| err-pkt-from-port, err-pkt-to-xbar, err-pkt-from-xbar | not monitored | 50 / 0 (3), 60 s |
| tx-slowport-oper-delay | 50 / 0 (4), 1 s absolute | 80 / 0 (4), 1 s absolute |
| txwait | 20 / 0 (4), 1 s | same |
| state-change, rx-datarate | not monitored | not monitored |

The guide also says: slowport-monitor is off by default, set it to 1 ms on core and edge ports; start with
notifications only and add portguard actions after a few weeks of soaking the thresholds.

Override single values with `collector.port_monitor.reference` (type, counter, poll, mode, rising, falling,
event, off) and the slowport delay with `collector.port_monitor.slowport_ms` ([config.md](config.md)). The
page shows how many values the site changed. A change takes effect at the next topology build.

## Findings

| Kind | Severity | When |
| --- | --- | --- |
| Port monitor off | critical | `no port-monitor enable` |
| No policy | critical on core ports when `feature npiv` is on (UCS FI uplinks: every host behind them), else warning | no active policy for edge or core ports |
| Default policy only | warning | only the built-in default is active: one set for both types, values not in the config |
| Counter not monitored | warning for slow-drain counters (credit-loss-reco, tx-credit-not-available, txwait, tx-slowport-oper-delay, timeout-discards, tx-discards, lr-rx, lr-tx), else note | the reference monitors it, the active policy does not |
| Default values | note | a default counter with no `counter` line: the switch's own value applies and cannot be checked |
| Looser | warning for a slow-drain counter at least ×2 looser, else note | see the math below |
| Stricter | note | more alerts than the reference; fine if wanted |
| Portguard shut | critical on core ports with NPIV (an FI uplink or port-channel member is shut), else warning | `portguard errordisable` |
| Portguard flap | warning on core ports with NPIV, else note | `portguard flap` resets the link |
| Slowport off | warning | no `system timeout slowport-monitor` for edge or core; also says when tx-slowport-oper-delay is monitored (it stays 0) |
| Slowport delay | note | set above the reference (1 ms) |
| Not to syslog | note | the counter has `alerts` without `syslog` (SANset's Events page and the syslog server miss it) |
| Edge / core | warning | a policy named for one type is active on the other |
| One policy for all | note | one custom policy for edge and core |
| Differs from most | note | a setting differs from the value most switches have (more than half of all switches) |
| Differs from twin | note | differs from the fabric twin (same position by name on the other fabric, same site), when not already flagged against most switches |
| Unknown lines | note | lines SANset does not know (newer release), left out |

**Looser / stricter math.** Each counter is compared with the reference as a single factor (×2 = twice as
loose). Counts (link-loss, credit-loss-reco, discards...) are compared as a rate: rising threshold divided
by the poll interval, so `5 per 60 s` equals `10 per 120 s`, and `4 per 30 s` is twice as strict as
`4 per 60 s`. Percentages (tx-credit-not-available, txwait, datarate) and milliseconds
(tx-slowport-oper-delay) are compared by the threshold, and a longer poll interval also counts as looser
(the average over a longer time hides short stalls): the factor is the larger of the two when both point
the same way, their product when one is looser and the other stricter. Within 5% counts as equal. A
different delta/absolute mode is a note. FPIN-only `txwait` lines (signal thresholds, no poll interval)
are not compared.

## Site notes

At this site the MDS switches have no ISLs: the port-channels are uplinks from UCS fabric interconnects in
NPV mode, and the ESXi hosts log in behind them. Since NX-OS 8.1(1) a link to an NPV switch counts as a
**core** port, so the core policy is the one that watches the hosts' traffic, and an errordisable there
takes a path away from every host behind that FI. Edge ports are mostly array ports.

## Demo and sansim

The fake running config (`mds.SampleConfig`, used by the demo estate and sansim) carries Cisco's sample
edge and core policies in 9.4 syntax with a few gaps per fabric, by position in the fabric: switch 2 of
fabric A has no core policy active, switch 5 of fabric A has slowport-monitor off on core ports, switch 3
of fabric B has portguard errordisable on core credit-loss-reco, switch 6 of fabric B does not monitor
txwait on edge ports, and the drifting switch (mds-b-03 in the demo, mds-a04 in sansim) has
tx-credit-not-available at twice the threshold. Demo names: mds-a-02, mds-a-05, mds-b-03, mds-b-06;
sansim: mds-a02, mds-a05, mds-b03, mds-b06.

## Assumptions

- The running config shows every counter line of a custom policy (as Cisco's examples do) and
  `no port-monitor activate default` when the default was deactivated. A counter a policy does not name is
  taken as on the switch's default values (note "Default values").
- The built-in default policy's thresholds are not read (they would need `show port-monitor`); a switch on
  it gets one "default policy only" finding with a full edge and core policy as the fix.
- Cisco's sample values are a start, not a rule: the guide says to tune them per site. Put the site's
  values in `collector.port_monitor.reference` and the audit compares with those.
- Some releases may refuse to change an active policy; then deactivate it, change it, activate it again.
