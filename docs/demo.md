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
- At start the worker moves every time in the prebuilt snapshot (built_at, changes, findings, config
  copies) to now (`demo.Rebase`), so a demo published days ago does not say "Data 57 h old" and its
  zoning and masking changes stay next to the made-up incidents.

What differs from a real install: no sign-in, no collectors (the Sources page
shows the fake metrics' view), and estate-wide answers are slower than the
server (Home about 2.5 s after the download at site scale, the daily report about 1 s).
The Advisories page has a sample pack (made-up advisories, signed by a key made up at start, with one model
draft waiting for review); any other pack is refused as unsigned. The Ransomware signals page has one planted
storage group (docs/ransomware.md).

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
WebAssembly driver in Node and checks the main endpoints and every page's reads.

VMs on other platforms: cluster `NA-SQL` (VMs `na-sql-NN`) has its datastores
and RDMs on NetApp, reached over FC through the ONTAP LIFs; cluster `PF-APP`
(VMs `pf-app-NNN`) has its datastores on PowerFlex, drawn as an IP lane (the
ESXi SDC) instead of HBAs and switch ports.

NVMe-oF (`internal/demo/nvme.go`, docs/nvme-paths.md): cluster `WEB-PROD` reaches four PowerMax devices
(`NVT_01`-`NVT_04`) over NVMe/TCP (vmhba64, two controllers each, one host's second one inaccessible); cluster
`NA-SQL` reaches two ONTAP namespaces (`NVF_01`, `NVF_02`, subsystem `ss_esx_nvme`) over NVMe/FC. Every fourth VM
of those clusters lives on them. See the NVMe paths page.

Reclaim cases (`internal/demo/reclaim.go`): two devices in no storage group, an orphan in SG_EXCH_02 (SRDF
suspended), an orphan with an OpenShift PV, an unmapped PowerFlex volume and its snapshot, a PowerFlex volume ESXi sees with no SDC mapping
(`vol_lost_mapping`), a PowerFlex volume bound in two OpenShift clusters (a restore PV), and two datastores
shared by two vCenters. None shows as safe.

ONTAP EMS events (`internal/demo/ems.go`, docs/ems.md): `wafl.vol.full` on the `na-ems-space` case's volume since
the incident (its VM's diagnosis names it), a `LUN.offline` of 4 minutes, a SnapMirror resync, an FC port down
yesterday and ARP learning; Harvest's `ems_events` in the fake metrics and in the change history.

ESXi multipathing (`internal/demo/multipath.go`, docs/multipath.md): every host's PowerMax and NetApp LUNs carry
records (Round Robin, the vendor SATP, 4 paths, queue depth 64) and every HBA its driver and firmware; six hosts
without slow VMs each break one multipath check, and the `host-psp-not-rr` case's host is on MRU.

What if (`internal/demo/whatif.go`): presets on the What if page: move SG_ORA_RAC to the emptiest array
(front-end overload on the target), place a new SQL workload, the VDI boot storm doubled (docs/whatif.md).

Syslog events (docs/events.md): the demo has no VictoriaLogs; `demo.Events` makes
eight days of sample lines about the estate's real hosts, switches and FIs. Two
diagnosis cases only the host's log explains: `app-host-queue-full` (QUEUE FULL
from its datastore device) and `app-path-dead-events` (a path to its device died
25 minutes ago). The first switch has a port-monitor trip; the Events page lists
new log patterns.

UCS fabric interconnects (`internal/demo/fi.go`, docs/ucs.md): every FI has eight 32G FC uplinks (1/25-1/32)
in SAN port-channel 10 (FI-A) or 20 (FI-B), every vHBA pinned to it, and the uplinks' pWWNs logged in on an
MDS F port-channel of the domain's site (`port-channel1NN` for `ucs-dcNN`, 8 member ports). The fake UCS
keeps port counters (as UCS Manager does), so the FI page shows both ends. Four FIs, each in a domain no other
case or slow VM uses, carry the FI diagnosis cases: `app-fi-uplink-down` (6 of 8 up, a fault on a downed
uplink), `app-fi-uplink-busy` (92 %), `app-fi-port-errors` (CRC on one uplink) and `app-fi-fault`.

Fabric shape (review 2026-12-11, O1): the site has no ISLs; its FIs run in NPV mode with SAN port-channels to
the MDS and smart zoning. The demo follows it as far as is safe:

- A UCS domain is up to 8 clusters and never spans sites. Its FI-A and FI-B land on one switch each of the
  site's fabrics (`fiSwitch`: the site's domains take its switches in turn), and every vHBA of the domain logs in
  on that switch. Every array has two front-end ports on each switch of its site's fabric (at maof, three
  switches, that is six per fabric: `FA-2D:6/7` and `FA-3D:6/7` added to `FA-1D`-`FA-4D`); a host is zoned to
  the two on its own switch. The ONTAP cluster is cabled
  to every switch of its site: its LIFs (`lif_fc_x1`/`x2`, the case LIFs `x3`-`x5`) log in on the switch of the
  `NA-SQL` hosts and a pair more (`lif_fc_x6` and up) on each other switch there; the ONTAP diagnosis cases pick
  hosts at that site (the own-LIF and busy-LIF cases on the `NA-SQL` switch), up to three per host since the site's
  pool of quiet VMs is small. So every zone has
  initiator and target on one switch (`TestNoISLFabric`), and Why-is-it-slow's `fab-between` speaks of the FI
  uplinks, not ISLs.
- One ISL pair is kept on purpose, for the busy-ISL noisy-neighbour case (`neighbours.go`, `ISLCase`):
  `mds-b-01` and `mds-b-02`, joined by `port-channel1` and `port-channel2` (4 members on module 16 each, peers in
  "show topology"). Three quiet hosts on `mds-b-01` are rezoned to their array's ports on `mds-b-02`;
  `port-channel2` runs at 93 %, one host grew 4x and the other two's VMs slowed. `port-channel1` is the uneven
  port-channel outlier (`PCUneven`, both ends). These are the only zones that cross a switch. The slow-drain host
  case no longer spreads onto an ISL (fabric A has none): the array ports are its victims.
- Not done yet: in NPV each vHBA's FLOGI/FDISC arrives on the FI's F port-channel, so the switch-side hop of a
  host is `port-channel1NN` (shared by the domain's hosts, "UCS FI uplink (N logins)" on the Fabric page, the
  FI and its port-channel on the SAN path). The demo still gives each vHBA its own MDS F port (`fcN/M`, the "host
  port"), because about a dozen cases plant their fault on that port (`fab-slow-drain-host`, `fab-credit-loss`,
  `fab-crc`, `fab-rxwait-host`, busy and erroring host ports in `hotspots`, the optics and wear cases, port
  normals, rollout path flaps). Moving the logins means moving those cases onto the FI port-channel members
  (shared by every host of the FI) and rewording their verdicts. The API already reads an F port-channel with
  many logins as an FI (`attached`: "UCS FI uplink (N logins)"; docs/ucs.md lanes), so the change is in the
  demo and its cases.
- NPV, done for one domain (`npv.go`, 2026-12-12): after every other case is planted, the maof UCS domain on
  SAN Analytics switches with the most quiet hosts and no case on its FIs (`e.npvDom`) is made NPV-correct: the
  vHBAs of its quiet hosts (no case VM, no slow VM, a clean host port and clean flows) log in (FDISC) on the FI's
  F port-channel (`port-channel1NN`) next to the FI's own uplink logins; their own MDS ports go away, their
  flows follow, analytics is on the port-channel. A host of that domain that a case or a slow group uses keeps
  its own port (demo shortcut, so no other case moves). Chosen after the cases, so every other case stays as it
  was. Planted there: a slow drainer behind FI-A's port-channel (`NPVCase`): the port-channel waits on credits at
  28 % busy (slow drain), and SAN Analytics shows one vHBA with ECT +38 ms, 24 I/Os open and 2.4 aborts/min at
  about 60 IOPS, while another host on the same link is the heaviest talker at normal ECT. Congestion,
  Congestion > Protection, the port's "Who drives the load" and the FI page name that host ("likely slow
  drainer: ..."). `TestDemoFIDrainAndSmartZones` (internal/api).
- maof has no ISLs now, as at Gilad's site: the busy-ISL pair is fn's fabric B (`mds-b-04`/`mds-b-05`) whenever
  the estate has fn hosts (the full demo); a small test estate without fn hosts keeps it on `mds-b-01`/`02`.
- Smart zoning and fcalias (`smartzones.go`): every switch reports smart zoning on per VSAN, every zone member
  carries its role (host HBAs init, array ports target) and an fcalias (`fca_<host>_hbaN`,
  `fca_<array>_<port>`), and each fabric's fcalias database comes with the zones. The NPV domain has a
  multi-host cluster zone (`zc_<domain>_cluster_a`), legal under smart zoning. Planted mistakes (`SmartCase`):
  on `mds-a-02` one zone with an array port without a role and one with a host HBA tagged target; dr fabric A
  with smart zoning off while its zones give roles (full demo); in maof fabric A's fcalias database an fcalias no
  zone uses whose pWWN logs in nowhere, and an empty one.

## A vCenter read directly, next to Aria

The demo configures one `vcenter` source, `vcsa-prod-03` (internal/demo/vcdirect.go), for the vCenter of the same
name; the other 13 vCenters stay on Aria. That is how a site that combines both looks. While it is configured,
Aria no longer reports vcsa-prod-03 (Sources: Aria covers 13 vCenters, vCenter 1), its VM and host series carry
the vcenter source as `instance`, they keep coming when Aria goes down, and the VM page's chart draws the last hour at 20 s
for its VMs only. Try `app-host-cpu` (the CPU ready case): CPU view of the chart,
"Worst 5 min" line, the last hour at 20 s.
