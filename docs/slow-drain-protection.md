# Slow-drain protection coverage

A slow device (an HBA that takes its frames too slowly) fills the switch buffers that every other device on that
switch shares. Cisco MDS has ways to stop that: DIRL slows the slow port, FPIN tells the device it is congested,
port-monitor portguard flaps or shuts the port. This page shows, per switch, which of them are on, and lists the
ports that stalled again and again in the last 30 days with nothing to stop them.

Page: **Congestion > Protection** (`/congestion?view=protection`). API: `GET /api/fabric/slowdrain`
(`site`, `fabric`, `switch`, `coverage`, `kind`, `q`, `offset`, `limit`). MCP tool: `slow_drain_coverage`.
Code: `internal/api/slowdrain.go` (join, API), `internal/api/slowdrain_rules.go` (version table, config reader,
coverage rules), `internal/topology/slowdrain.go` (logins with VMs).

SANset changes nothing. Switch fixes are text for a person in a change window; host fixes (ESXi and driver versions)
go through a vSphere Lifecycle Manager image in vCenter.

## What it reads (no new source call)

| Fact | From |
|---|---|
| NX-OS release per switch | `sanset_source_info{version}` (show version), as on Advisories; else the `version` line of the config copy |
| Port-monitor policies, `feature fpm`, timeouts | the newest daily config copy (docs/config-backup.md, `switch_config_latest`) |
| Who is logged in on each port, their hosts and VMs | topology: `fabric_logins`, `hbas`, `hosts`, `vms` (NPIV logins behind a UCS uplink included) |
| ESXi build, HBA driver and version | kuparashit esx export, as on Interop (docs/interop.md) |
| Stalls, 30 days | two range reads, one point a day, of the MDS counters (below) |

The two reads (cached per snapshot and hour):

    max by (instance, port) (count_over_time((<TxWait 15-min step> >= <warn ticks>
        and on (instance, port) avg_over_time(sanset_mds_port_utilization_ratio[15m]) < <port warn>)[1d:15m]))
    max by (instance, port) (sum_over_time(<credit loss 15-min step>[1d:15m]))

A **stall** is a 15-minute window with TxWait at or over the TxWait warning level (Settings, 1%) on a link under
the busy level (70%): slow drain, not a full link (that is over-utilization, docs/congestion.md). The 15-minute steps
are the plausible ones only (a counter reset never counts as millions of ticks).

## Repeat offenders

A host, UCS uplink or array port is a repeat offender when its stalls plus credit-loss recoveries in 30 days are at
least `api.slow_drain.min_windows` (4) on at least `api.slow_drain.min_days` (2) different days.

**Score** = (stalls + credit losses) x VMs whose hosts log in on the same switch (at least 1). The VMs on the switch
share its buffers, so they are who a stall can hurt. Rows: unprotected first, then not known, portguard only,
protected; by score inside each.

## Coverage of one offender

| Coverage | When |
|---|---|
| protected | DIRL is on for the port's switch, or the switch sends FPIN **and** the host acts on it |
| portguard | only port-monitor portguard (flap or error-disable): stops the spread, the host loses that path |
| unknown | a fact that decides it is not read (no config copy, release unknown, driver not in the table) |
| unprotected | none of the above |

FPIN needs both sides: a switch that sends it to a host that ignores it (or must keep it off, below) protects
nothing, and a host that could act on it gets nothing from a switch that does not send it.

**Shared ports.** Behind a UCS fabric interconnect many hosts log in on one F port-channel. DIRL and portguard act
on the whole port, so they slow or cut every host behind it; the row says so. The host side is the weakest host
behind the port. When no ESXi login is known on an uplink, the host side is "not known".

**Array ports.** The array's own FPIN handling is not read: host side "not known"; DIRL or portguard still count.

Congestion isolation (`portguard cong-isolate`) is shown but not counted: it moves the slow flow to a low-priority
lane on ISLs, and the site's fabrics have no ISLs.

## Switch side

Per switch: the release (can it do DIRL and FPIN), `feature fpm`, the active port-monitor policies for edge ports
(a policy with `logical-type edge`, or with no logical type; `port-monitor activate <name>`), their portguard
actions, and the edge timeouts:

| Config | Means | Counted as |
|---|---|---|
| `feature fpm` + `counter ... portguard DIRL` in an active edge policy | DIRL | protection, release 8.5(1)+ |
| `feature fpm` + `portguard FPIN` or `portguard congestion-signals` | the switch sends FPIN | protection if the host acts on it |
| `portguard flap` or `portguard errordisable` | the port is reset or shut | portguard |
| `system timeout slowport-monitor <ms> logical-type edge` (8.x: `mode F`) | slow ports are logged | shown; off by default |
| `system timeout no-credit-drop <ms> logical-type edge` | frames for a stuck device are dropped sooner | shown; off by default |
| `system timeout congestion-drop <ms> logical-type edge` | frames held longer are dropped | shown; 500 ms default, 200 ms lowest |

A switch with no config copy: DIRL, FPIN and portguard are "not known" (DIRL and FPIN are "no" when the release
cannot do them). "What would help" lists the missing steps in plain words.

The config is read with a small reader of only these lines (`parseProtection`). Another branch builds the shared
port-monitor policy parser (docs/port-monitor.md); this reader should switch to it once that lands.

## Version table

Host side, per ESXi HBA (verdict yes, no, bug, unknown; site rows first, then this table, first match wins):

| ESXi | Driver | Verdict | Source |
|---|---|---|---|
| no build in the export | any | unknown | |
| before 8.0 U2 | any | no: ESXi has no FPIN handling | [Cisco 223037](https://www.cisco.com/c/en/us/support/docs/servers-unified-computing/ucs-hypervisors-operating-systems/223037-troubleshoot-temporary-storage-path.html) |
| 8.0 U2 to 8.0 U3d | any | bug: the StorageFPIN memory bug loses paths (nfnic); Broadcom and Cisco advise FPIN off | same; [fixed in 8.0 U3e](https://community.cisco.com/t5/unified-computing-system-discussions/bug-storagefpin-on-esxi-8-0-u2-and-newer-fixed/td-p/5280500) |
| 8.0 U3e and later, 9.0 | nfnic 5.0.0.45 and later | yes (also in NPV mode, behind a UCS FI) | [Cisco VIC 4.3(5) release notes](https://www.cisco.com/c/en/us/td/docs/unified_computing/ucs/release/notes/VIC/4-3/b-release-notes-for-cisco-ucs-virtual-interface-card-drivers-release-4-3.html), [VIC 6.0 notes](https://www.cisco.com/c/en/us/td/docs/unified_computing/ucs/release/notes/VIC/6-0/b-release-notes-for-cisco-ucs-vic-drivers-rel-6-0.html) ("FPIN feature is supported on ESXi 8.0U3 and ESX 9.0") |
| 8.0 U3e and later | nfnic before 5.0.0.45 | no | VIC 4.3(5) notes |
| 8.0 U3e and later | lpfc, qlnativefc | unknown: the vendors' ESXi driver notes name no FPIN minimum | Broadcom Emulex ESXi 14.4.576.11 notes, Marvell qlnativefc notes (no FPIN entry) |
| any | other driver | unknown | |

ESXi builds written as `8.0.3-<build>` are compared on the build inside the 8.0.3 train (8.0 U3e = 24674464).
Builds of other trains (8.0.2-*) are judged by the train.

Switch side (Cisco MDS 9000 Interfaces Configuration Guide 9.x, Congestion Management, feature history,
[link](https://www.cisco.com/c/en/us/td/docs/dcn/mds9000/sw/9x/configuration/interfaces/cisco-mds-9000-nx-os-interfaces-configuration-guide-9x/congestion_avoidance_isolation.html)):

| NX-OS | Adds |
|---|---|
| 8.1(1) | congestion isolation; `system timeout ... logical-type core/edge` (congestion-drop 200-500 ms) |
| 8.5(1) | Fabric Notifications (FPIN, congestion signals), DIRL, congestion isolation moved to FPM |
| 9.2(1) | Fabric Notifications out of preview (production) |
| 9.3(1) | DIRL on NPV switches |
| 9.4(5) | FPIN without PLOGI |

So the site's 8.4 switches can do neither DIRL nor FPIN: an upgrade is the first step there.

## Config

| Key | Default | What |
|---|---|---|
| `api.slow_drain.min_windows` | 4 | stalls plus credit losses in 30 days for a repeat offender |
| `api.slow_drain.min_days` | 2 | ...on at least this many days |
| `api.slow_drain.host_fpin[]` | | site rows: `driver`, `min_version`, `min_esxi`, `verdict` (yes/no), `note` |

Example, once Broadcom confirms an lpfc release:

```yaml
api:
  slow_drain:
    host_fpin:
      - {driver: lpfc, min_version: "14.4.0", min_esxi: "8.0U3e", note: "Broadcom case 1234"}
```

## Demo and sansim

Demo: switch position 01 has DIRL and FPIN with slowport monitor and no-credit-drop, 02 FPIN only, 03 and 05 the
sample's portguard flap, 04 and 06 nothing; 05 and 06 run NX-OS 8.4(2c) (no DIRL or FPIN). Repeat offenders: the
live incident's slow-drain ports, one host port per switch with hosts, mds-a-02's UCS uplink, and an array port on
mds-a-04/05/06. The demo hosts run ESXi 8.0U3b/c with nfnic 5.0.0.43, so their FPIN is "bug" everywhere: FPIN-only
switches leave their offenders unprotected.

sansim: protection by switch position (i % 4): DIRL and FPIN, FPIN only, flap, nothing; `-mds-releases mixed`
puts some on 8.2/8.4. `-day bad` slow-drain ports become offenders once a few days of history exist.

## Assumptions to check on site

- The kuparashit export's driver field names the driver as `nfnic 5.0.0.45` (or `nfnic-5.0.0.45`), and the build as
  `8.0U3e` or `8.0.3-<build>`. Anything else is "unknown", never a guess.
- Whether FPIN is turned on on each host (`esxcli storage fpin info get`) is not read; SANset judges the versions.
  A host on a fixed release with FPIN turned off by hand shows as "yes" though it ignores FPIN.
- UCS FI release: Cisco's VIC 4.3(5) note covers FPIN through the FI in NPV mode; the FI's own UCS Manager release
  is not checked here (Interop shows it where it is read).
- 8.0 U3e's build number (24674464) is from memory of Broadcom KB 316595: check it once on site.
- The config reader takes portguard actions from `counter` lines of active policies only; a site that applies
  actions some other way (NDFC templates that push per-port policies) may need the shared port-monitor parser.
- No health check entry yet: health checks are built from the snapshot, these facts come from the metrics store.
