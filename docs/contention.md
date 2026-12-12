# Who is hurting it (contention attribution)

"Who is hurting it" on the VM page (slow VMs) and the LUN page (slow group, PowerFlex volume or NetApp LUN),
`GET /api/contention?kind=vm|sg|pf-volume|na-lun&...&window=1h|3h|6h|12h[&end=RFC 3339, within 30 days]`, MCP tool `who_is_hurting`, and in
the diagnosis (`Diagnosis.Contention`, one "Who is hurting" line under the verdict) when the cause is in the
array. Code: `internal/analysis/contention.go`, `internal/api/contention.go`.

## Rule

Over the window (default 3 h, 5-minute steps):

1. The victim's latency: one change point (least squares split). No step up of 1.5x that explains 30% of the
   variance: `steady`.
2. Its own load across that change: IOPS (and MB/s when known) after / before. 1.5x or more, or 1.2x with
   correlation 0.6: `self` ("look at what it runs").
3. Otherwise, or when a neighbour rose first by 2x and 1.5x more than the victim: `contention`. Candidates
   whose load correlates 0.5 or more with the victim's latency and rose 1.3x, adding at least 50 IOPS (5 MB/s when only MB/s is known); ranked changed-before first,
   then same time, then after, then by correlation. Top 5, each with the shared element, rise, correlation and
   when it changed (minutes before the victim).
4. Latency up, own load flat, nobody rose: `unclear` (array back end, replication or fabric).

## Candidates (picked from the topology before any query)

| Victim | Candidates and shared element |
| --- | --- |
| Storage group | every other group on its array: "director FA-1D" when their hosts reach a common director (`GroupPorts`), else "pool (SRP)" |
| VM | the groups on its arrays (as above, at most 2 arrays), and the other VMs on its host ("its HBAs") |
| PowerFlex volume | the other volumes of its pool |
| NetApp LUN | the other volumes on its aggregate (Harvest `volume_labels`) |

Queries: 4 to 8 `query_range` calls at the window's step, cached one minute per object.

## Demo

The RMAN backup on SG_ORA_RAC starts 10 minutes before the Oracle groups slow down (`GroupInfo.Lead`):
`/api/contention?kind=sg&array=000197900412&sg=SG_ORA_PROD` and VM `ora-prod-db71` show contention with
SG_ORA_RAC first. The `pmax-group-load` case's VM is self-inflicted.

## Not covered

ISLs, FI uplinks and per-path I/O: no per-object load on them (the noisy neighbours page covers busy ISLs).

## Assumptions to check on site

- `sanset_vm_write_kbps` / `sanset_vm_read_kbps` (Aria `virtualDisk|write_average`) are KB/s; without them a
  VM's I/O size change is not seen.
- Harvest `volume_labels` carries `aggr`.
