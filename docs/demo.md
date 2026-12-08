# Clickable browser demo

A static build of SANset that runs entirely in the browser, for trying the UI
without a site, a cluster or any install. It is a developer tool: the Helm chart
and the air-gap bundle never contain it.

    make demo-web            # or: web/demo/build.sh [VMS HOSTS]
    # serve web/dist-demo from any static web server, or publish it as a page

What runs where:

- The UI is the real one (`VITE_DEMO=1`), served from any sub-path. `src/demo.ts`
  starts a Web Worker and routes every `fetch("/api/...")` to it.
- The worker runs the real `sanset api` handlers compiled to WebAssembly
  (`cmd/sanset-wasm`) over the demo estate of `internal/demo` (the same
  generator as `sanset-demo`, including its fake metrics).
- SQLite is SQLite's own WebAssembly build (`@sqlite.org/sqlite-wasm`, fetched
  at build time, not a dependency of the UI). `internal/sqlitejs` is a
  `database/sql` driver named `sqlite` over it, used only when `GOOS=js`; the
  real binary keeps `modernc.org/sqlite`.
- `topology.db` is built ahead of time by `sanset-demo` at the same scale
  (default: the site, 36,180 VMs) because building it in the browser takes
  about a minute at that size. `demo.Build` is deterministic, so the estate the
  worker generates for the metrics matches the prebuilt file.
- The API and the snapshot travel gzipped inside the custom section of a
  `.wasm` file (`web/demo/wrap.mjs`), because some static hosts refuse `.gz`.
  About 18 MB to download in all.

What differs from a real install: no sign-in, no collectors (the Sources page
shows the fake metrics' view), and estate-wide answers are slower than the
server (Home about 2.5 s after the download at site scale, the daily report about 1 s).

Keeping it quick on one thread (the worker runs Go and SQLite on the page's
single worker thread, and Go on WebAssembly never preempts a goroutine):

- `internal/sqlitejs` reads 256 rows per crossing into JavaScript (`steps` in
  `sqlshim.js`), not one call per cell.
- Long loops call `jsyield.Maybe`, which hands the thread back to JavaScript
  every 40 ms, so a quick answer is not stuck behind an estate-wide one.
- Answers go back to the page through a callback the moment they are ready.
- The fake metrics answer in process (`metrics.VMClient.Direct`), with no JSON
  round trip, and a query about named VMs only makes those VMs' series.
- Cached answers stay fresh 10 minutes instead of 1 (`api.SetCacheTimes`), so
  the page's refresh every minute does not recompute them.
- The page draws at once (loading card in a corner, `/api/me` answered in the
  page); calls made while the API loads wait in the worker.
- A seconds clock ticked by one goroutine stands in for `time.Now` (a call into
  JavaScript) in the made-up metrics; the Go collector runs at GOGC 400.

Both the demo and the shipped UI keep the last estate-wide answers (Home, menu
badges, report) in localStorage for 12 hours (`web/src/persist.ts`): a reload
draws them at once and refreshes them in the background. Cleared on sign-out
and on a new build.

CI runs `web/demo/smoke.sh`: it builds a 6,000-VM topology through the
WebAssembly driver in Node and checks the main endpoints.

VMs on other platforms: cluster `NA-SQL` (VMs `na-sql-NN`) has its datastores
and RDMs on NetApp, reached over FC through the ONTAP LIFs; cluster `PF-APP`
(VMs `pf-app-NNN`) has its datastores on PowerFlex, drawn as an IP lane (the
ESXi SDC) instead of HBAs and switch ports.

Reclaim cases (`internal/demo/reclaim.go`): two devices in no storage group, an orphan in SG_EXCH_02 (SRDF
suspended), an orphan with an OpenShift PV, an unmapped PowerFlex volume and its snapshot, a PowerFlex volume ESXi sees with no SDC mapping
(`vol_lost_mapping`), a PowerFlex volume bound in two OpenShift clusters (a restore PV), and two datastores
shared by two vCenters. None shows as safe.

Syslog events (docs/events.md): the demo has no VictoriaLogs; `demo.Events` makes
eight days of sample lines about the estate's real hosts, switches and FIs. Two
diagnosis cases only the host's log explains: `app-host-queue-full` (QUEUE FULL
from its datastore device) and `app-path-dead-events` (a path to its device died
25 minutes ago). The first switch has a port-monitor trip; the Events page lists
new log patterns.
