# VM diagnosis: why is it slow

`GET /api/vms/{vc}/{name}/diagnosis` backs the "Why is it slow" panel on the VM page.
It walks the VM's SAN path, checks every hop now (15-minute average) and at its
worst in the last 24 hours, marks each hop as the likely cause, off normal, ruled
out or without data, and gives one verdict with what to check next.

## Hops and what each reads

| Hop | Source | Checks (warn / bad) |
|---|---|---|
| VM and ESXi host | Aria | write latency now, normal (4-week median), 24 h peak; **VM minus array**: bad when the VM is slow and at least 2 ms and half its latency is added before the array |
| Switch ports facing the host (FI uplinks) | MDS | utilisation 70 / 90 %; TxWait (time at zero B2B credits) 1 / 10 %; B2B credit transitions to zero (shown only); credit loss in 24 h, any; timeout discards in 24 h, any; CRC errors in 24 h 1 / 100 |
| Switch ports facing the array | MDS | same as above |
| Array front end | Unisphere FEDirector, FEPort | director busy 60 / 80 %; director queue depth used 50 / 80 %; port busy 50 / 70 % |
| Storage group | Unisphere StorageGroup | write response time (slow at 5 ms and 2× normal); IOPS against normal (1.8× = the workload grew); time over the host I/O limit 5 / 25 % |
| Storage pool | Unisphere SRP | response time, bad at 2× normal and 3 ms |
| SAN Analytics flows (when the host's switch has analytics) | MDS flows (docs/flows.md) | per HBA-to-array-port flow: ECT against its 7-day normal, DAL (the array's share), ECT minus DAL (between host and array); the flows page's rule: off when ECT ≥ 5 ms and 2× normal, in the array when DAL ≥ 0.6 × ECT, else in between |
| Noisy neighbours | Unisphere StorageGroup | other groups on the same array with IOPS at least 2× normal and 2,000 more |

TxWait is counted in 2.5 µs ticks; `increase()` over 15 minutes × 2.5 µs / 900 s gives the percent.

## How the verdict is chosen

PowerMax response time is measured inside the array, so fabric delay never shows in it.
The order:

1. Host I/O limit exceeded on a group of the VM: the array delays the I/O on purpose.
2. If a storage group is slow (bad, or off normal and carrying at least half the VM's latency), the cause is in the array:
   1. front-end director, then front-end port past its limit (with the noisy neighbour named);
   2. the pool;
   3. the group's own IOPS jump;
   4. the group alone.
3. Otherwise, the fabric:
   1. credit loss;
   2. TxWait;
   3. a port near line rate.

   Host-side TxWait means the FI uplink or the HBAs behind it return credits slowly (slow drain).
   Array-side TxWait means the array port does. High TxWait together with high utilisation is over-utilisation.
4. SAN Analytics: time lost between host and array with no port counter to explain it (ISLs, links in between); or, when no group is slow, DAL high on the VM's flows (a few slow devices the group average hides).
5. The VM is slow and nothing on the SAN is: the host or the guest (queue depth, DAVG/KAVG, inside the guest).

Hops that are off but are not the cause are listed under "Also off normal". Flows that point the same way as the verdict are marked "Confirms it". When the VM has HBA paths that are not logged in or not zoned, the verdict says so, because the VM has no redundancy.

## What it cannot see

- ESXi DAVG/KAVG and HBA counters: there is no ESXi source, so the host is judged by the VM-minus-array gap.
- Per-device array latency: the storage group stands in for its devices.
- SAN Analytics on switches without the feature: the flows hop is left out and listed here.

## Inputs added for it

- Unisphere `systems/{id}/ports` (hourly, one call per array; select `id,identifier,wwn,port_wwn`, retried without select on 400). It maps a zoned target WWPN to its FE port id (`FA-1D:4`), stored in the topology table `pmax_ports`. The attribute names are not published per release: `sanset probe` prints the first port it read, so check it on site.
- MDS: the "transmit B2B credit transitions to zero" counter (`sanset_mds_port_tx_credit_zero_total`). The key is matched loosely, like TxWait.
- The Unisphere FEPort, FEDirector, StorageGroup and SRP categories were already pulled. The diagnosis reads `PercentBusy`, `QueueDepthUtilization`, `WriteResponseTime`, `HostIOs`, `HostIOLimitPercentTimeExceeded` and `ResponseTime` from them.

## Demo scenarios (`internal/demo`)

| VM | What is planted | Expected verdict |
|---|---|---|
| ora-prod-db71 | Array 0412 front end saturated by an RMAN backup on SG_ORA_RAC (IOPS 3.2×) | array front end |
| sql-prd-01 | SG_SQL_PRD_RDM over its host I/O limit about half the time | storage group, host I/O limit |
| app-0420 | Slow drain (TxWait 17 %) on the fabric A switch port of its host; the array is fine | fabric, host side |
| web-017 | 11 ms added in the host; the SAN path is clean | host or guest |
| vdi-a-0014 | Not slow; its host has a fabric B HBA logged out | not slow, no redundancy |

In the demo, SAN Analytics is on every switch but mds-a-06 and mds-b-06, so sql-prd-01 has no flows row and the others do. `internal/api/demo_test.go` (TestDemoDiagnosis) checks each one.
