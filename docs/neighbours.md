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

An array or PowerFlex pool is also listed when it has a member that grew and a member slowed down, even
if nothing is busy. Directors and ports come from the topology: each storage group's devices, the ESXi hosts
that see them, and the array ports those hosts' HBAs are zoned to. Groups used only by OpenShift nodes (or not
zoned) count on their array only.

## Rules

Thresholds are the ones in Settings > Thresholds.

- **Grew (greedy):** IOPS over the last 15 minutes at least `iops_jump` (1.8) times its 7-day median, and
  1,000 IOPS above it.
- **Slowed (victim):** write latency over `slow_ms` (5 ms) and `slow_ratio` (2) times its normal, the 4-week
  baseline the collector stores (`sanset_baseline_write_latency_ms`; a 7-day median until the first run), and
  not grown itself.
- When nobody grew, the card shows the three biggest users now and says the load is the sum of its users:
  there is no single neighbour to blame.

Directors on one array that tell the same story (same groups grew, same groups slowed) are shown as one card.
An array whose story a director or port already tells is left out unless its pool itself is slow. A port is
left out when its director is listed. At most 40 cards, most victims first.

## Cost

About 13 VictoriaMetrics queries (7-day medians over ~1,300 storage groups and the PowerFlex volumes), cached
one minute and refreshed in the background. The group-to-port map is computed once per topology snapshot
(about 1.7 s at full scale) and cached.

## Not covered yet

- NetApp aggregates (Harvest): volumes on a busy aggregate. The VM page's diagnosis already names a busy
  aggregate.
- MDS ISLs and array-facing switch ports: item 5 (congestion victims and culprits).
- Read latency and throughput (MB/s) neighbours: the rules use write latency and IOPS.
