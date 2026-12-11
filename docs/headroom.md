# Performance headroom (`/capacity?view=headroom`, `GET /api/capacity/headroom`)

Space is half the capacity question; the other half is how much more work the front end can take. The
Performance headroom tab of Capacity shows, for every PowerMax front-end director and port, ONTAP node and
aggregate and PowerFlex pool: how busy it is at its busy hour, how much is left under a limit, the days until a
rising trend crosses that limit, and room for how many more average hosts. Code: internal/api/headroom.go.

## Rows

| Kind | Busy number | Read | Limit (Settings > Thresholds) |
|---|---|---|---|
| PowerMax FE director | % busy | `sanset_powermax_fe_director_percent_busy` (Unisphere FEDirector `PercentBusy`) | `dir_busy_warn` (60%) |
| PowerMax FE port | % busy | `sanset_powermax_fe_port_percent_busy` (FEPort `PercentBusy`) | `fe_busy_warn` (50%) |
| ONTAP node | % of ONTAP's optimal point | `headroom_cpu_current_utilization / headroom_cpu_optimal_point_utilization` (Harvest) | 85% (the NetApp pressure warning, docs/netapp-pressure.md) |
| ONTAP aggregate | % of the optimal point | `headroom_aggr_*` the same way | 85% |
| PowerFlex pool | write latency of its worst SDS disk, ms | `sanset_powerflex_sds_disk_write_latency_ms` | 5 ms (the PowerFlex pages' warning) |

- **Busy** is the busiest daily 95th percentile of the last 7 days: one bad hour a day counts, one bad minute does not.
- **Left** is the limit minus busy (negative: over now).
- **Limit in** (days): a Theil-Sen line through the daily p95 values over the window (30 or 90 days, default 90, as
  the space runway). It counts only when it rises, its Mann-Kendall z is at least 2 and the last third of the window
  sits above the first (the same robust fit as the optics forecast). Days = (limit - level now) / slope, where the
  level is the fitted value now or the busy number, whichever is higher. Over the limit now: 0. Under 7 days of
  history: "no trend yet".
- **More hosts**: an average host's share is the busy total of that kind on the array (all its directors, or ports,
  or nodes) divided by the hosts using the array (topology: ESXi hosts that see one of its LUNs); a new host spreads
  over every director evenly, so each gets share / count. N = left / that, rounded down. Not given for latency
  (PowerFlex: latency does not grow in step with hosts) nor aggregates (it depends on where the new LUNs go).
- State: over the limit now = bad; crosses it within 90 days = warning.
- **What runs out first**: per array, the row that allows the fewest more hosts and the row that reaches its limit
  soonest.

`find`-style parameters: `kind` (comma list of director, port, node, aggr, pool), `platform`, `array` (serial or its
last digits, cluster, system), `q` (every word in the name, array or kind), `state` (`bad`, `warn`, `risk` = either,
`ok`), `window` (30d, 90d), `sort` (`days` default, `busy`, `left`, `growth`, `hosts`, `name`, `array`, `kind`;
`-` reverses), `offset`, `limit`. `Kinds` counts matches per kind before the kind filter; `Text` is one line per array.

## Load

Five range reads per window (one per kind: daily p95 over 30 or 90 days, one point a day), only VictoriaMetrics;
no source is asked. Built once per window, kept 15 minutes and warmed; a page is filtered and sorted in memory. On
the site-scale demo the cold answer takes about 0.15 s, a page a few ms.

## MCP

`perf_headroom` (window, kind, platform, array, state, limit): the rows without the daily points, and the per-array lines.

## Demo

A few demo FE directors (about 1 in 9) have been getting busier for 90 days, 0.15 to 0.4 points a day (the
present is unchanged: internal/demo/fetrend.go), so the tab shows trends and dates.

## Assumptions

- The warning levels are the limits: headroom is for planning, so it is counted to where SANset starts to warn, not to
  where hosts already suffer. Change them under Settings > Thresholds; no new config key.
- Hosts per array come from the topology (hosts that see a LUN of the array), not from masking views, so a new host
  is assumed to be zoned to every director like the average one.
- PowerFlex reports no busy % per SDS or pool, so its headroom is latency headroom.
