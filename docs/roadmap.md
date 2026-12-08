# Roadmap

Kept by the product owner. Ranked: what hurts a storage admin most comes first.
A finished item moves to "Done" with its PR. Source of findings: the full-scale audit of 2026-12-08
(sansim, 36k VMs, 28 days of history) and docs/ux-review.md.

## Now (in flight)

| # | Item | Why |
|---|---|---|
| 1 | Site day: run `sanset probe` on every source, fill docs/probe-results.md | Every field name below "Assumptions" in each doc is a guess until then |
| 2 | Probe capture mode: save one sanitized raw answer per call (`probe -capture dir`) | Lets us turn site answers into test fixtures without live access |
| 3 | Probe checks for kuparashit and Harvest metric/label names | Two sources the probe does not cover today |

## Next

| # | Item | Why |
|---|---|---|
| 6 | Impact: PowerFlex SDS or gateway down | PowerFlex VMs have no maintenance answer |
| 8 | NetApp FC LIF WWPNs from Harvest | LIF to cluster link now comes from LUNs on the same HBA |

| 13 | `/api/vms/{vc}/{name}/hops` and the slow-VM list: read stored normals, not 28-day queries | 1-2.4 s cold on a bad day |
| 14 | A late Unisphere keeps its groups' rows as "as of", like Aria | Rows still drop after 15 min |
| 15 | Staleness per Aria instance, not all Aria at once | One Aria down marks every VM count stale |

## Later

- Morning brief (the daily report covers most of it).
- MDS OBFL history, FPIN and port-monitor trips (need probe output first, docs/congestion.md).
- Transit lanes in impact: read `show fspf internal route` or `show topology` per switch (probe first).
- PowerMax write pending and SRDF/S cost in the slow-VM diagnosis; ESXi DAVG/KAVG.

## Done

- 2026-12-08, PR 72 (bad-day audit): Home has one row per root cause (busy array, PowerFlex pool, ONTAP aggregate,
  slow-drain ports). No false green while Aria is down. Report covers every platform. MDS counter resets clamped.
  Verdicts: a bad array-side fault wins once its volume is off normal. Ask answers same-named VMs per vCenter,
  "what is wrong now" and "is the fabric ok". Flapping ports named. Heatmap warm.

- 2026-12-08, NetApp and PowerFlex listing, ONTAP snapshots, I/O size:
  - #7 Every ONTAP LUN and PowerFlex volume has a LUN row, also those no ESXi host sees (kind `no_host`,
    schema 11): `/luns?array=<cluster or system>` lists them and their page says "check first". NAS volumes show
    as one line under the cluster's LUN list. Search hits open these pages, not the Reclaim sizing list.
  - #9 NetApp LUN delete check: ONTAP snapshots on its volume (`volume_snapshot_count`) mean "check first".
  - #11 Average I/O size and read share per storage group, NetApp LUN and PowerFlex volume, from metrics
    already pulled: LUN page, a group's LUN list, and the diagnosis ("large I/O, latency per I/O is higher").
- 2026-12-08, storage owners and transit:
  - #4 Setup check `volume_two_owners` (critical): one volume bound by PVs in two OpenShift clusters, or by a PV
    and an ESXi datastore or RDM. Charged to the array (Data protection), so Health and Home list it.
  - #5 Impact on a switch or ISL port with E/TE ports says "transit lanes are not counted" when some HBA reaches
    its array ports with neither end on it. SANset reads no FSPF routes, so it does not guess (docs/fabric-pages.md).
  - #10 PowerFlex volumes ESXi uses but mapped to no SDC: risk `powerflex_unmapped_in_use` on Reclaim, and a check.
  - #12 sansim: every PV has its own volume (was 44 PVs on one); two planted two-owner cases, 3 stale RDMs,
    2 LUN conflicts, ISL port channels. Tests keep same-named VMs apart through the real Aria collector.
- 2026-12-08, PR "Day-one audit fixes":
  - Reclaim and the LUN delete check never call used, replicated (SRDF, SnapMirror) or snapshot storage safe.
    Shared datastores are judged once across vCenters. The headline leads with space back (allocated), not provisioned.
  - Devices in no storage group and no host are visible. "Unused" LUNs no longer include OpenShift ones.
  - Maintenance impact counts the array side: target switch ports, array ports, directors, switches behind an ISL.
    Unknown names return 404, not "nothing breaks". PowerFlex is IP: no fabric, no single-fabric alarm.
  - Current Aria data keeps flowing during a refill. Normals need 3 days of history. One slow rule for Home,
    Insights and Health. Home counts every critical (replication, switches, full pools).
    PowerFlex capacity is usable, not raw. Heavy pages are warmed after each topology swap.
  - NetApp in the topology (cluster, SVM, volume, LUN) from Harvest: VM path, LUN page latency, health and capacity.
    Search finds storage groups, arrays, devices, switches, ports, WWPNs and NetApp/PowerFlex volumes.
  - Short screens: menu sections fold, so the menu fits without scrolling.
- Earlier: PRs 1-69 (see git log).

## Questions for Gilad

Kept short. Answered ones move into the docs.

1. Unmapped PowerFlex volumes: SANset does not read PowerFlex replication, so it now says "check first" for all of them.
   Keep that, or call them safe with a note?
2. Real storage group naming pattern (for capacity owners, docs/capacity.md).
3. AD admin group name (`api.auth.admin_group`).
4. His VictoriaMetrics URL and auth, and Harvest host:ports (victoriametrics.external, harvest.external).
