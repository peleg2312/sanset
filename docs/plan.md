# SANset plan, summary of decisions

## Why not DII
DII is SaaS only; its Acquisition Unit needs outbound HTTPS to NetApp. SANset is the offline equivalent for this estate.

## Data sources
- vCenter topology: from kuparashit JSON exports (no direct vCenter access). vCenter events are not collected.
- VMware metrics: Aria / VCF Operations Suite API (5-minute averages of 15 x 20 s vCenter samples; also pull the 20 s peak metrics).
- PowerMax: Unisphere REST (enhanced API, 10.1+). Register arrays for real-time stats so Maximum values are real.
- ONTAP: Harvest REST/RestPerf (ZAPI turns itself off after 30 days unused from 9.14).
- PowerFlex: gateway REST + Dell CSM Observability for CSI volumes.
- MDS: own NX-API exporter (Harvest's Cisco collector covers Nexus, not MDS). Optional later: push telemetry.
- OpenShift: Kubernetes API watch, Trident and CSM metrics.
- UCS Central: XML API, read-only.

## Runtime, 3 nodes (k3s)
| Node | Runs |
|---|---|
| each | k3s server, `sanset api` (topology.db local) |
| 2 of 3 | VictoriaMetrics single-node, vmagent (dual write, disk queue) |
| 2 of 3 | `sanset collector` (one active via Lease) |
| any | Harvest pollers (1 replica each) |

Total about 12 vCPU, 36 GB RAM, 600 GB SSD.

## Gap-free pipeline
collectors (last-value re-emit, source timestamps) → vmagent (disk queue, dual write) → 2 x VictoriaMetrics
→ vmauth → user's Grafana and the SANset API. Refill from Aria and Unisphere history after outages; gap checker every 5 min.

## Polling schedule
| What | How often |
|---|---|
| VMs, hosts, datastores | on every kuparashit snapshot |
| Storage groups, masking, LUN maps, igroups | hourly, or Refresh now |
| Zones, logins, name server | hourly |
| Capacity | hourly |
| Versions, licences, firmware | daily |
| Latency, IOPS, MB/s, port errors | 5 minutes |
| Single devices, path detail | on demand |

## Why Go
The work is I/O-bound (waiting on Aria, Unisphere, ONTAP); Rust would not shorten pulls. Go matches Harvest,
VictoriaMetrics and k3s, builds one static binary, and is easy for the team to maintain. Rust is fine if the team prefers it;
the design does not change.
