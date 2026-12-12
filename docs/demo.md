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
A host sees at most 800 LUNs (`esxDemoLUNs` in `estate.go`), under the ESXi near-maximum line (85% of 1,024
LUNs): once a database cluster's hosts reach it, its next VMs get no RDMs (they were 2,600 LUNs a host, so every
database host showed `esx_config_max_over`).

What if (`internal/demo/whatif.go`): presets on the What if page: move SG_ORA_RAC to the emptiest array
(front-end overload on the target), place a new SQL workload, the VDI boot storm doubled (docs/whatif.md).

Syslog events (docs/events.md): the demo has no VictoriaLogs; `demo.Events` makes
eight days of sample lines about the estate's real hosts, switches and FIs. Two
diagnosis cases only the host's log explains: `host-queue-full` (QUEUE FULL
from its datastore device) and `path-dead-events` (a path to its device died
25 minutes ago). The first switch has a port-monitor trip; the Events page lists
new log patterns.

UCS fabric interconnects (`internal/demo/fi.go`, docs/ucs.md): every FI has eight 32G FC uplinks (1/25-1/32)
in SAN port-channel 10 (FI-A) or 20 (FI-B), every vHBA pinned to it, and the uplinks' pWWNs logged in on an
MDS F port-channel of the domain's site (`port-channel1NN` for `ucs-dcNN`, 8 member ports). The fake UCS
keeps port counters (as UCS Manager does), so the FI page shows both ends. Four FIs, each in a domain no other
case or slow VM uses, carry the FI diagnosis cases: `fi-uplink-down` (6 of 8 up, a fault on a downed
uplink), `fi-uplink-busy` (92 %), `fi-port-errors` (CRC on one uplink), `fi-fault` and `fi-pc-imbalance`.

Fabric shape (review 2026-12-11, O1): the site has no ISLs; its FIs run in NPV mode with SAN port-channels to
the MDS and smart zoning. The demo follows it as far as is safe:

- A UCS domain is up to 4 clusters (64 blades) and never spans sites. Its FI-A and FI-B land on one switch each of the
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
- NPV logins (game days review 2026-12-11, package E): a vHBA has no MDS port of its own. Its FDISC comes in on
  its FI's F port-channel (`port-channel1NN` for `ucs-dcNN`, made with the domain before its hosts log in,
  `fiDomain`), as internal/sim/servers.go does, so the switch-side hop of a host is that port-channel, shared by
  every host of the domain ("UCS FI uplink (N logins)"; `TestNPVLoginsOnPortChannel`). The faults that sat on a
  host's own port moved onto the port-channel's members, and the port-channel's own counters follow them
  (`onMembers`, `pcAggregate`: errors, credit loss and flaps summed, wait and busy shares averaged):
  `fab-slow-drain-host` (TxWait on every member), `fab-credit-loss` (one member), `fab-rxwait-host` (every
  member), `combo-iolimit-drain` (TxWait on every member). Each takes a UCS domain no other case uses (the
  picker keeps a few for them, `fiResv`: a third of the free domains, at most 5, at least 2 in the browser
  demo's 420-host estate, and every other case crowds into the domains and arrays that already hold one).
  The extra domains of a small estate (beyond the third) skip the domains with a general VM on a PowerMax array
  whose VMs use 4 storage groups or more: the game day `pm-full-cache` needs a quiet VM there (its root offers the
  3 other groups), and an FI fault puts its whole domain on a troubled path, where no simulated game runs.
  `fi-port-errors#mds` is picked before `fab-credit-loss`, so the small estate keeps its second weak optic. Three cases cannot stay host-side in NPV and moved: a CRC error on a member is an FI uplink's
  error, so the old `fab-crc` host case is now `fi-port-errors` read at the MDS end (key
  `fi-port-errors#mds`); a host link near line rate is the FI's uplinks near line rate (`fi-uplink-busy`). The
  demo keeps `fab-crc` and `fab-overload` on the array side: the switch port facing a NetApp LIF pair of the
  case's own (`lif_fc_a21`/`b21`, `a22`/`b22`). The rollout's path flaps (a bad ESXi build) cannot show on an MDS
  port either (an F port-channel does not go down with one host): they show in ESXi's active path count
  (`changes(sanset_esx_paths_active)`, read by the Rollouts page next to the MDS port flaps). The busy-ISL
  case's three hosts come from three domains (in the 420-host estate, which has two on that switch, the two
  slowed hosts share one, never the greedy one's), and the greedy one's growth is on its FI's members. The FI
  uplinks' UCS counters read the same load as their MDS members (`portUtil`), so the FI step and the port page
  agree.
- Permanent background faults (`permanent.go`): the flapping link, the weak optic (CRC 1,284/h), the fibre
  going, the optic falling, the five optics forecast ports and the two port-normal links all sit on the
  members of one UCS domain's FIs that no case uses (array ports no case host is zoned to in a small estate).
  The slow vmhba3 is on a host in a domain an FI fault already spoils (`SlowHBAHost`). `Estate.Unfit()` lists
  the VMs a game should not use (vc/vm -> why): the case VMs, every VM of a faulted domain, the VMs sharing a
  host or storage group with a case, on an array whose pool, write pending or back end a case slows, on a host
  with fewer active paths, and the slow ones.
- Load that adds up (`vmload.go`): a PowerMax device carries its VMs' I/O (a VM's IOPS split over its
  datastore and RDMs) on top of its share of the rest of the group's, so a device never shows fewer IOPS than
  the VMs on it and its group and SRP add them up (`TestDeviceIOPSCoversVMs`, `TestPmaxDevicesAddUpToGroup`).
  An HBA's Aria IOPS and KB/s are its host's VMs' over its HBAs, and a SAN Analytics flow carries its HBA's
  over the HBA's flows (`TestFlowIOPSMatchHBA`); the noisy-neighbour case's flow is a busy VM on that host.
- Neutral names (`TestNoCauseNames`): a case VM keeps its own name; the case volumes are `vol_esx_31` and up,
  the PowerFlex case pools `SP_02` and up, the batch volumes `vol_etl_01`-`03` with `vol_crm_01` and
  `vol_cms_01` beside them. `Estate.Scenarios` (with `Key`, the case's own code, and `Combo`) and
  `Estate.ScenarioVM(key)` are the private map.
- Port-channels (WP2, F128): a port-channel's Rx and Tx are the sum of its members' series and its busy % that
  sum over the members that are up times 32G (`pcMembersOf`, `TestPCSumOfMembers`); a downed FI uplink drops
  the MDS channel's speed (6 × 32G = 192G). A busy case's members (port-channel2, the ISL case) all hold its
  mark, so the sum stays over it at any hour.
- Slow drainer behind an FI (`npv.go`, `NPVCase`, 2026-12-12): on top of the NPV logins above. Picked last,
  after every case, the permanent faults and the slow HBA: the first maof UCS domain with FI-A on a SAN Analytics
  switch, no case or slow VM, no fault on its FIs or port-channels (`caseDoms`), not the fault host's or the
  slow-HBA host's and not a game-day home (`gameHomeDoms`), with at least 3 hosts' flows on FI-A's port-channel
  (`e.npvDom`). Every member of that port-channel waits on credits (TxWait 14 %) at its normal load (slow drain,
  not a full link), and SAN Analytics shows the lightest host's vHBA there with ECT +38 ms, 24 I/Os open and
  aborts while it moves little data; the heaviest host on the same link keeps a normal ECT. The port-channel
  fault puts the domain's VMs in `Unfit` like any FI fault, so no game runs there. Congestion, Congestion >
  Protection, the port's "Who drives the load" and the FI page name that host ("likely slow drainer: ...").
  `TestDemoFIDrainAndSmartZones` (internal/api).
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

## Dell gaps (2026-12-12)

Planted by internal/demo/dellgaps.go (sansim: internal/sim/dellgaps.go answers the same calls):

- Alerts: the first PowerMax array has a critical alert "Director FA-2D offline" (array page, Home
  problems, Events, health *components*); the second a fatal failed drive; the third warnings.
- The first PowerMax array has a port group `PG_BACKUP_<dir>` with both ports on one director, an
  initiator group and masking view for it, and a storage group with SRDF groups in Synchronous and
  Asynchronous mode (Health checks: `pmax_pg_one_director`, `pmax_sg_mixed_srdf`).
- A Diamond storage group over its line: array page, Storage groups tab, "Service levels now"; 30-day
  compliance under 95%, also in the monthly report.
- DRR, effective used and snapshot space per SRP (Capacity tab, Capacity page).
- PowerFlex: the first system has a disk with `MediumError`; the second (`pflex-dc2`, the one whose MDM
  cluster is `ClusteredDegraded`, as is every fourth system's) has `sds-03` in maintenance (Storage servers tab,
  health, impact). Not on the first: its one protection domain must stay able to lose one SDS (plan checks).
