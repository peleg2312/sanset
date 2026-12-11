# Odd one out (peer outliers)

Home's "Odd one out" card, `GET /api/outliers`, MCP tool `peer_outliers`. Within a group of objects that
should behave alike, the one that does not. Code: `internal/analysis` (statistics, no I/O) and
`internal/api/outliers.go`.

## Peer groups

| Kind | Peers | Value | Stands out when |
| --- | --- | --- | --- |
| `host-storage` | hosts that use one storage group, PowerFlex pool or ONTAP aggregate | median write latency of the host's VMs on it (2 or more VMs with a number) | 3x the peers' median, over the slow mark (5 ms), robust z 3.5 |
| `fe-port` | front-end ports of one PowerMax array | % busy, 15 min | 2x the median, over the FE port warning (50%), z 3.5 |
| `sds` | SDSs of one PowerFlex pool (protection domain) | slowest disk's write latency | 3x the median, over 5 ms, z 3.5 |
| `hba-crc` | HBAs of one host | CRC errors on its switch port, 24 h | 10 or more while every other HBA has under 10 and 10x fewer |
| `hba-util` | HBAs of one host | its switch port utilisation | 20% or more and 3x every other HBA (path policy not round robin, dead paths) |
| `pc-member` | member ports of one MDS port-channel | the member's switch port utilisation | 2x the other members' median, over 20%, z 3.5; 2-3 members: 3x every other (docs/portchannel.md) |

Statistics: each member against its peers with itself left out; z = (value - median) / (1.4826 x MAD). When
most peers are equal (MAD 0) the mean absolute deviation stands in, with a floor per kind so a wobble among
identical peers is not an outlier. Groups of 2 or 3 (a host's HBAs) use the small-group rule instead.

A host that stands out on several storage groups is one row ("and N more groups").

## In the diagnosis

The VM page's "Why is it slow" adds a check to the VM and host step: "This host against other hosts on the same
storage". When it is bad:

- `host-wide` (many VMs on the host slow) says so in its detail: the array serves the other hosts normally.
- `host-peer-outlier` is a new cause, after `host-wide`: the host stands out from the other hosts on the VM's
  storage though too few of its VMs are slow to say "many" (a host with two VMs, or slow on one array only).

## Cost

No extra query for hosts: the estate-wide VM latency map (already cached for the VM list and Home) and the
path attributes (built once per snapshot, see docs/bubbleup.md). Four instant queries for FE ports, SDS disks,
switch CRC and utilisation. Cached one minute, warmed.

## Demo and sansim

The demo's `host-peer-outlier` case VM: its host keeps two VMs, both slow, while the 15 other hosts on its storage
group are fine (verdict `host-peer-outlier`). The fabric cases' (`fab-*`) and the `host-wide` case's hosts also
show on Home as host outliers. sansim plants one host whose VMs are all slow in Aria with a cool storage group
(`Estate.PeerOutlierHost`).

## Not covered

- Port-channel members on snapshots built before SANset read `show port-channel database` (docs/portchannel.md).
- ESXi build: not in the vCenter exports. HBA driver and firmware (kuparashit esx export): not peer groups here;
  the Setup check hba_mixed_cluster compares them per cluster, and BubbleUp counts them.

## Assumptions to check on site

- `sanset_powerflex_sds_disk_write_latency_ms` carries `system`, `pool`, `sds` labels (as the diagnosis reads it).
- MDS port series carry `instance` = switch name and `port` (as the diagnosis reads them).
