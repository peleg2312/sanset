# Headline counts: one definition each

Before, Home said "82 problems need you" with three rows showing, Incidents 30 open, Setup checks 170
findings, Health 84 poor and the Fabric badge 16, and Home said "Slower than normal: nothing else" next to
"1,027 slower than normal". Each number was summed in its own page, some in the browser, some mixed units
(the Fabric badge added HBAs and VMs).

Now every headline count comes from one Go function, `buildCounts` in `internal/api/counts.go`, served at
`GET /api/counts` (MCP tool `headline_counts`). Each count carries:

- `N` and `Label`: the number and words that say exactly what is counted ("32 issues need you (82 problems in them)");
- `What`: the definition below;
- `Link` and `API` + `Field`: the page that lists the same rows and the API behind it. The number equals that
  API's `Field` with the same filters (test: `TestCountsMatchTheirLists`, and on every absent-source estate in
  `TestAbsentSources`);
- `Known` and `Unread`: false when its data was not read. The UI then shows "not read" with why, never 0.

`buildCounts` reads the answers the pages read (estate, summary, sources, problems, expiries, incidents,
checks, health scores, insights) through the unguarded mux with the request's site, so it shares their caches.
The header pill, Home's verdict and "Needs you now", the menu badges, the Fabric page title and Home's storage
tile show these; nothing in the UI sums its own.

| Key | Definition | Shown on | Link (rows it counts) | API, field |
| --- | --- | --- | --- | --- |
| `open_problems` | Rows of Needs you now: each root cause on storage or the fabric (not snoozed, not in maintenance), one row for every host-side cause, one for the smaller slow spots the estate did not send, one per HBA not logged in / one fabric / HBA in no zone kind, per late, failing or half-working source, per certificate or contract ending within 30 days, per critical health problem, per open incident no root cause stands for. Three or more rows of one kind of root cause fold into one line: Label says "N issues need you (M problems in them)" | header pill, Home verdict, Needs you now | `/#problems` | `/api/open-problems`, `Total` |
| `vms_slow` | VMs whose write latency is at least the slow line and the slow ratio times their own normal (Aria). `AtLeast` when only the worst were checked | menu badge Hosts and VMs | `/vms?slow=1` | `/api/estate/slow`, `SlowTotal` |
| `fabric_setup` | Open findings (not ignored, snoozed or in maintenance) of four setup checks: HBAs not logged in, HBAs in no zone, zones with a member that logs in nowhere, hosts on one fabric. One unit: findings | menu badge Fabric, Fabric page title | `/checks?ids=hba_not_logged_in,hba_not_zoned,zone_member_offline,host_one_fabric` | same with `/api/checks`, `Open` |
| `sources_attention` | Sources late, failing or half working (partial cycle). Paused sources are not counted | menu badge Sources | `/sources?status=attention` | `/api/sources?status=attention`, number of `Sources` |
| `incidents_open` | Incidents not closed yet (one closes 10 minutes after its last signal ends) | Incidents title | `/incidents?state=open` | `/api/incidents?state=open`, `Total` |
| `checks_open` | Findings of every check that ran, not ignored, snoozed or in maintenance (acknowledged ones count) | Setup checks title | `/checks` | `/api/checks`, `Open` |
| `health_poor` | Arrays, switches and ESXi hosts whose score is 70 or less | Health scores title | `/health?color=poor` | `/api/health/scores?color=poor`, `Total` |
| `off_normal` | Storage groups and volumes (not single LUNs) with write latency above their own normal now; parts: inside and outside the open problems | Home storage tile, "Also slower than normal" | none (Home lists the ones outside) | `/api/insights`, `OffNormalTotal` |
| `storage_slow` | Root causes on storage (front end, write cache, SRDF, slow groups, PowerFlex pools, NetApp aggregates) | Home storage tile | `/#problems` | none |

The morning brief's "63 root causes open now" counts root causes (not Home's rows) and now says so.

## Why the numbers still differ

They count different things, and the labels say which: an incident groups signals that started together; a
setup finding is one object breaking one rule; a poor score is one object; an open problem is one row of
Needs you now. 82 problems, 30 incidents and 170 findings can all be right at once.

## Not read is not zero (I3)

The same rule on the pages (docs/freshness.md, docs/unread-arrays.md):

- Fabric map: an ISL port (E mode, or a port-channel with no logins) on a switch whose `show topology` was
  never read is listed with "far end not read". The title says "24 ISLs, far end not read", not "every ISL
  fine"; with no ISL port at all (Gilad's site: port-channels are F uplinks to UCS FIs) it says "no ISL ports".
  The Switch inventory's "ISL ports" counts fc member ports in E mode (16 in the demo = the one ISL pair's 4 port-channels of 4).
- Switch inventory: hardware faults and licences ending show "–, not read yet" until a switch's hardware is
  read, and "N of M switches read" when some are.
- Top ports: ranks by bytes, or by utilization when a release sends no byte rates; `PortsRead` says how many
  ports had any number. 0 is "Port counters not read from any switch yet", for every ranking. The demo now
  writes `sanset_mds_port_rx/tx_bytes_per_second` like the collector, so Top ports is filled as Flows is.
- Counts with no source of their kind (no Aria: slow VMs; no switch: fabric setup; no array: slower than
  normal, slow storage) are `Known: false` and show no badge. `TestAbsentSources` checks this for every
  absent-kind estate.

## Assumptions

- None needing a site fact. The four fabric setup checks are a fixed list (`fabricSetupChecks`).

## Same number on every page (UX audit WP8)

- Open problems: `Count.How` says how the nouns relate ("87 problems are the rows of Needs you now, folded
  into 38 issues; 63 root causes ...; 44 open incidents group problems that started together"). Home shows it
  under Needs you now.
- Optics: one count, bad + weak + dropping, on Home, the Fabric hub, the Report ("Optics to look at") and the
  Optics header; the Optics header also names the "getting worse" and "errors growing" sections.
- Report capacity buckets are cumulative: "full within 30 days" is part of "full within 90 days".
- Arrays: the list's "Slow now ... of N" and the array page count the same units (`arrayUnits`: storage groups,
  volumes, PowerFlex volumes without snapshots); a PowerFlex system's hosts are its SDCs on both.
- No copy at all: each group or volume once; OpenShift PVs ride on their row.
- Devices: "In no zone" leaves out FI uplinks (never zoned, `NotZonedFI`), as the banner does.
- VMs: a path-problem tile lists only its own kind (`tile=fabric|blind`), so the list total is the tile.
- Switch health: the credit-loss check adds the port counters' 24-hour losses (the /congestion number).
- Capacity headroom: one row per pool (`mergeMaxBy`), not one per SDS.
`TestDemoWP8Consistency` and the WP8 unit tests in internal/api/wp8_counts_test.go hold these.
