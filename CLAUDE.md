# SANset

SANset is an offline, read-only replacement for NetApp DII (Data Infrastructure Insights) for a dark site.
It maps every VM to its full SAN path (VM → ESXi → HBA → FI → MDS port → array port → storage group → device),
shows where latency comes from, and answers "can I remove this LUN", "what breaks if I reboot this", capacity and reclaim.

UI mockup (source of truth for screens and design): https://claude.ai/code/artifact/4d1315cd-0b2f-479b-bb43-320f1f8d24fb
Full plan: docs/plan.md. Source-by-source pull design: docs/sources.md.

## Hard constraints
- Air-gapped. No outbound calls of any kind at build or run time. All images from the internal registry.
  Fonts, JS libraries and icons are bundled locally (no Google Fonts, no CDNs).
- Read-only everywhere. Collectors use read-only or monitor accounts. SANset never changes a source system.
- Disable phone-home: Harvest `autosupport_disabled: true`; Trident `--silence-autosupport`.
- Grafana already exists and is NOT part of this repo. SANset exposes a Prometheus-compatible endpoint for it.
- Light on the sources: one active poller per source, fixed call budgets, only the fields we use (docs/sources.md).

## Scale (design for this, test at this)
36,180 VMs, 2,540 ESXi hosts, 14 vCenters, 83,330 LUNs and devices,
5 Unisphere servers (24 PowerMax arrays, ~57k devices), 18 ONTAP clusters (~24k LUNs),
20 PowerFlex systems, 12 MDS switches in 2 fabrics (~6,260 ports), 4 OpenShift clusters (~12,400 PVCs).
About 1M active metric series. Topology about 1.6M objects.

## Architecture
- 3 VMs running k3s (embedded etcd). Each node about 4 vCPU, 12 GB RAM, 200 GB SSD.
  DRS anti-affinity; datastores on at least 2 arrays, not the busiest ones.
- `sanset` is ONE Go binary with modes:
  - `sanset collector`: polls sources. 2 replicas, Kubernetes Lease leader election, exactly one active per source.
  - `sanset api`: HTTP API + embedded UI (go:embed). 3 replicas. Reads a local SQLite topology snapshot.
  - `sanset probe`: runs one read-only cycle per source and prints duration, objects, bytes, calls.
- Topology: SQLite file (`topology.db`) built by the active collector after each inventory sync (hourly or on change).
  API replicas download it with a checksum and swap it in atomically. FTS5 for search. Precomputed path table.
  No database server.
- Metrics: VictoriaMetrics single-node x2. vmagent x2 with dual remote write and on-disk queue. vmauth in front for reads.
- NetApp: Harvest (unchanged binary), Rest hourly, RestPerf 5 min, templates trimmed, jitter on.
- Alerting: user's existing Grafana alerting.
- Deploy: one Helm chart + one air-gap tarball (images + chart). `helm upgrade` rolls node by node.

## No-gap rules (must hold in code)
1. Every collector re-emits last known values every 5 minutes (inventory and capacity included).
2. Samples carry the SOURCE timestamp (Aria sample time, Unisphere interval end), never collection time.
3. Each pull asks "from last successful end to now"; missed windows are refilled where the source keeps history
   (Aria, Unisphere). ONTAP, MDS and PowerFlex counters are cumulative, so the next delta covers the gap.
4. Each cycle checks expected vs received object counts and re-fetches the missing ones.
5. A gap checker every 5 minutes compares expected vs stored samples per source and triggers refill or alerts.

## Load rules (must hold in code)
- Per-source budget: max sessions, max calls/second, cycle deadline = 60% of interval. Never overlap a cycle with itself.
- Stagger sources inside the 5-minute window (Aria +30 s, Unisphere +60 s after interval close, MDS spread 25 s apart).
- On-demand requests from the UI go through the same per-source queue; identical requests are coalesced
  (singleflight) and cached 30 s.
- Backoff with jitter and a circuit breaker per source.
- Object ID lists are cached hourly; 5-minute cycles fetch numbers for known IDs only.
- Request compression and keep-alive; stream-decode JSON.
- A 429/503 slows the whole source (pause, then half rate, halving again per busy answer). Live UI reads: 30/min per source.
  Caps, vendor limits and measured calls/min: docs/source-load.md (measure with `sansim -meter`).

## Every source job exports
`sanset_pull_duration_seconds`, `sanset_pull_objects`, `sanset_pull_bytes`, `sanset_pull_calls`,
`sanset_pull_lag_seconds`, `sanset_pull_progress_ratio`, `sanset_source_last_success_timestamp`, labeled by source and instance.

## Stack and conventions
- Go (latest stable at build time), standard library first. `log/slog` for logs. `net/http` (chi only if needed).
- SQLite via `modernc.org/sqlite` (pure Go, no CGO, keeps the binary static).
- Metrics via `github.com/VictoriaMetrics/metrics` or `prometheus/client_golang`.
- Config: one YAML file plus Kubernetes Secrets for credentials. Hot-reload sources without restart.
- UI: React + TypeScript + Vite, TanStack Query, TanStack Table + Virtual, uPlot for time series,
  custom SVG for the SAN path. Design tokens from the mockup (sand #f8f3ec, ink #1e1b2e, critical #cf3f1c,
  warning #8a5a00, fabric A #4b3a9c, fabric B #e8902a; Sora headings, Inter body, both self-hosted).
- Server-side paging, filtering and sorting. API targets: search < 100 ms, 50-row page < 150 ms, VM page < 300 ms.
- Tests: table-driven unit tests per source parser with recorded fixtures (sanitized), no live calls in CI.

## Repo layout
```
cmd/sanset/                 main: collector | api | probe
internal/sources/aria/      internal/sources/unisphere/   internal/sources/mds/
internal/sources/powerflex/ internal/sources/kuparashit/  internal/sources/ucs/  internal/sources/ocp/
internal/sched/             budgets, staggering, leader election, singleflight, backoff
internal/topology/          SQLite builder, path table, snapshot distribution
internal/metrics/           remote write, last-value re-emit, gap checker
internal/api/               HTTP handlers, caching
web/                        React UI
deploy/helm/sanset/         chart
deploy/bundle/              air-gap tarball build
docs/
```

## Merging (every thread)
- Merge only with `MERGE_WHO="<thread>" scripts/merge.sh <PR>...` (docs/merging.md): a lock so one thread
  merges at a time, main merged into the branch, quick checks on that exact commit, squash-merge pinned to it,
  then the full tier once per batch on main (culprit reverted automatically if it fails).
- Merge your own PRs on these local checks without asking Gilad. Never use or wait for GitHub Actions.
- Small PRs, one area each (docs/dev-areas.md), merged as soon as quick checks pass. Several branches = several PRs in one
  `merge.sh` call, not one big PR. In shared files only add lines.

## Working in parallel and testing (read before starting)
- Split parallel agents by area, one area each: docs/dev-areas.md (area map, shared files, how to split a batch).
  New endpoints go in the area's `internal/api/routes_<area>.go`, new UI types in `web/src/data/<area>.ts`.
- Test tiers (docs/testing.md): `scripts/check.sh fast` after every change; `scripts/check.sh full`
  (CI steps + slow Go tests + full-scale smoke) once per batch: merge.sh runs it on main after each batch.
- Full-scale estate in ~1 min: `scripts/fullscale.sh up` (restores a saved sansim snapshot), then
  `. ~/fullscale/slot0/env`; `--slot N` for a second one, `--fresh` when the collector's stored data changed.

## Build order
1. Repo skeleton, config, `sanset probe` for Aria and Unisphere. Run probe on real sources; record timings in docs/probe-results.md.
2. Collectors: kuparashit, Aria, Unisphere. Topology builder with the VM-to-device path.
3. API + UI: search, VM page, device page, LUN list, Hosts and VMs list.
4. MDS, UCS Central, PowerFlex, OpenShift. Fabric, flows and maintenance impact pages.
5. Heatmap, capacity, reclaim, refill jobs, gap checker, Helm chart and air-gap bundle, hardening.

## Open questions (ask before assuming)
- Do the kuparashit esx exports include HBA WWNs and per-path state? (Needed for path mapping without vCenter.)
- Per-path I/O is not in Aria. Which source, if any?
- Exact versions: Aria/VCF Operations, Unisphere (10.1+ needed for the enhanced API), PowerFlex gateway, MDS NX-OS.
- ~~Sign-in~~ answered: AD username, direct LDAP bind, one allowed group set in config (docs/signin.md).
- S3 target for backups (ONTAP S3 bucket?).
