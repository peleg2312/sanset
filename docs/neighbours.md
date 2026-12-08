# Noisy neighbours

`/neighbours` (API `GET /api/neighbours`, MCP tool `noisy_neighbours`) lists shared resources under stress
in the last 15 minutes, who grew into them and who is slowed down: SANset's take on DII's "Shared Resources
Under Stress".

## Resources

| Resource | Who shares it | Under stress when |
| --- | --- | --- |
| PowerMax FE director | storage groups whose hosts are zoned to one of its ports | % busy at the Settings warning level (60) |
| PowerMax FE port | as above, per port | % busy at the warning level (50) |
| PowerMax array (SRP) | every storage group on the array | pool response time 2x its 7-day normal and over 3 ms |
| PowerFlex storage pool | its volumes | a rebuild is running |
| NetApp aggregate (cluster + name) | its volumes (Harvest `volume_labels`) | headroom used at 85% of the optimal point; 100% is bad |
| ISL or port-channel (switch + port) | hosts on its switch zoned to a target on another switch of the fabric | utilisation at the port warning level (70%), or TxWait at its warning level |

An array or PowerFlex pool is also listed when it has a member that grew and a member slowed down, even
if nothing is busy. Directors and ports come from the topology: each storage group's devices, the ESXi hosts
that see them, and the array ports those hosts' HBAs are zoned to. Groups used only by OpenShift nodes (or not
zoned) count on their array only.

Names repeat, so keys never use a bare name: an aggregate is cluster + name, a volume cluster + SVM + name,
a storage group array + name, an ISL switch + port.

ISLs: SANset reads no FSPF routes, so it cannot tell which ISL a host uses. Every ISL of the host's switch
counts for it, and the card says so. A filter at the top picks one resource type (`?type=pmax-pool`, `fe`,
`pflex`, `aggr`, `isl`).

## Rules

Thresholds are the ones in Settings > Thresholds.

- **Grew (greedy):** IOPS over the last 15 minutes at least `iops_jump` (1.8) times its 7-day median, and
  1,000 IOPS above it.
- **Slowed (victim):** write latency over `slow_ms` (5 ms) and `slow_ratio` (2) times its normal, the 4-week
  baseline the collector stores (`sanset_baseline_write_latency_ms`; a 7-day median until the first run), and
  not grown itself.
- NetApp volumes: ops are the sum of their LUNs' `lun_total_ops`; latency is `lun_avg_write_latency`.
- ISL hosts: grew is the host's switch port utilisation, `iops_jump` times its 7-day median and 20 points above
  it. Slowed is the mean write latency of its VMs against their mean stored normal.
- When nobody grew, the card shows the three biggest users now and says the load is the sum of its users:
  there is no single neighbour to blame.

Directors on one array that tell the same story (same groups grew, same groups slowed) are shown as one card.
An array whose story a director or port already tells is left out unless its pool itself is slow. A port is
left out when its director is listed. At most 40 cards, most victims first.

## Cost

About 23 VictoriaMetrics queries (7-day medians over ~1,300 storage groups and the PowerFlex volumes), cached
one minute and refreshed in the background. The group-to-port map is computed once per topology snapshot
(about 1.7 s at full scale) and cached; so is the host-behind-ISL list. VM latency (every VM) is read only
when an ISL is busy.

## Not covered yet

- Array-facing switch ports: see the congestion page.
- Which ISL a host really uses (FSPF routes are not read).
- Read latency and throughput (MB/s) neighbours: the rules use write latency and IOPS.
