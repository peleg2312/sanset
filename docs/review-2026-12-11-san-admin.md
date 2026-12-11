# SAN admin review, 2026-12-11

A senior SAN admin walked the local demo (`sanset-demo` at site scale, 36,181 VMs, `sanset api`, Chromium)
through the morning agenda: Home triage, "why is this VM slow", the SAN path, six game days in Detective
mode, Capacity, Fabric, Risks, Changes, and phone width. Read-only throughout: nothing was written to any source.

Screenshots were taken locally (not in the repo). Each finding: page, what is wrong, what a SAN admin expects.

## Fixed in this round

| # | Page | What was wrong | What a SAN admin expects | Fix |
|---|---|---|---|---|
| 1 | Home, Inventory risks | Header said 9, footer "All 8 risks"; a row read `nvme_namespaces` (a build summary, "12 NVMe namespaces from Harvest, 10 linked", not a risk) | Risks only, one count | `infoIssues` (nvme_namespaces, nvme_powermax, vast_volumes) left out; header and footer count the same rows |
| 2 | Incidents, Home, VM page | Every slow NetApp volume became an "aggregate" root cause, and all 26 joined one incident "NetApp ntap-01 aggregate aggr1_01 (+25 signals), 271 VMs". app-na-throttle (QoS on vol_esx_throttle, on aggr1_02) pointed at the aggr1_01 incident | A QoS limit on one volume is that volume's problem; separate aggregates are separate incidents | Lone slow volume is named as the volume and opens its page; several read "N slow volumes on aggregate X"; aggregate and pool signals no longer list the whole cluster/system as their subject |
| 3 | Incidents | With 2 fixed, 18 single-VM NetApp volumes joined a PowerMax SRDF incident, and PowerFlex pools joined busy PowerMax directors: an aggregate's "path" holds the PowerMax array of its VMs' other datastores | One incident never mixes unrelated arrays | A signal keeps only its own storage system's elements (`storageSystem`), host-side elements stay |
| 4 | Incidents | "Mds-a-06 fc2/42: 5.0x its usual…" | Switch names as typed on the switch | No upper-casing of titles that start with a switch name |
| 5 | VM page checklist | "Changes, 24 h: Nothing changed on its path" right above "Setting changed at 14:50: QoS policy none → pg_sql_std (max 300 IOPS)" | The checklist and What changed agree | Setting changes (QoS, host I/O limit, queue depth, path policy) count, "See" scrolls to What changed |
| 6 | VM page checklist | "Worst in 24 h: 1.4 ms" on a VM with 14 ms reads now (peak was writes only) | Worst of reads and writes | Diagnosis returns `ReadPeak`; the line says "per read" or "per write" |
| 7 | VM page, Per-path latency | Host port at 97% busy and 18% TxWait, yet the card said "the time is spent before the SAN, in the ESXi host" | SAN Analytics times the exchange at the analytics port; a full or slow-draining host-side link is outside that number | Wording names the host-side links and FI uplinks too, and points at What changed |
| 8 | Game days (simulated) | SAN Analytics is not simulated: "1.0 ms on its paths, normal" next to a made-up 20 ms VM steered players to the host (Cases 05, 11, 13) | Clues never contradict the case | In a simulated practice view `/api/paths/latency` answers empty |
| 9 | Home, Fabric at 390 px | Page scrolled sideways (Home 449 px: "Needs you now" links; Fabric 627 px: hub tabs and the switch table) | No sideways scroll on a phone | Links wrap under the title; grouped hub tabs wrap inside a group; switch table scrolls in its own box |

## Open (not fixed here)

| # | Page | What is wrong | What a SAN admin expects |
|---|---|---|---|
| O1 | Demo fabric (SAN path, Fabric, Problem ports) | Demo has ISLs: na-sql-01's HBA logs in on mds-a-01 fc2/26 and its LIFs sit on mds-a-03 fc9/20; ESXi hosts show as directly on MDS fc ports. The site has **no ISLs** and UCS FIs in NPV log in through MDS F port-channels | Initiator and target on the same switch; the host-side MDS hop is the FI's port-channel. Every demo path and case now teaches the wrong topology (internal/demo/estate.go "Two ISLs per switch") |
| O2 | VM Full SAN path, PowerMax | "Everything on this path" stops at the storage group: no SRP. NetApp shows the aggregate | SRP linked like the aggregate (PathRow has no SRP field) |
| O3 | Game days | Start and run answers carry the scenario id (`quiet-throttle`, `pm-cold-reads`) and the case list ids are the real names: one look at the network tab spoils the case | Opaque ids for players (`case-01`) mapped back on the server |
| O4 | Game days, tickets | Tickets say "since yesterday evening", "since this morning", "even at night", but every sim starts 1 hour before the game (SimLead) | Ticket time matches the data, or SimLead follows the ticket |
| O5 | Game day Case 04 | Aggregate at 138% headroom and 78% disk busy while every volume on it reads 0.3 ms and "worst volume latency" lists the permanent demo volumes; the VM's LUN at 15 ms is not on its volume | A busy aggregate raises its volumes' latency in the sim too |
| O6 | Object pages, tab badges | aggr1_01 shows "Volumes 1, VMs 1" with 36 volumes on it (the badge counts flagged rows) | A count, or a red dot with a tooltip "1 off normal" |
| O7 | VM page | Windows disagree: chart 6 h, What changed 6 h, Why it is slow 15 min, Who is hurting 3 h; the picker drives only the chart | One window per page, or each panel says its own next to the picker |
| O8 | VM page, Storage card | app-na-throttle's red card leads with SG_GEN_04 (healthy) "and 1 more"; the fault is vol_esx_throttle | Lead with the object at fault |
| O9 | VM page, Team notes | "Runbook: remove a LUN" offered on a QoS throttle | Notes matched on the cause, not on words like LUN |
| O10 | Capacity | Array row "ntap-01 … Full in 30 d" is its fullest aggregate (aggr1_02); the array has 134 TB free | "First pool full in 30 d" on array rows |
| O11 | Home, Arrays busiest first | 20 of 25 PowerMax arrays carry "×5 … ×16 normal" (worst group vs its normal) | A floor (ms over the slow line) before an array gets the badge, else it is noise |
| O12 | VM header | na-sql-01 shows NVMe namespace NVF_01 as "LUN" | "Namespace" for NVMe devices |

## Agenda answers

1. **Morning triage.** Home names the late source first (unis04, 7,450 VMs on stale numbers) and the UCS FI-B
   with uplinks down; both are actionable. Before the fixes the NetApp line sent you to the wrong aggregate.
2. **Why is this VM slow.** app-na-throttle: the root (QoS on vol_esx_throttle, 4.4 ms of 7.4 ms in QoS) is clear
   and the numbers agree between VM, volume and LUN pages, except the ratio (VM page "19×" against the median before
   the rise, volume page "×17.1" against the 7-day median). na-sql-01, hana-prd-01 and pf-app-001 are healthy in the
   demo; hana-prd-01 says Healthy while its array's numbers are 25 min old (the stale banner is there).
3. **Navigation.** Every box on the SAN path is a link (host, HBA to the host's paths, FI, MDS ports, zones, LIFs,
   nodes, volumes, LUNs, aggregates, array). Gaps: O2. Object pages are short (900-1,500 px).
4. **Game days.** Played 01, 04, 05, 11, 13 and 30 in Detective mode. All solvable without hints from "What changed"
   and the object pages; names do not spoil (codenames, generic VM). Unfair bits: 8 (fixed), O3, O4, O5.
5. **Trust in an outage.** Capacity and Fabric read right. Incidents and root causes were the weak spot (2, 3);
   after this round they group by storage object and never across arrays.
6. **Look and feel.** Readable and dense in a good way on a laptop; on a phone two pages scrolled sideways (9).
