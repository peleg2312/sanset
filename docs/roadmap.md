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
| 4 | Flag one PowerFlex volume bound by PVs in two OpenShift clusters | On a real site that is data corruption |
| 5 | Impact: switches that only carry ISL transit | A core switch reboot is under-counted when neither end sits on it |
| 6 | Impact: PowerFlex SDS or gateway down | PowerFlex VMs have no maintenance answer |
| 7 | A list of every ONTAP volume (not only the ones Reclaim flags) | NetApp search hits with no ESXi device have no full page |
| 8 | NetApp FC LIF WWPNs from Harvest | LIF to cluster link now comes from LUNs on the same HBA |
| 9 | ONTAP snapshot count per LUN volume in the delete check | Today listed under "Not checked" |
| 10 | Unmapped PowerFlex volumes ESXi still uses: show as a risk | Today they just drop out of Reclaim |
| 11 | I/O size and read/write mix per storage group and LUN | Explains "slow but not busy" cases |
| 12 | sansim: same-named VMs across vCenters, stale RDMs, LUN conflicts | The audit could not test these paths |

## Later

- Morning brief (the daily report covers most of it).
- MDS OBFL history, FPIN and port-monitor trips (need probe output first, docs/congestion.md).
- PowerMax write pending and SRDF/S cost in the slow-VM diagnosis; ESXi DAVG/KAVG.

## Done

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
