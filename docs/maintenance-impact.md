# Maintenance impact: the surviving side

Maintenance impact (`/impact`, `GET /api/impact`) follows every VM's paths and takes a part away
(`internal/topology/impact.go`). Counting paths says whether each VM keeps one. It does not say whether
what is left can carry the load: rebooting FI-B of a domain whose FI-A uplinks already run at 45% puts
FI-B's whole load on FI-A. So for an **FI, a switch port, a switch or a fabric** the answer also has a
`Survivor` block, and the page says **Safe** only when every survivor stays under its limit.

## What is the survivor

`internal/topology/survivor.go` (`SurvivorGroups`) lists one group per moved load: the MDS ports that go
down and the MDS ports that take over.

| Taken down | Goes down | Carries the load |
| --- | --- | --- |
| FI `dom/B` | the MDS ports its uplinks land on | the other FI of the domain (`dom/A`): the ports its uplinks land on |
| switch, fabric (`maof/A` or `A`) | for each FI whose uplinks land there: those ports | the other FI of that domain (other fabric) |
| a port where an FI lands (its F port-channel, or one uplink port) | the FI's landing ports on it | all of them: the other FI; some: the FI's own uplinks left |
| a member of a port-channel no FI uses (ISL) | that member | the channel's other members |

Where an FI lands: the members of the MDS port-channel its SAN port-channel lands on (the counters are per
member), else that port-channel, else each uplink's own MDS port (`FIDetail`). Port speed and state come
from the switch inventory; a member without a speed takes the FI uplink speed (UCS).

Rack-server HBAs and array ports are not survivors here: their other-fabric link is per host or per array
port, and those links are rarely the limit. Host and array impacts have no block.

## Load

`internal/api/impact_survivor.go` reads stored MDS series only; nothing is asked of a switch or UCS:

- now: `avg_over_time(sanset_mds_port_{rx,tx}_bytes_per_second[15m])` and `sanset_mds_port_up`;
- the last 7 days at a 1-hour step: `avg_over_time(...[1h])`, so the busiest hour is the busiest hourly average.

Per group: capacity = the surviving ports that are up (32G = 3,200 MB/s). Busy % = the busier direction of
(survivor + moved load) / capacity, now and at each hour; the worst hour is `PeakPct` (`PeakAt`). The moved
load is the busier direction of the ports that go down, now (`MovedMBps`).

| State | When |
| --- | --- |
| `bad` | with the moved load, at or over `port_bad` (Settings, 90%) now or at the busiest hour; or no surviving port is up |
| `warn` | at or over `port_warn` (70%) |
| `ok` | under it |
| `nodata` | no load stored for these ports, or their speed is not known (the path verdict stands) |

`Over` counts the `bad` groups and `Headline` names the worst ("ucs-dc19 FI-A uplinks (port-channel119 on
mds-a-04) would be 106% busy now"). The page then reads **Check first: …** (amber) instead of Safe, and the
**Surviving side load** table lists each group: what goes down, what carries it, moved MB/s, busy now, with
the moved load now, and at the busiest hour of the last 7 days. The 12 worst rows are sent (`Total` has all).
Ask SANset's impact answer adds the same line.

## Picker

The start page groups the switches by site and fabric, named as Two failures and History name them
("maof fabric A"), in `/api/sites` order; **Whole fabric** asks for that site's fabric (`maof/A`). Without
sites it stays "Fabric A" (`A`, every site). The fabric box suggests every `site/A`.

## NetApp node

The NetApp node page (`/o/netapp-node`) has the action **Maintenance impact: take over this node**
(`/impact?kind=node&value=cluster/node`): the node's FC LIFs go down and its LUNs move to the HA partner.

## Already degraded (host and VM pages)

A host already one failure from losing storage (no working HBA, working HBAs on one fabric only, or an HBA
down while both fabrics work: the Hosts tab's Path problems) shows one **Already degraded** line on its host
page and on each of its VMs' pages (`Degraded` on `GET /api/hosts/{vc}/{name}`, `HostDegraded` on
`GET /api/vms/{vc}/{name}`, `internal/topology/degraded.go`), naming the HBAs that are down and linking their
MDS port or UCS FI. The VM page adds its LUNs left on one live path. An HBA whose login is not known (switch
unread, NPV logins through an FI) is never called down. The impact and change plan lists use the same rule
(`degradedHosts`). Demo: esx-r07-15, "Already on one fabric (A): fabric B HBA ... not logged in".

## Demo

`ucs-dc19` FI-B runs on 6 of 8 uplinks at 82%. `/impact?kind=fi&value=ucs-dc19/B` keeps every VM on a path
(1,824 on fewer) but FI-A would be about 106% busy now and 120%+ at the busiest hour: Check first. Fabric
`maof/A` stays under the limit (survivors 70-82%, amber in the table); fabric `A` (every site) does not.
