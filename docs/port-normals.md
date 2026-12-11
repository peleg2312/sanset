# Ports off their normal (hour of the week)

Fabric > Traffic > **Ports off normal**, `GET /api/fabric/port-normals`, MCP tool `port_anomalies`.
Code: `internal/api/portnormals.go`. The seasonal normals in docs/anomaly.md cover storage groups,
volumes and VMs; this does the same for ports. A row reads like:

> mds-a-03 fc1/25: 4.6x its usual Friday 14:00 receive traffic (586 MB/s, usually 128 MB/s) — esx-r03-10

## What is judged

| Port | Numbers | Source series |
| --- | --- | --- |
| MDS switch port | receive and send traffic (B/s), utilization (%) | `sanset_mds_port_rx/tx_bytes_per_second`, `sanset_mds_port_utilization_ratio` |
| MDS switch port | CRC errors, timeout discards, link resets (credit loss), per hour | the `_total` counters, plausible 15-minute steps (as Congestion) |
| MDS switch port | TxWait, RxWait (% of the time) | `sanset_mds_port_txwait_total`, `_rxwait_total` |
| PowerMax front-end port | traffic (MB/s), busy (%) | `sanset_powermax_fe_port_host_mbs`, `_percent_busy` |
| NetApp FC LIF | read and write traffic | Harvest `fcp_lif_read_data`, `fcp_lif_write_data` |
| NetApp FC port | use (%) | Harvest `fcp_util_percent` |

PowerFlex SDS ports are not judged: SANset stores no per-SDS traffic series.

## How

- **Normal**: for the hour that starts now (local clock), the value of that hour in each of the last 4
  weeks. Normal = the median of those weeks; spread = 1.4826 x their median absolute deviation (the mean
  absolute deviation when that is 0), as Odd one out (docs/outliers.md). One odd week (a holiday, last
  week's incident) does not move it.
- **Off normal** (all of them): at least `anomaly_z` (3) spreads above the normal, at least 2x the normal
  (or any amount when the normal is 0, "usually none"), and over a floor that makes it news: 20 MB/s of
  traffic, 10% utilization, 20% FE busy or FC port use, 10 CRC errors an hour, 5 discards an hour,
  1 link reset an hour, 1% TxWait or RxWait. The spread is at least 10% of the normal and a quarter of the
  floor. A **drop** counts for traffic only: under a quarter of a normal that is over the floor.
- **Now**: the last 15 minutes; error counts the last hour.
- **Learning**: a port number with fewer weeks of data than `learn_days` asks (14 days: 2 weeks) has no
  normal and is not judged. With `learn_days` under 7 (labs) the season is the day.
- **Not read is not zero**: only ports with a number now are judged. A number family with nothing now is
  listed as "not read".
- One row per port: its worst number; the others in "also".
- Port-channels (here: uplinks to the UCS FIs) are judged as a whole for traffic; their members only for
  errors. The FI uplink row shows how many hosts are behind it. The site has no ISLs.

## Who is on the port

From the fabric logins (FLOGI/FCNS, `topology.FabricPorts`): a host HBA (link to the host), an array
front-end port, or a UCS FI uplink. A PowerMax FE port or NetApp LIF row names the switch port it logs in on.

## Cost

13 numbers. Normals: one range read per number with a one-week step (4 points), so 13 range reads an
hour; across a DST change (the same wall-clock hour is not 7 x 24 h back) one short read per week
instead. Now: 13 reads, the answer cached a minute and warmed. About 6,300 switch ports plus array ports
at full scale: the estate-wide answer is built once; filters and paging work on it in memory. No source is read.

## Incidents

The worst 10 ports off normal a cycle join the off-normal signals (settled over two cycles like the
others). A front-end port on a director that is already a root cause on Home is left out.

## Demo

Two ports planted off normal: a host HBA port at 4.5x its traffic and a PowerMax FE port at 4x its MB/s,
both since the demo incident. A third host port runs a daily backup around the time of day now (4x its
quiet traffic every day): busy now, but normal for this hour, so it is not listed. Test:
`TestDemoPortNormals`.

## Assumptions

- Harvest FcpLif series carry `svm` or `vserver`; both are read.
- Definition-change markers (N6) are not on main yet: a source upgrade that changes a counter's meaning
  shows here until 4 new weeks of history are in.
