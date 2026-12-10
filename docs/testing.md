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
