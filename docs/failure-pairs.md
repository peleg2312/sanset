# Two failures (N-2 sweep)

Maintenance impact (`/impact`) answers one change window at a time. **Two
failures** (`/failure-pairs`, menu: Plan a change > Two failures) tries every
pair of failure units at once and lists the pairs that would leave VMs (and
OpenShift PVs) with no path to their storage. It also says, per ESXi
cluster, which hosts are already one failure from an outage.

Nothing is read from a switch or array for this: it uses the paths in the
topology snapshot, the same ones Impact reads.

## Failure units

The units are what Impact already takes down (`internal/topology/impact.go`):

| Unit | Cuts |
| --- | --- |
| fabric (`site/A`) | every lane whose HBA or array port logs in on it |
| switch | lanes whose HBA, FI uplinks or array port are on it |
| port | an MDS port shared by HBAs of several hosts (the F port-channel to a UCS FI, NPV). A port of one HBA is that HBA |
| fi (`domain/A`) | the FI's vHBAs |
| director (`array/FA-1D`) | every PowerMax front-end port of the director |
| arrayport | one PowerMax port (`array/FA-1D:4`) or one ONTAP FC LIF (by WWPN) |
| node (`cluster/node`) | the ONTAP node's LIFs (where they are now) |
| hba | one ESXi HBA, only together with one infra unit |
| pfpd | two SDSs of one PowerFlex protection domain (see below) |

An FI whose uplinks all land on one MDS port-channel cuts the same vHBAs as
that port-channel: rows name the FI, with the port-channel in its label. An
FI whose uplinks all land on one switch also hangs on that switch.

## How it is worked out

A device on a host is reached over **lanes**: HBA x zoned array ports, after
masking (port groups), LIFs that are down and ports logged in nowhere are
taken out, exactly as Impact does (`laneTargets`). A lane is cut when a
host-side unit fails (HBA, FI, FI port-channel, switch, fabric) or when every
one of its array ports fails (port, director or node, switch, fabric).
Written per array port `t` of lane `L`, the device is lost by a failure set
`X` when `X` hits `H(L) ∪ S(t)` for every lane and port: a hitting-set
family. Its hitting sets of size 1 are today's single points; of size 2 the
dangerous pairs.

- Every hitting set holds a unit of the family's smallest set, so pairs are
  found from that set: for each unit `a` in it, `b` must be in every set `a`
  misses. Pairs are never tried blindly.
- Hosts with the same lanes share one family; results are memoised per family
  and per VM (most VMs of a host share one), then summed per pair and site.
- A VM is counted on a pair only when it needs **both** failures: a VM that
  one of the two cuts alone is a single point (cluster table).
- "One HBA + X" rows fold every host's HBAs into "any one HBA of the host":
  one row per X instead of one per host. Two HBAs of one host are no pair.
- Both fabrics of one site down together is left out: it cuts every
  dual-fabric host by design.
- A coarser pair that cuts exactly the same VMs and hosts as a finer one
  ("fabric A + mds-b-01" after "mds-a-01 + mds-b-01") is dropped: the finer
  one names the real weak spot.

One sweep per snapshot, cached and warmed after each swap. Demo estate at
the site's size (36,180 VMs, 2,540 hosts, 80,944 VM-device pairs, 2,545
distinct lane layouts): **0.9 s** for the whole sweep (`SANSET_PAIRS_SCALE=full
go test ./internal/api -run TestDemoFailurePairs -v`), then every page comes
from the cache.

## PowerFlex

PowerFlex keeps two copies of each block on two SDSs (two fault sets when
fault sets are used) of one protection domain, spread over all of them, so
any two SDSs of a domain in different fault sets down together make blocks
of every 2-copy volume in it unavailable. That is one row per domain
("any SDS of system/PD + another SDS"), judged by Impact with two such SDSs
down: VMs on its volumes, and PVs. Pools that survive two failures
(erasure coding) give no row. PowerFlex lanes go over IP, so FC failures never
reach them.

## OpenShift PVs

A PV counts on an FC pair when its LUN is a device of a VM that the pair
cuts (RDM or datastore). PVs on bare-metal OpenShift nodes are not in the FC
pairs: SANset does not read those nodes' HBAs. PowerFlex PVs are in the
PowerFlex rows.

## Per ESXi cluster

| Column | Meaning |
| --- | --- |
| One failure away | hosts (VMs on hover) with a single point now: a logged-out HBA, an HBA in no zone, a device masked to one director, a LIF on one node |
| Single points | the commonest of those units (up to 3), one per line, each with the cluster's VMs it alone cuts off (`SingleVMs`) |
| Two failures away | hosts with no single point that some pair cuts |
| Worst pair | the pair (not HBA, not both fabrics) that cuts most VMs of the cluster |

Hosts with no single point and no pair (three or more independent paths)
are in neither count.

## API and MCP

`GET /api/impact/pairs` (fabric area, `internal/api/impact_pairs.go`):

| Parameter | Default | What |
| --- | --- | --- |
| `site` | picker | that site's VMs only (pairs summed across sites without it) |
| `kind` | all | pairs holding one of these kinds, comma separated |
| `nohba` | | `1` leaves out "one HBA + X" rows |
| `q` | | pairs whose units name this |
| `sort` | `-vms` | `-vms`, `-pvs`, `-hosts` |
| `offset`, `limit` | 0, 50 (max 500) | the pair page (`Rows`, `Total`) |
| `coffset`, `climit` | 0, 20 (max 500) | the cluster page (`Clusters`, `ClustersTotal`) |

MCP tool `failure_pairs` (`kind`, `query`, `no_hba`, `limit`, `offset`).

The page hides the one-HBA pairs by default ("maof fabric A + any one HBA of the host" is true of every
host and crowded out the switch and FI pairs): it asks with `nohba=1` unless **With one-HBA pairs** is on
(`?hba=1`) or the **One HBA** part is picked. The API default is unchanged (all pairs).

## Assumptions and limits

- No ISLs at the site: every MDS port-channel is an uplink to a UCS FI. Lanes
  are placed where the HBA and array port log in; transit through other
  switches is not counted.
- An FI with uplinks to two separate MDS ports (no port-channel) is not split
  into per-uplink units: losing both would be a pair this does not list.
- Lanes SANset cannot judge (array ports logged in on no switch read while a
  configured switch is unread) leave their device out (`NotJudged`).
- Whole arrays and hosts are not units: a device on one array or a VM on one
  host is a single point by design.
