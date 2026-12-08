# What if: workload simulation and placement

Page: Change and maintenance > What if (`/whatif`). API: `POST /api/whatif`,
`GET /api/whatif/options?q=` (picker), `GET /api/whatif/examples` (demo presets).
MCP tool: `what_if`. Code: `internal/api/whatif.go`, `internal/topology/whatif.go`.

Like Pure1 Meta workload simulation or a Turbonomic plan, but with a linear model
SANset can explain line by line. No model (LLM) involved; no source is called.

## What you pick

- Objects: PowerMax storage groups (`sg:array/name`), PowerFlex volumes
  (`pfvol:system/name`), NetApp volumes (`navol:cluster/svm/name`), VMs
  (`vm:vcenter/name`) or an OpenShift namespace (`namespace:cluster/ns`). Names
  repeat across arrays, clusters and vCenters: the picker always sends the
  qualified form; a bare name takes every object of that name. VMs and
  namespaces are turned into the groups and volumes they sit on; the whole group
  is simulated (the page says so). At most 20 groups and volumes.
- Action: scale the load x0.5 to 3, move to an array or pool, clone to an array
  or pool (the copy runs x0 to 3 of the load, default 1), or a new workload
  (IOPS, MB/s, size, host cluster as `vcenter/cluster`).
- New workload with no target: placement. Every PowerMax array is ranked by path
  fit (the cluster's hosts zoned on both fabrics, one, none), then by the smallest
  headroom left after placing it. PowerFlex pools and ONTAP aggregates follow, on
  capacity alone.

Request: `{"Objects":["SG_ORA_RAC"],"Action":"move","Target":"0967"}`, or
`{"Action":"new","IOPS":3000,"MBs":100,"SizeGB":10240,"Cluster":"SQL-PROD"}`.

## The model

- Load: each group's IOPS and MB/s at each of the 168 hours of the week, the
  p95 of the last 4 weeks (one `query_range` of 28 days at a 1-hour step per
  metric, bounded to the picked groups). Peaks add up only when they meet.
  Summing p95s of several groups errs high.
- Front-end busy (PowerMax FEDirector and FEPort PercentBusy): grows with IOPS at
  the array's own rate, k = 4-week summed busy / 4-week total IOPS. New I/O
  spreads evenly over the ports the hosts are zoned to on that array (all its
  ports, with a note, when they are not zoned yet). No fixed share, so it errs
  high. An array with no I/O history borrows the median k of the others.
- Write pending: grows with the array's I/O (4-week average WP / IOPS).
- ISLs: a lane (host HBA to array port) whose ends log in on different switches
  crosses the host switch's ISLs (E/TE ports; port channels only, when there
  are any). Its share of MB/s spreads over them against line rate (32G =
  3,200 MB/s). ISLs that move less than 0.5% are counted, not listed.
- SRDF: the replicated group's write MB/s (MB/s x write share). Link capacity
  is not read, so no limit; a move says replication does not move with it.
- Capacity: what the objects hold (`alloc_bytes`, else size) leaves or lands in
  the pool; runway at the Capacity page's 90-day growth fit.
- Before and after are the busiest hour of the week. Red: over the bad limit
  from Settings (director, port, ISL), pool 95% or 30 days; amber: warning
  (85% or 90 days). The verdict counts only resources the change makes worse.
- Placement uses each array's busiest hour of 4 weeks
  (`max_over_time(quantile_over_time(0.95, …[1h])[28d:1h])`), flat new load added.

Answers are cached 5 minutes per scenario and snapshot. About 8 to 14 range
queries per scenario; placement adds 7 instant queries over all arrays.

## Not modelled (said on the page)

Load on PowerFlex and NetApp (no front-end busy to scale): capacity only. FSPF
routes (every ISL of the host switch counts). RDF link capacity. Masking views
and port groups (zoning stands in for them). Data reduction of a clone.

## Demo

Browser demo presets (`demo.Estate.WhatIfExamples`): move SG_ORA_RAC to the
emptiest array (its RMAN backup overloads the target's front-end ports), place a
new 3,000 IOPS SQL workload, and the VDI boot storm doubled. With `sanset-demo`
the presets are not served; open
`/whatif?action=move&objects=SG_ORA_RAC&target=<array>&go=1` instead.

## Assumptions to check on site

- `sanset_powermax_storage_group_host_writes` exists next to `host_ios` (write
  share; 40% is assumed without it).
- FEPort ids are `DIRECTOR:PORT` (`FA-1D:4`), so a port's director is the part
  before the colon, matching FEDirector ids.
- `switch_ports.speed` reads like `32G` or `128G` for ISLs and port channels;
  member ports of a port channel also show mode E.
- `sanset_mds_port_utilization_ratio` is 0-1 on ISL ports and port channels.
- `sanset_powermax_srdf_state` carries `array, sg, rdf_group, mode` labels.
