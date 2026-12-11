# Roadmap

Kept by the product owner. Ranked: what hurts a storage admin most comes first.
A finished item moves to "Done" with its PR. Source of findings: the full-scale audit of 2026-12-08
(sansim, 36k VMs, 28 days of history) and docs/ux-review.md.

## Now (in flight)

| # | Item | Why |
|---|---|---|
| 1 | Site day: run `sanset probe` on every source, fill docs/probe-results.md | Every field name below "Assumptions" in each doc is a guess until then |
| 2 | Probe capture mode: save one sanitized raw answer per call (`probe -capture dir`) | Lets us turn site answers into test fixtures without live access |
| 3 | Probe checks for kuparashit and Harvest metric/label names | Two sources the probe does not cover today |

## Next

| # | Item | Why |
|---|---|---|

## Research shortlist 2026-12-08 (C1-C20): built

Report: [research/2026-12-08-shortlist.md](research/2026-12-08-shortlist.md). Gilad asked to build everything good and
needed. All built except C12 (apps: no vSphere app tags, no Aria Applications, naming unknown, so not built; prototype on
branch `claude/apps-research`, docs/apps-discovery.md there; revisit only if an on-site run shows 60%+ reliable coverage).
Every feature works without a model and lists its site assumptions in its doc.

## Later

- MDS OBFL history, FPIN and port-monitor trips (need probe output first, docs/congestion.md).
- Transit lanes in impact: read `show fspf internal route` or `show topology` per switch (probe first).
- ESXi DAVG/KAVG in the slow-VM diagnosis.
- PowerFlex 5.x Gen2 (/dtapi metrics). Refused today (docs/versions.md).
- Intersight-managed UCS domains: invisible today, would need the Intersight PVA API.
- k3s certificate-expiry alert: no metric reaches VictoriaMetrics yet.
- helm rollback re-applies the old Settings ConfigMap (workaround in docs/upgrade.md).

## Done

### Research ideas 2026-12-10

- Metric storage (user ask): per VictoriaMetrics copy disk used and free, floor, retention, samples/s, bytes per sample, GB/day (7-day trend), days left and steady state at retention on Settings > System; Home problem and Grafana SansetMetricsDisk* rules; `/api/system/metrics-storage`, MCP `metrics_storage`; measured at full scale: 16.5k samples/s, 1.6 M series (docs/metrics-storage.md).

- Weekly and monthly report (M8): `/report?period=week|month`, the last 7 or 30 days against the period before: capacity growth and runway by owner, VM-hours and storage group hours over the slow floor (worst groups and arrays), incidents opened and closed with top causes, check findings new and problems fixed, source availability (15-minute samples), changes by kind; printable, Markdown and CSV, cached per hour, MCP `daily_report` `period` (docs/report.md "Week and month").

- Ticket hand-off (M9): "Copy as ticket" on incidents, setup checks (whole check or one finding), the VM page and investigations: title and plain-text body from `api.ticket` templates with {placeholders} (Settings > Tickets) and JSON `sanset.ticket/v1`, copy or download; `GET /api/ticket`, MCP `make_ticket`; no call to any ticket system (docs/tickets.md).

- Shared saved views (M4): a list page with its filters, sort and columns from the URL, saved by name for the whole team; Team views in the filter bar of every list page (save, open, delete by owner or admin), `GET/POST/DELETE /api/views`, kept like saved plans (ConfigMap `<release>-views`, a file, or tab memory in the demo with three samples), 500 at most; personal My lists unchanged (docs/views.md).

- API reference (M6): OpenAPI 3.1 at `/api/openapi.json` generated from the registered routes and a one-line-per-route table (`routes_doc.go`, a test fails for a route without one), answer shapes from Go types by reflection or captured from the demo estate; System > API reference (`/api-docs`) lists every route with search; auth and script/Grafana examples in docs/api.md.

- Site assumptions checked on the Sources page (I6): one registry of expected fields per source kind (the probe's list plus VAST, ONTAP REST and Harvest metrics and labels), checked by the collector about hourly on the answers it reads anyway (found, missing, always empty, other spelling), exported as `sanset_source_field_found`; Sources page line and Site assumptions section with the pages each missing field empties, `/api/sources/fields`, MCP `source_fields`, a Problem when a main page needs it, sansim `-fault drop-field` (docs/field-checks.md).

- Team state in its own store (I5): triage marks, snoozes and maintenance windows move from the 900 KB Settings overlay (3,000 marks) into 8 sharded ConfigMaps `<release>-team-<n>` made by the api (not Helm, so rollback cannot overwrite them; RBAC add-only) or files; resourceVersion concurrency across replicas, compaction (`api.team_store.keep_days`, `idle_days`, gone findings), a one-time idempotent move from the overlay that then clears it, usage on Settings > System and `GET /api/triage/store`; 20k marks take ~400 KB (docs/triage.md).
- Ports off their normal (N5): every MDS switch port (rx/tx, utilization, CRC, timeout discards, link resets, TxWait, RxWait), PowerMax FE port (MB/s, busy) and NetApp FC LIF and port against its own hour-of-week normal (median and robust spread of the same hour over 4 weeks; one range read per number, per week across DST); rows say "4.2x its usual Tuesday 10:00 traffic" and who is on the port (FLOGI). Fabric > Traffic > Ports off normal, `/api/fabric/port-normals`, MCP `port_anomalies`, off-normal incident signals (docs/port-normals.md).

- Zoned vs masked (N4): per host, array and fabric, the ports the masking gives (PowerMax masking views; NetApp FC igroups + LUN maps, LIFs on the reporting nodes only) against the ports the zones reach (fcalias and smart zones resolved); checks `masked_not_zoned` (crit), `masked_one_fabric` (warn), `zoned_not_masked` (info), computed once per topology build (~0.1 s at full scale); `/api/checks?area=` and `/api/checks/{id}?ref=`, MCP `health_checks` area/ref, array link on the finding (docs/checks.md).

- Dark mode and NOC wall screen (M7): dark theme for every page made at build time (each CSS rule that sets a colour gets a dark twin, same specificity; SVG attribute colours and canvas charts too), Light/Dark/Auto in the header, kept per browser; `/wall` kiosk screen with big tiles (open problems, slow VMs, sources late, fabric, capacity runway) and one panel cycling every N seconds, dark by default, from the same APIs as Home (docs/themes.md).

- CSV export on the main lists (M5): one server path (`?format=csv` on `/api/vms`, `/api/hosts`, `/api/luns`, `/api/arrays`, `/api/capacity`, `/api/capacity/find`, `/api/fabric/zones`, `/api/fabric/devices`) with the page's filters and sort, every matching row streamed 500 at a time (cap 250k), BOM and Excel-safe cells, `sanset-<list>[-<site>]-<date>.csv`; one Export CSV button on each page (docs/export.md).

- SANset's own blind spots (I10): k3s certificates (12 months, renewed only when k3s restarts) read hourly read-only (API server and kubelet handshakes, cluster CA, upgrade agent, vmauth, own HTTPS, `api.cluster_certs.watch` for the ingress), `sanset_cert_expiry_timestamp_seconds{kind,name}`, Sources > End dates, Home problem under 30 days, Grafana `SansetOwnCertExpiring`/`Critical`, k3s rotate steps (docs/expiry.md); settings backups before every upgrade, rollback and restore (state ConfigMaps, Secret names and keys never values, keep 5 per node), rollback restores them, Settings > System > Settings backups with restore for admins, MCP `settings_backups` (docs/upgrades.md).

- Sources twice, Settings crowded (I9): one list of sources: Settings > Sources is the edit form only (no status columns; a Status link per row, red when failing or late, opens it on /sources), /sources is the status page and gains Used /min and, for admins, an Edit link per source (`?edit=<name>` opens its form); Settings' sections sit in five groups (Sources, Rules and thresholds, People and owners, AI, System), a list on the left from 1400 px and a select below, every section fits 375 px; old `?tab=` and `#anchor` links map to their section (settingsnav.ts); `web/test/settingswidth.mjs` checks 375 and 1440 px with Playwright (docs/settings.md).
- Speed check over every route (I8): `TestSpeedEveryRoute` reads every GET route from the api's router (155 timed), fills path and query parameters with real targets from the full-size demo estate, warms, then times the warm answer (300 ms per page; workbook 4 s, CSV 3 s, /metrics 1 s), prints a table sorted by time with the first answer beside it; `scripts/fullscale-smoke.sh` runs it against the full-scale api. Fixes: fingerprints and rollouts warmed (first answer 4.35 s -> warm), workbook profile kept per hour and metric parts loaded in the background (6.8 s -> 1.9 s), port load shares the impact cache (0.47 s -> 12 ms), game day replay 4 looks at a time and kept a minute (1.25 s -> 0.46 s first); `TestSpeedFixesSameAnswers` checks the answers did not change (docs/testing.md, docs/backend.md).

- 2026-12-11, I7 mockup gaps: Capacity > Performance headroom (PowerMax FE directors and ports, ONTAP nodes and aggregates, PowerFlex pools: busy p95 against the Thresholds limit, days until a Theil-Sen trend crosses it, room for N more average hosts; `/api/capacity/headroom`, MCP `perf_headroom`, docs/headroom.md); heatmap rows for pools and FE ports, a PowerMax write-pending colouring and recurring patterns over 4 weeks (`/api/heatmap/patterns`, MCP `recurring_patterns`, docs/heatmap.md).

- One definition per headline count and unread is not zero (round 5, I2 and I3): `/api/counts` (Go `buildCounts`) feeds the header pill, Home verdict ("32 issues need you (82 problems in them)"), Needs you now rows and folding (`/api/open-problems`), menu badges (fabric badge now one unit: setup findings), Fabric title and the storage tile; each count equals the list its link opens (TestCountsMatchTheirLists, TestAbsentSources); fabric map lists ISLs whose far end was not read, switch inventory shows faults "not read", Top ports filled (byte series in the demo, utilization fallback, `PortsRead`); MCP `headline_counts` (docs/counts.md).

- 2026-12-11, N8 PowerMax 10.5 telemetry intake: a setting per Unisphere server and per array (poll, telemetry, auto;
  Settings > Sources, hot-reload); the collector's OTLP/HTTP receiver (protobuf and JSON, std-lib decoder, bearer token,
  optional TLS, standby proxies to the leader) maps the arrays' stream onto the poller's own series and source times;
  a stream silent for 2 intervals falls back to Unisphere with no gap; Sources "PowerMax telemetry", `/api/powermax/telemetry`,
  MCP `powermax_telemetry`, sansim `-telemetry`, Helm `telemetry:`. 15 -> 11 calls per 5 min per Unisphere on the full sim
  (118 per category). Names and transport assumed, mapping lenient (docs/powermax-telemetry.md).

- Definition changed marker (N6, round 5): version changes per array, cluster, PowerFlex system and switch from the version series every poll writes; latency and used space tested for a step at that moment (2 h median before vs after, robust) with IOPS and MB/s steady, marked "definition changed with upgrade X -> Y, not real"; known-changes table (ONTAP 9.18.1 show-space, more in `api.defchange.known`); normals, 4-week medians, decay, surge, runway, alert drafts and fingerprints re-baseline from it; admins dismiss ("it was real"); `/api/defchanges`, MCP `definition_changes`, What changed > Definition changes, marker lines on charts (docs/definition-changes.md).
- Definition changes per vendor (N6 rework): each ONTAP node marked at its own giveback with the takeover left out and cluster-wide rows at the last node; PowerMax per array and the Unisphere server apart; PowerFlex per system; MDS per switch with counter resets never read as a step; ESXi per host from the topology history; vCenter, Aria and Harvest versions as source-wide upgrades; the mixed-version window on every marker (docs/definition-changes.md, "How SANset knows it was upgraded").

- Array decommission check and migration wave tracker (ideas N1, N2): per array every VM, host, PV, masking view / igroup / SDC map, zone (fcalias members too), login, SRDF/SnapMirror pair, snapshot and device with days since its last I/O; verdict empty / not yet (by owner, next step) / cannot tell (names the unread data); saved migrations (old and new arrays) with VMs and PVs still on old, moved, split per cluster and owner, daily progress from the time machine, path health on the new array and same-VM same-hours latency before vs after with the layer at fault; CSV. `/arrays/{name}/decommission`, `/migrations`, MCP `array_decommission`, `migration_status` (docs/decommission.md, docs/migration.md).

- Per-path latency from SAN Analytics (idea 8): every 15 min one ITL pull query per analytics switch (no clear/differential, field sets by NX-OS release, port by port past 20000 rows, NVMe ITN views), differences summed per path (host HBA x array port) with ECT, DAL, I/O size, outstanding I/Os, errors and the 9.2(2) write delay split; slowest ITLs kept; imbalanced path (2x its siblings) = path problem; API `/api/paths/latency`, MCP `path_latency`, `PathLatency()` for the latency budget, VM/host/LUN pages and Fabric > Path latency (docs/path-latency.md).

- Slow-drain protection coverage (idea 6): per switch DIRL, FPIN sent, portguard, slowport monitor and drop timeouts from the NX-OS release and daily config copy; per host HBA whether it acts on FPIN (ESXi and driver version table); 30-day repeat offenders ranked by stalls x VMs, unprotected first. Congestion > Protection, `/api/fabric/slowdrain`, MCP `slow_drain_coverage` (docs/slow-drain-protection.md).

- 2026-12-10, idea E5 PowerMax 10.5 lighter reads: on Unisphere 10.5 one bulk call per array for every category and one
  for every device (118 -> 15 calls per 5 min per Unisphere on the full sim, FPIN included), same series and source times,
  per-call fallback; FPIN notices from the arrays as `sanset_powermax_fpin_events`, on the host page, Events, slow-drain
  diagnosis, `/api/fpin`, MCP `fpin_notices` and `events`. Path and fields assumed, feature-detected (docs/powermax-105.md).
- Port-monitor policy audit (section E idea 4): each MDS switch's active port-monitor policies, read from the daily config backup (no switch call, NX-OS 6.2-9.4 syntax), against Cisco's sample edge/core policies, the fabric twin and the majority; findings with severity and fix lines as text; Switch configs > Port monitor, `/api/fabric/portmonitor`, MCP `port_monitor_audit`, check `mds_port_monitor` (docs/port-monitor.md).

- Latency budget per VM and the layer at fault (ideas E2 and E9): ESXi KAVG, path (SAN Analytics ECT - DAL), array service time and "unexplained" from one formula shared with the diagnosis bar; history on every VM page, `/api/vms/{vc}/{name}/budget`, MCP `latency_budget`, `diagnose_vm` `Layers`, Ask answers and incident pages say "Layer at fault: array (4.1 of 5.3 ms)" (docs/latency-budget.md).

- 2026-12-10, idea 11 workload fingerprints: per-object fingerprint (SG, PowerFlex volume, ONTAP LUN, VM, device),
  robust weekday baseline, Ledoit-Wolf Mahalanobis with per-feature contributions, CUSUM change points with a fixed
  false-alarm budget, impact ranking, k-medoids workload types, plain-word explanations. API `/api/fingerprints`,
  MCP `workload_changes`, page Performance > Workload changes. Backtest FP 0.05%/day, 15/15 per plant (docs/fingerprints.md).

- Time machine (idea 9): VM, host and LUN pages "as of" a past time (`?at=`), then vs now, per-object path history in topology.db (docs/time-machine.md).

- Graph-walk root cause (idea 8): random walk with restart from the slow VMs over their SAN paths ranks the likely cause, next to BubbleUp; API /api/rootcause/walk, MCP `rank_causes`, slow list, incident page, investigations (docs/graph-rca.md).

- Rule tuner from the team's verdicts (idea 7): each tunable threshold replayed over 30 days, snoozes and close-outs as verdicts, the smallest change that drops the most noise and keeps every confirmed incident; admin accepts or rejects on Tune rules (`/tuner`, `/api/tuner`, MCP `rule_tuning`, docs/rule-tuner.md).

- Interop / HCL check (idea 6): signed interop pack (Broadcom Compatibility Guide, Cisco UCS HCL, Dell E-Lab, NetApp IMT
  rows; CSV and Broadcom export import; model drafts from text matrices, admin confirms), per-host verdicts (known bad,
  off-list, unknown, listed), mixed drivers and firmware per cluster and UCS domain, check hba_mixed_ucs, MCP
  `interop_check`, Interop page (docs/interop.md).

- Slowly getting worse (docs/decay.md): this week vs 4 weeks ago per array, storage group, FE director and port, pool growth speed, PowerFlex, ONTAP, switch and ESXi cluster; `/api/decay`, MCP `slow_decay`, Performance hub page, morning brief lines.

- Optics forecast: days until each SFP's Rx/Tx light or temperature crosses its own level (robust 30-day trend), ports whose errors grow week over week; Optics page "Getting worse", `GET /api/fabric/optics/forecast`, MCP `optics_forecast` (docs/optics.md, Forecast).

- Two-failure sweep (N-2): every pair of failure units that cuts VMs and PVs off their storage, ranked, and per ESXi cluster
  the hosts one failure from an outage (/api/impact/pairs, MCP `failure_pairs`, Plan a change > Two failures, docs/failure-pairs.md).

- NVMe/FC and NVMe/TCP paths (idea N9): ESXi NVMe controllers and namespaces from vCenter nvmeTopology and kuparashit, ANA state per path, PowerMax devices linked by Unisphere 10.5 nguid (else device id and serial), ONTAP namespaces by eui or uuid; TCP lanes skip FI and MDS so fabric failures and the two-failure sweep ignore them; SAN path NVMe lanes, host and LUN sections, NVMe paths page, search by NQN, `/api/nvme/subsystems`, `/api/nvme/paths`, MCP `nvme_paths` (docs/nvme-paths.md).

- 2026-12-08, research shortlist built:
  - PR 110: incidents + Grafana webhook (C3, docs/incidents.md), Ask returns tables and charts (C4, docs/ask-tables.md),
    alert drafts with 30-day backtest (C13, docs/alert-drafts.md), hour-of-week anomalies (C11, docs/anomaly.md),
    capacity surge + PVC fullness (C20, docs/capacity-surge.md), odd one out + what slow VMs share (C5,
    docs/outliers.md, docs/bubbleup.md), who is hurting it (C10, docs/contention.md), ONTAP EMS (C9a, docs/ems.md),
    ESXi multipath checks (C14, docs/multipath.md). Schema 20.
  - PR 148: change follow-up + plan gaps + quiet windows (C7, C17, docs/change-followup.md), rollouts (C16,
    docs/rollouts.md), advisory pack (C6, docs/advisories.md), ransomware signals (C19, docs/ransomware.md), what-if (C18,
    docs/whatif.md), syslog events via VictoriaLogs (C9b, docs/events.md), triage/maintenance (docs/triage.md), end dates
    (docs/expiry.md), no-copy storage (docs/protection.md), source drift (docs/drift.md), MDS config diff
    (docs/config-backup.md), estate XLSX (docs/report.md).
  - PR 155 AI guardrails + eval (C2, docs/ai-guardrails.md); PR 163 MCP recipes (C15); C8 incident memory (PR 164) and C1
    investigation agent: in the merge queue.
  - Follow-ups: PR 152 device latency band + off normal by owner, PR 153 HBA driver/firmware + mixed check, PR 154
    port-channel members + uneven member outlier.
- 2026-12-08, #19 VMs on several datastores: the parser reads a datastore list (`datastore` as a list,
  `datastores`, `ds`, `disks[].datastore`) and every listed datastore gets paths. A vCenter whose export
  names one datastore per VM gives a floor, not a count: "VMs homed here: N ... check first". Key names
  to confirm on site (probe note `vm datastore keys`).
- 2026-12-08, #20 Settings refuses a Harvest database with 0 `lun_labels`; warns (confirm before Save) when an
  external VictoriaMetrics has under 3 days of SANset history. #21 Harvest routing matches metric names only,
  never label names, never `sanset_*`.
- 2026-12-08, #18 OpenShift read only partly is not read: "safe" needs every configured cluster read
  in the last 3 hours; otherwise "check first" names the cluster (reclaim and delete check, schema 13).
- 2026-12-08, #22 Check a change takes PowerFlex SDS, protection domain, pool and gateway steps: a PowerFlex
  verdict per step, lose access for two SDSs of one domain in one step or one window, "wait for the rebuild"
  between steps on one domain.
- 2026-12-08, PR 77 production hardening (also #16 missing objects for MDS and PowerFlex, #17 `retries: 0`, kuparashit API source, AD lockout guard): version matrix (docs/versions.md), risks and fixes
  (docs/production-risks.md), auth/TLS, timeouts, partial outages, clock skew, upgrades.

- 2026-12-08, team batch: PowerFlex SDS, protection domain, pool and gateway impact (#6, schema 12);
  audit round 3 (NetApp shrink needs snapshot data, delete check needs OpenShift read, "no VM homed here",
  Ask never says "nothing wrong" when a check failed).

- 2026-12-08, PowerMax write pending and SRDF/S write time in the slow-VM diagnosis (`pmax-write-pending`,
  `pmax-srdf-sync`). One Array call per array, one RDFS call per array with a sync group. Key names: probe first.
- 2026-12-08, morning brief: "Since yesterday" card on top of Home, `GET /api/brief?hours=12`, AI "what happened overnight" (docs/brief.md).
- 2026-12-08, #8 NetApp FC LIF WWPNs from Harvest: SANset's `FcLif` Harvest template (`/api/network/fc/interfaces`)
  gives each LIF's WWPN, SVM and home port. Path: HBA -> MDS port -> LIF -> SVM -> LUN, only the LUN's own
  cluster's LIFs (VM page and impact). Old LUN-based guess stays when no LIF data. Schema 12. Sim and demo carry it.

- 2026-12-08, metrics database live from Settings: external VictoriaMetrics URL (api reads it, collector also
  writes it, built-in keeps a copy), Harvest exporters scraped by the collector or Harvest's database read only.
  Test must pass before save. No helm.

- 2026-12-08, stored normals and partial outages:
  - #13 VM hops, the slow-VM list and Home read the collector's stored normals (one cached read; VM read normals
    stored too, `kind="vm_read"`), no 28-day query. The slow list has its own fast answer (`/api/estate/slow`);
    causes fill in when the estate lands. Full-scale demo: hops ~0.1 s, slow list ~15 ms warm.
  - #14 A late Unisphere's arrays keep their groups, directors and causes on Home, "as of 21:10, Unisphere late".
  - #15 Staleness per Aria: only the down Aria's vCenters are "as of" or unknown (Home, list, report, VM page, verdict).
- 2026-12-08, PR 72 (bad-day audit): Home has one row per root cause (busy array, PowerFlex pool, ONTAP aggregate,
  slow-drain ports). No false green while Aria is down. Report covers every platform. MDS counter resets clamped.
  Verdicts: a bad array-side fault wins once its volume is off normal. Ask answers same-named VMs per vCenter,
  "what is wrong now" and "is the fabric ok". Flapping ports named. Heatmap warm.

- 2026-12-08, NetApp and PowerFlex listing, ONTAP snapshots, I/O size:
  - #7 Every ONTAP LUN and PowerFlex volume has a LUN row, also those no ESXi host sees (kind `no_host`,
    schema 11): `/luns?array=<cluster or system>` lists them and their page says "check first". NAS volumes show
    as one line under the cluster's LUN list. Search hits open these pages, not the Reclaim sizing list.
  - #9 NetApp LUN delete check: ONTAP snapshots on its volume (`volume_snapshot_count`) mean "check first".
  - #11 Average I/O size and read share per storage group, NetApp LUN and PowerFlex volume, from metrics
    already pulled: LUN page, a group's LUN list, and the diagnosis ("large I/O, latency per I/O is higher").
- 2026-12-08, storage owners and transit:
  - #4 Setup check `volume_two_owners` (critical): one volume bound by PVs in two OpenShift clusters, or by a PV
    and an ESXi datastore or RDM. Charged to the array (Data protection), so Health and Home list it.
  - #5 Impact on a switch or ISL port with E/TE ports says "transit lanes are not counted" when some HBA reaches
    its array ports with neither end on it. SANset reads no FSPF routes, so it does not guess (docs/fabric-pages.md).
  - #10 PowerFlex volumes ESXi uses but mapped to no SDC: risk `powerflex_unmapped_in_use` on Reclaim, and a check.
  - #12 sansim: every PV has its own volume (was 44 PVs on one); two planted two-owner cases, 3 stale RDMs,
    2 LUN conflicts, ISL port channels. Tests keep same-named VMs apart through the real Aria collector.
- 2026-12-08, PR "Day-one audit fixes":
  - Reclaim and the LUN delete check never call used, replicated (SRDF, SnapMirror) or snapshot storage safe.
    Shared datastores are judged once across vCenters. The headline leads with space back (allocated), not provisioned.
  - Devices in no storage group and no host are visible. "Unused" LUNs no longer include OpenShift ones.
  - Maintenance impact counts the array side: target switch ports, array ports, directors, switches behind an ISL.
    Unknown names return 404, not "nothing breaks". PowerFlex is IP: no fabric, no single-fabric alarm.
  - Current Aria data keeps flowing during a refill. Normals need 3 days of history. One slow rule for Home,
    Insights and Health. Home counts every critical (replication, switches, full pools).
    PowerFlex capacity is usable, not raw. Heavy pages are warmed after each topology swap.
  - NetApp in the topology (cluster, SVM, volume, LUN) from Harvest: VM path, LUN page latency, health and capacity.
    Search finds storage groups, arrays, devices, switches, ports, WWPNs and NetApp/PowerFlex volumes.
  - Short screens: menu sections fold, so the menu fits without scrolling.
- Earlier: PRs 1-69 (see git log).

## Questions for Gilad

Kept short. Answered ones move into the docs.

1. Real storage group naming pattern (for capacity owners, docs/capacity.md).

Answered 2026-12-08: no PowerFlex replication on site (unmapped volumes are safe again). AD admin group, VictoriaMetrics URL and Harvest are entered in Settings on site.
Nodes run RHEL (SELinux assumed enforcing). AD locks an account after 5 wrong passwords. kuparashit renames the old
export, writes a new file and deletes files older than a week.
