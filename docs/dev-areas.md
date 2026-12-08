# Work areas (for parallel agents)

Many agents work on SANset at once. Most redo work comes from two PRs editing
the same file, so split parallel work by **area**: one agent per area at a time,
and inside an area touch only that area's files. This map says what belongs where.

## Areas

| Area | Go | UI | Docs |
| --- | --- | --- | --- |
| **inventory**: search, VMs, hosts, LUNs, paths | `internal/topology` (build, query, read, devicemap), `internal/api/routes_inventory.go`, `vmlist.go`, `lunlist.go`, `vmkey.go` | `pages/VmList`, `VmPage`, `HostPage`, `LunList`, `LunPage`, `components/SanPath`, `data/inventory.ts` | `kuparashit.md`, `sources.md` |
| **perf**: latency, diagnosis, estate, flows, heatmap, insights, neighbours | `internal/api/routes_perf.go`, `estate.go`, `diagnose*.go`, `rootcause.go`, `slowvms.go`, `flows.go`, `heatmap.go`, `insights.go`, `neighbours*.go`, `device.go` | `pages/Home`, `FlowsPage`, `HeatmapPage`, `NeighboursPage`, `components/Diagnosis`, `Causes`, `LatencyChart`, `data/perf.ts` | `diagnosis.md`, `flows.md`, `heatmap.md`, `neighbours.md` |
| **fabric**: switches, congestion, optics, replication, impact | `internal/api/routes_fabric.go`, `fabric.go`, `congestion.go`, `optics.go`, `replication.go`, `switchhealth.go`, `impact.go`, `internal/topology/fabric.go`, `impact*.go` | `pages/FabricPage`, `CongestionPage`, `OpticsPage`, `ReplicationPage`, `SwitchHealthPage`, `ImpactPage`, `data/fabric.ts` | `mds.md`, `fabric-pages.md`, `congestion.md`, `optics.md`, `replication.md`, `switch-health.md` |
| **capacity**: capacity, reclaim, NetApp sizing, idle | `internal/api/routes_capacity.go`, `capacity.go`, `breakdown.go`, `reclaim.go`, `ontapsize.go`, `idle.go`, `internal/topology/reclaim.go`, `idle.go` | `pages/CapacityPage`, `CapacityBreakdown`, `ReclaimPage`, `NetAppSizing`, `IdleStorage`, `data/capacity.ts` | `capacity.md`, `inactive.md` |
| **ops**: checks, changes, change plan, health scores, report, brief | `internal/api/routes_ops.go`, `checks.go`, `changes.go`, `plan.go`, `healthscore.go`, `problems.go`, `report.go`, `brief.go`, `internal/topology/checks.go`, `changes*.go`, `plan.go` | `pages/ChecksPage`, `ChangePage`, `HistoryPage`, `HealthPage`, `ReportPage`, `components/MorningBrief`, `data/changes.ts`, `health.ts`, `report.ts` | `checks.md`, `changes.md`, `health-score.md`, `report.md`, `brief.md` |
| **arrays**: one page per array | `internal/api/routes_arrays.go`, `arrays.go`, `internal/topology/arrays.go` | `pages/ArrayPage`, `components/ArrayLink`, `data/arrays.ts` | `arrays.md` |
| **openshift** | `internal/sources/ocp`, `internal/api/ocp.go`, `internal/topology/ocp.go` | `pages/OcpPage` | `openshift.md` |
| **collectors**: one per source | `internal/sources/<source>`, `internal/collector`, `internal/sched`, `internal/metrics` | `pages/SourcesPage`, `data/sources.ts` | `sources.md`, `source-load.md`, `gaps.md`, `freshness.md`, per-source docs |
| **ai**: Ask SANset, MCP, brain | `internal/api/ai*.go`, `brain*.go`, `tools.go`, `mcp.go`, `internal/ai`, `internal/brain` | `pages/AskPage`, `SettingsBrain`, `data/ai.ts` | `ai.md`, `brain.md` |
| **platform**: settings, sign-in, upgrades, deploy | `internal/api/settings*.go`, `upgrade*.go`, `internal/auth`, `internal/upgrade`, `internal/rollout`, `deploy/` | `pages/SettingsPage`, `SettingsMetrics`, `SettingsUpgrade`, `components/Auth` | `deploy.md`, `upgrades.md`, `signin.md`, `settings.md` |
| **sim and demo** | `internal/sim`, `cmd/sansim`, `internal/demo`, `cmd/sanset-demo`, `cmd/sanset-wasm` | `web/demo/` | `simulation.md`, `demo.md` |

Each area has its own route function (`s.<area>Routes(mux)` in
`internal/api/routes_<area>.go`, or `ocpRoutes`, `aiRoutes`, `planRoutes`,
`capRoutes`, `upgradeRoutes` next to their handlers) and its own UI types file
(`web/src/data/<area>.ts`; pages still import from `../api`, which re-exports
every part). A new endpoint goes in its area's route function, a new type in its
area's data file, a page's styles in its page group's CSS file (`pages/*.css`).

## Shared files: keep edits small

These are touched by almost every feature. Two agents editing them at once is
the usual clash. Add lines; don't reorder, reformat or move what is there.

- `internal/api/server.go` (`Handler`): add one `s.<area>Routes(mux)` line for a new area, nothing else.
- `internal/config/config.go`: a new block of settings goes in its own file (`internal/config/<area>.go`), with one field in the parent struct.
- A new config key needs a row in `docs/config.md` (key, default, what): `go test ./internal/config/` fails without it.
- `cmd/sanset/main.go`, `deploy/helm/sanset/values.yaml`, `deploy/config.example.yaml`.
- `web/src/main.tsx` (routes), `web/src/prefetch.ts` and `components/pages.ts` (menu): one line per new page.
- `web/src/styles.css`: shared look only. Page styles go in the page's CSS file.
- `internal/demo/metrics.go`, `internal/sim/servers.go`: the fakes for every source.
- `docs/simulation.md`, `CLAUDE.md`, `docs/roadmap.md`.

## How to split a batch across agents

1. Give each agent one area from the table. Two tasks in the same area go to
   one agent, one after the other.
2. A task that needs a shared file adds only its lines there. When two tasks
   both need the same shared file, merge the first before starting the second.
3. Each agent branches from the latest `main` right before it starts, runs
   `scripts/check.sh fast` while working, and merges its PR as soon as it is
   done with `scripts/merge.sh` (docs/merging.md), so later branches start from it.
4. A conflict merge.sh cannot resolve: `git merge origin/main` on the branch,
   fix, `scripts/check.sh fast`, push, run merge.sh again.
5. Generated files are never committed (`web/*.tsbuildinfo`, `web/dist`).
