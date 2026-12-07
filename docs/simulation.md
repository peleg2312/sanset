# Full-scale simulation (`sansim`)

`cmd/sansim` serves fake versions of every source at the site's scale, so the
real `sanset collector`, topology build and API run end to end without the site.
No outbound calls: everything listens on 127.0.0.1.

    go build -o /tmp/sansim ./cmd/sansim && go build -o /tmp/sanset ./cmd/sanset
    /tmp/sansim -dir /tmp/sansim -scale full -port 19000      # or -scale small; -vm URL if VictoriaMetrics is not on 127.0.0.1:8428
    SIM_PW=x /tmp/sanset probe     -config /tmp/sansim/config.yaml
    SIM_PW=x /tmp/sanset collector -config /tmp/sansim/config.yaml
    SIM_PW=x /tmp/sanset api       -config /tmp/sansim/config.yaml   # UI on 127.0.0.1:18100

It writes the kuparashit exports, a self-signed CA (`ca.pem`) and a config
with 44 sources (ports 19000-19043). The collector writes to a
VictoriaMetrics at 127.0.0.1:8428 if one runs there.

## What the estate holds (`-scale full`)

14 vCenters, 2,540 ESXi hosts (2 HBAs each, fabric A and B), 159 clusters,
36,180 VMs of which 1,100 carry 20 to 60 RDMs, 9,740 datastores (100 of them on
PowerFlex, the other 100 PowerFlex volumes are RDMs; one cluster in ten also has
4 NetApp datastores and 6 NetApp RDMs, reached over FC through 2 ONTAP LIFs per
fabric; a third of the VMs in those clusters live there), 24 PowerMax arrays on 5 Unisphere servers (57k devices, storage
groups per cluster and per RDM VM, a few hot groups per array for latency),
12 MDS switches in 2 fabrics, 16 UCS domains under one UCS Central, 20
PowerFlex systems, 4 OpenShift clusters with 3,100 PVs each (PowerMax and
PowerFlex CSI, one in ten Trident NVMe and one in ten Trident NFS). Six hosts have their fabric-B HBA logged out on purpose.
18 ONTAP clusters behind fake Harvest exporters (plain HTTP `/metrics`, the ports after
the sources, not in the config): 24,000 LUNs in ~6,800 LUN volumes (most sized right, some too big,
some too small, some thick with fractional reserve, some covered by autosize), NAS volumes and SnapMirror
destinations with their SnapMirror relationships (one lagging on the first cluster) and `volume_snapshot_count`
(one volume with 320). The ESXi NetApp LUNs are among them (`lun_labels{serial_hex}`). A vmagent stand-in copies
the exporters into VictoriaMetrics every minute (`-harvest-push`, 0 turns it off).

The fakes follow the documented behaviour that matters for load and parsing:
Aria paged resources and the stats query; Unisphere enhanced performance
categories with `time_range` and `id in` filters (RDFA too); the classic replication API (RDF groups, replicated
storage groups with SRDF state and SnapVX counts: on the first array one group suspended, one with 248 snapshots); NX-API switching to XML above
1 MB, refusing more than 10 commands, and the `nxapi_auth` session cookie;
UCS Central XML; PowerFlex `querySelectedStatistics`; Kubernetes
`limit`/`continue` paging.

## Results (Dec 7 2026, cloud sandbox, 4 vCPU)

| Step | Result |
| --- | --- |
| Aria cycle (18k VMs, 8 metrics) | ~4.6 s, 19 batches, ~17 MB, ~290k samples |
| Unisphere cycle (5 servers) | ~3-4 s each, 26-32 calls |
| MDS (12 switches) | 1.8 MB answers came back as XML and parsed |
| Topology build (all sources) | ~8.5 s, ~100 MB file |
| Collector memory, steady | ~600 MB |
| API: search, lists, VM page | 1-40 ms |
| API: VM list sorted by latency or IOPS | ~0.4 s for the first page (one VictoriaMetrics query over 36k VMs), 3-5 ms per page after (sorted list cached 1 min) |
| API: LUN list sorted by storage group latency or IOPS (57k devices) | ~0.25 s first page, 3-5 ms per page after |
| API: impact of a fabric | ~320 ms; heatmap ~380 ms (VictoriaMetrics) |
| API: NetApp volume sizes (24k LUNs, 6.8k volumes) | ~0.44 s first answer (9 queries), under 1 ms per page after (cached 1 min) |
| Links | 9,920 of 9,920 PowerMax and PowerFlex OpenShift PVs (plus 1,240 Trident NVMe and 1,240 Trident NFS since PR 45), 200 of 200 PowerFlex datastores |

## Found and fixed by the simulation

- Topology rebuilt every 30 s while switch inventories arrived one by one, and
  API replicas downloaded ~100 MB each time. Now at most one build per
  `collector.topology_gap` (default 5 min) after the first.
- A first start (or a long outage) refilled a whole day of Aria data in one
  cycle and the collector ran out of memory at 11 GB. The gap checker now
  ignores the time before a source's first sample, and Aria refills in
  30-minute steps (see docs/gaps.md).
- OpenShift PVs on PowerMax devices that no ESXi host sees had no device link
  (0 of 9,300). Those devices now get a LUN row of kind `openshift`, so the PV
  shows its array, device and storage groups and the device page opens.
- API replicas left every old snapshot (~100 MB) on disk across restarts. A
  restarted replica now serves the newest one it has while the collector is
  unreachable and deletes the rest.
- Kubernetes list paging restarts once on 410 Gone (expired continue token).

## SAN Analytics in the simulator
3 MDS per fabric answer `show analytics query` (cli_show_ascii); the rest refuse it,
like a switch without analytics. Each host HBA has IT flows to its two zoned FE
ports. About 8% of hosts on a hot storage group get slow flows (array verdict) and
about 0.7% of flows lose time in the fabric (fabric verdict). ITL answers up to 64
LUNs per initiator. Unisphere answers the per-device Volume/metrics POST (60 min max).
