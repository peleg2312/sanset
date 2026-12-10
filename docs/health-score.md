# Health scores

`/health` (API `GET /api/health/scores`, MCP tool `health_scores`) gives every PowerMax array, PowerFlex
system, NetApp cluster, MDS switch and ESXi host a score from 0 to 100, in the style of Dell CloudIQ.
The host and switch pages show the same score as a small badge that links to the drill-down.

## Scoring

Each object starts at 100. Every open issue deducts by severity, and the score never goes below 0:

| Severity | Points |
| --- | --- |
| critical | 30 |
| warning | 10 |
| info | 2 |

Issues are grouped in five categories: Performance, Capacity, Configuration, Data protection, Components.
Each category also has its own score (100 minus its deductions). The colour is the band of the **worst
category**: good 95-100, fair 71-94, poor 0-70. One critical issue shows red even though the total is 70;
four warnings in four categories give 60 but stay amber. `scoreObject` in `internal/api/healthscore.go` holds
these rules.

An issue is one rule on one object. Repeats of a rule (three slow storage groups on one array) are one
issue with a count. A rule picks its severity from how bad the worst case is.

## Rules

Nothing here calls a source. Each rule reads an answer another page already builds, through that page's
cache (same key, same loader), so a warm page costs the score nothing.

| Object | Rule | Category | Severity | From |
| --- | --- | --- | --- | --- |
| PowerMax, PowerFlex, NetApp | slow storage (the slow rule Home uses: ≥ slow_ms and, when the normal is known, ≥ slow_ratio x 4-week median) | Performance | crit if 3+ objects or one at 2x slow_ratio, else warn | Insights (all objects, not the 15 shown) |
| PowerMax, PowerFlex | FE director, FE port, SRP or pool under stress | Performance (rebuild: Components) | crit at the "bad" level, warn at "warning" | Noisy neighbours |
| NetApp | nodes or aggregates past their optimal point (headroom); nodes with consistency point trouble (back-to-back, deferred back-to-back, NVLog-full CPs, time in CPs) | Performance | crit when one is bad (past the optimal point with latency up; CP check bad), else warn | NetApp headroom (docs/netapp-pressure.md) |
| PowerMax, PowerFlex, NetApp | pool filling up | Capacity | crit: full within 30 days or 95% used; warn: within 90 days or 85% used | Capacity (90-day trend) |
| PowerMax, NetApp | SRDF, SnapMirror, snapshot problems | Data protection | the worst item's | Replication |
| Switch | congestion culprits, spreading ISLs, victims | Performance | culprit crit at TxWait ≥ txwait_bad or util ≥ port_bad, else warn; spreading warn; victim info | Congestion |
| Switch | optics bad, weak, dropping | Components | crit, warn, info | Optics |
| Switch | switch health checks failing or warning | Components (CPU, memory, credit loss: Performance; locks, FCNS: Configuration) | fail crit, warn warn | Switch health |
| Switch | ports down with something cabled; ports with CRC errors | Components | warn | Fabric page |
| Host | SAN health check findings that name the host, or a VM on it (single fabric, single HBA, not logged in, path-blind VM, ...) | Configuration | the check's own | Health checks (accepted findings do not count) |
| Host | its HBA link is a congestion culprit, has a weak optic, or is down | Performance / Components | as for the switch; link down warn | Congestion, Optics, Fabric |
| Host | slow VMs with nothing slow on the array (the estate's "host side" cause) | Performance | crit at 5+ VMs, else warn | Estate |

| PowerMax, PowerFlex, NetApp | storage setup checks: two owners on one volume; PowerFlex volume ESXi uses mapped to no SDC | Data protection (two owners, so Home lists it); Configuration | the check's own | Health checks |

Fabric-wide findings (zones) and findings about array ports are not scored on an object.

## Uncertain

A score is marked uncertain (a `?` and a dashed badge) when its data is stale or was not read: the
Unisphere source of a PowerMax array, the PowerFlex source of a system, the switch's own MDS source,
any Aria or vCenter export source for hosts (freshness, docs/freshness.md), or an input whose load failed.
Uncertain never lowers the score; it says the score may be too good.

## API

- `GET /api/health/scores?kind=&color=&q=&offset=&limit=` lists objects worst first (score, then colour),
  with tiles per kind (`Kinds`: totals per band, uncertain, lowest score).
- `GET /api/health/scores/{kind}/{name}` is one object with every deduction (category, severity, points,
  title, detail, and a link to the page that shows it). Kinds: `powermax`, `powerflex`, `netapp`, `switch`,
  `host` (name `vcenter/host`).
- `GET /api/problems` is the critical deductions in capacity, protection and components, plus failed
  switch checks, grouped by rule (`buildProblems`). Home lists them and the header counts them, so Home
  and Health agree on criticals. A pool at 95% or more is critical whatever its growth.

The scores are cached per topology snapshot for a minute and served stale while one load refreshes them
(cache[T]); accepting a health check finding in Settings drops them. With warm inputs a rebuild is a few
milliseconds; cold, it takes as long as the slowest input page (they load side by side).

## Check on site

- The rules lean on the other pages' readings; their site checks (docs/congestion.md, docs/optics.md,
  docs/switch-health.md, docs/replication.md) apply here too.
- NetApp clusters come from the topology's ONTAP inventory (Harvest's volume and LUN labels), so every
  cluster Harvest reports scores, even with no capacity or latency data. A cluster Harvest does not report is not listed.
