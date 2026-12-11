# Testing: tiers and the full-scale estate

Two tiers, so a change gets fast feedback and the slow, full-scale run happens
once per batch instead of after every edit.

| Tier | When | Command | Takes (4 cores, warm Go cache) |
| --- | --- | --- | --- |
| fast | after every change | `scripts/check.sh fast` (`make check`) | seconds to ~1 min |
| full | once per batch (merge.sh runs it on `main` after each batch) | `scripts/check.sh full` (`make check-full`) | ~10-15 min |

Merging goes through the merge queue, `scripts/merge.sh`: docs/merging.md.

**fast** runs gofmt, `go build ./...`, `go vet` and `go test -short` on the Go
packages changed since `origin/main`, and the UI typecheck and tests when
`web/` changed.

**full** runs every CI step (`.github/workflows/ci.yml`: gofmt, vet,
`go test -race -short ./...`, the topology build at scale, static build, UI
build and tests, the no-internet check, the wasm demo smoke, helm lint when
helm is installed), then `go test ./...` without `-short` (the demo-estate
tests), then brings up the full-scale estate and runs
`scripts/fullscale-smoke.sh` against it. It ends with a summary to paste into
the PR comment. `FULLSCALE=0` leaves out the estate; `KEEP_UP=1` leaves it running. It runs
the estate on slot 9 (`FULLSCALE_SLOT`), so a merge-queue run never stops or
collides with an estate you started by hand on slot 0.

## Tests and the clock

No test may depend on when it runs (evening, midnight, the backup window,
the weekend, Israel's DST days). The demo estate's traffic follows the
local hour and weekday, and so do what-if, quiet windows, report days and
investigation windows, so `internal/api` pins the local clock in
`TestMain` (internal/testclock): every test there sees a working day at
14:00. Go reads the clock without libc, so faketime does not work; the pin
is a fixed time zone whose offset makes "now" that hour.

Sweep the hours with the same test binary:

    go test -c -o /tmp/api.test ./internal/api
    cd internal/api && for c in 00:05 01:00 06:30 20:30 23:55 "Sat 11:00"; do
      SANSET_TEST_CLOCK="$c" /tmp/api.test -test.run 'Demo|Estate|WhatIf|PlanGaps' | tail -1; done

`SANSET_TEST_CLOCK=off` uses the machine's zone. A weekday is reached only
within a day of today (UTC). Code with its own clock logic gets table tests
at fixed times in Asia/Jerusalem (e.g. internal/investigate
TestParseWindowClock: 23:30, 00:05, both DST change days). The UI tests run
with `TZ=Asia/Jerusalem`; the wasm demo smoke takes a fake clock with
`FAKE_NOW=2026-12-09T00:05:00+02:00 web/demo/smoke.sh` (web/demo/fakeclock.mjs
shifts `Date`, which the Go wasm clock reads).

## Speed check over every route

Every GET route the api registers, timed on the full-size demo estate (36,180 VMs):

    go test ./internal/api -run TestSpeedEveryRoute -v -timeout 30m     # about 40 s; skipped under -short
    SANSET_SPEED_ONLY='xlsx|port-load' go test ./internal/api -run TestSpeedEveryRoute -v   # only matching routes
    SANSET_SPEED_SMALL=1 go test ./internal/api -run TestSpeedEveryRoute -v               # 2,400 VMs, a few seconds

`internal/api/speed_test.go`:

- **Routes from the router, not a hand list.** It walks the api's `http.ServeMux` (its routing tree) and takes
  every `GET` pattern: 158 on Dec 11, 155 timed. `TestRouteMuxPatterns` (in `-short` too) checks the walk finds every
  route the source registers and that every fill names a real route. A new route with path parameters fails the
  check until it has a URL in `speedFills` (or a reason in `speedSkip`).
- **Real targets.** `pickTargets` asks the api for one real object of each kind: the slowest VM (vc/name), a host,
  a LUN with its array and storage group, a switch and one of its ports, an FI, a zone, a SAN Analytics flow, an
  incident, a check with findings, a workload fingerprint, a health score, a runbook, a change plan, an OpenShift PV,
  a brain file, an advisory document. In-process it first saves one simulated game day run and one investigation
  (memory only), so their pages have an id too. Query parameters follow the UI (`speedFills`; a list route without
  parameters is asked as the warm pass asks it, `warmPaths`).
- **Warm, then timed.** The api's own warm pass runs first (as after a topology swap). Each URL is asked once to
  warm, then twice; the faster counts (four more tries when over budget: other tests share the cores). The table
  is sorted by time, slowest first, with the **first** answer after the warm pass beside it: a slow first answer
  is logged (`slow first answer (not warmed by the api)`), and is a candidate for `warm.go`.
- **Budgets.** 300 ms for every page (`speedBudget`). Own budgets (`speedExceptions`): the estate workbook
  (`/api/export/estate.xlsx`) 4 s and one sheet as CSV 3 s (downloads), `/metrics` 1 s (Grafana's scrape).
  Skipped (`speedSkip`): `/` (the UI files), the two live streams (`/api/vms/{vc}/{name}/live`, `/api/brain/live`),
  and `/api/system/upgrade/parts/{id}` (an upload in progress only). Allowed other codes (`speedCodes`):
  upgrade check 404 while UI upgrades are off, a running simulated game's check 403, `/readyz` 503 while warming.
- **Same answers.** `TestSpeedFixesSameAnswers` (small demo estate) checks the speed fixes changed no answer:
  port load with the impact answer cached equals the cold one; the game day replay's looks in parallel equal them
  one by one; the performance profile kept per hour equals a fresh read.

The metrics are the demo's fake VictoriaMetrics over HTTP (encoded and decoded as in production), the collector
the demo's on-demand server. At full scale `scripts/fullscale-smoke.sh` runs the same check against the running
api (`SANSET_SPEED_URL=$SANSET_API`, after its own list of main pages; `SMOKE_ROUTES=0` leaves it out). Over HTTP
it only reads: game day runs and investigations are timed only when the estate has one.

Measured Dec 11 2026, 4 shared cores, full-size demo estate (warm answer; first answer after the warm pass):

| Route | Before | After |
| --- | --- | --- |
| `/api/fingerprints` | first 4.35 s (not warmed) | first 0 ms (warm pass) |
| `/api/rollouts` | first 14 ms here, 1.2 s on the demo with a week of history (not warmed) | warm pass |
| `/api/export/estate.xlsx` | 6.8 s every click | 1.9 s; 5.2 s the first in an hour |
| `/api/gameday/replay` | 1.25 s | 0.46 s first, 0 ms repeated |
| `/api/fabric/port-load` | 0.47 s | 0.47 s first, 12 ms repeated |
| every other page | < 250 ms | < 110 ms (slowest: LUN load, VM budget, VM array view) |

## Full-scale estate in about a minute

    scripts/fullscale.sh up            # make fullscale-up
    . ~/fullscale/slot0/env            # SANSET_API, SANSET_VM, SANSET_CONFIG, SANSET_TOPOLOGY, SANSET_LOGS
    scripts/fullscale-smoke.sh         # main pages answer, with timings
    scripts/fullscale.sh down          # make fullscale-down

The estate's VictoriaMetrics scrapes the collector's own /metrics every 15 s (no vmagent here),
so Settings > Sources shows real status. UCS servers log in behind their FI's uplink ports (NPV).

`up` builds sansim and sanset from this checkout and starts VictoriaMetrics,
sansim at full scale (36,180 VMs, docs/simulation.md), the collector and the
api. It returns when the api serves the complete topology (all 12 switches)
and Aria latency for the VMs is in VictoriaMetrics.

Before: every run waited for the estate to warm up. The first Aria cycle comes
at the next 5-minute boundary, the complete topology after
`collector.topology_gap` (5 min), and VictoriaMetrics had to be built first:
**about 6.5 minutes** (measured Dec 8 2026: 381 s).

Now: the first warm run saves a **snapshot** (VictoriaMetrics' data as JSON
lines, ~26 MB, and the collector's saved inventories and kuparashit downloads,
~5 MB). Later runs restore it: `sansim metrics-load` imports the metrics with
every timestamp moved forward by whole 5-minute steps (the newest Aria VM
sample is again at most 5 minutes old; samples that would land after now are
left out), and the collector starts with its inventories
already on disk, so it builds the full topology on its first tick with **this
checkout's** builder code. **About 70 seconds** (measured: 73 s; most of it is
the collector's first topology tick, ~30 s, and the build, ~20 s).

The snapshot belongs to the simulator: its key is a hash of `internal/sim`,
`cmd/sansim/main.go` and `brain.go` (tests excluded) and the sansim flags (`--day`, extra flags). A
change there makes a new snapshot on the next run (one slow run, then fast
again). Snapshots and a built VictoriaMetrics binary live in
`/mnt/project-files/dev-cache/fullscale` when that shared folder exists (every
thread and every restarted machine reuses them), else in
`~/.cache/sanset-fullscale`; `SANSET_FS_CACHE` overrides.

What is old in a restored estate: the metrics were written by the collector of
the commit that saved the snapshot, and the collector's saved inventories too
(it polls every source again within 5 minutes and overwrites them). If your
change alters what the collector stores (a new metric, new inventory fields)
and the test needs it at once, run `scripts/fullscale.sh up --fresh` (slow,
and it saves a new snapshot).

Options: `--day bad` (the bad day, own snapshot), `--slot N` (a second estate
side by side: every port moves, api 18100+N, collector 18080+N,
VictoriaMetrics 8428+N, sources 19000+200N), `-- <sansim flags>` (for example
`-- -fault array-broken`, own snapshot). Logs: `~/fullscale/slotN/logs`.

Longer history (baselines, 28-day normals) still needs `sansim backfill`
(docs/simulation.md, about 6 minutes); run it on a restored estate.
