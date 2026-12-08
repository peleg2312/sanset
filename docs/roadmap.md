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

## Candidates (research 2026-12-08, waiting for Gilad to pick)

Wide search of vendor AI (NetApp Console/DII, Dell AIOps/CloudIQ/Unisphere, Pure, HPE, Cisco, Broadcom, Virtana,
IBM, Hitachi), commercial tools, open source and AI-ops research, then a verifier pass against sources and this repo.
Full report with links, rejected ideas and unverified claims: [research/2026-12-08-shortlist.md](research/2026-12-08-shortlist.md)
(raw agent notes in `research/raw/`). None of these is built. Effort: S days, M 1-2 weeks, L more.

| # | Idea | What it does | Effort | Needs from Gilad |
|---|---|---|---|---|
| C1 | Investigation agent | Paste a ticket or "slow since Tuesday 02:00"; agent tests one cause per query, saves a page with evidence and ruled-out causes (Cisco AI Canvas, Datadog Bits, HolmesGPT) | M | Gateway token/concurrency limits |
| C2 | AI guardrails + test harness | Every number in an AI answer must come from a tool result; sansim faults with known causes score the agent nightly | M | - |
| C3 | Incident grouping by path | Alerts and off-normals sharing a path element become one incident with start/end/blast radius; Grafana inhibits per-VM alerts | M | Grafana contact point to SANset |
| C4 | Ask returns tables | Question compiled to the list API's filter JSON (validated) or PromQL; real paged table, pin to a workspace (Dell AI Recommendations) | S-M | - |
| C5 | Peer outliers + "what do slow VMs share" | One host of 40 on a device slow = host/path; slow set vs normal set over every path attribute | S-M | HBA driver/firmware in kuparashit |
| C6 | Offline advisory / bug / end-of-life pack | Signed pack of advisories and release notes; LLM turns prose into version rules, matched to the estate | M | Who builds the pack outside |
| C7 | Did the change do what the ticket said | After a window: plan vs topology diff vs metrics (partly done, unplanned, regressions) | S-M | - |
| C8 | Incident memory + runbook drafts | Closed investigations matched by cause and path shape; "remember this" from Claude Code | M | OK for a SANset notes store |
| C9 | Events: ONTAP EMS, then syslog into VictoriaLogs | Harvest EMS (S) now; MDS/ESXi/FI/PowerFlex syslog for SCSI sense codes per path and new log patterns | S / M | Syslog forwarding, one more pod |
| C10 | Contention attribution per slowdown | Self-inflicted vs contention, top 5 correlated objects on the whole path, ordered by who moved first | M | - |
| C11 | Seasonal anomaly detection | Hour-of-week normals, Z-score + floor, `sanset_anomaly_score` series, last-5-weeks overlay (Hitachi, DII) | S-M | - |
| C12 | Application inference | LLM proposes apps tying SGs, VMs, datastores, volumes, namespaces; team confirms | M | DII annotation export if any |
| C13 | Alerts in plain language, backtested | Sentence to MetricsQL rule; vmalert replay shows how often it would have fired | S-M | - |
| C14 | ESXi multipath best-practice checks | Not Round Robin, IOPS limit 1000, wrong SATP, queue depth | S-M | kuparashit PSP/IOPS fields |
| C15 | More read-only MCP servers + recipes | VictoriaMetrics, Grafana `--disable-write`, Kubernetes `--read-only`; SANset recipes as MCP prompts | S | Mirror images |
| C16 | Bad-change detector | Firmware/driver rollouts: faults after vs before per object (Microsoft Gandalf) | M | - |
| C17 | Plan gaps + quiet windows | Check a change also finds missing waits/rollback/clashes and suggests the quietest window | M | - |
| C18 | Workload simulation | Move/scale/clone SGs, see projected load on arrays, ports, ISLs (Pure1 Meta) | M-L | - |
| C19 | Ransomware signal | PowerMax per-SG reducible data jump + ONTAP ARP/AI state | M | ONTAP versions, ARP licence |
| C20 | Capacity surge + PVC fullness | Hourly surge with who caused it; kubelet PVC fullness joined to the array volume | S | Thanos read token per cluster |

Runners-up (not AI): findings ack/assign/snooze, MDS config backup and diff, certificate/licence expiry, estate XLSX
export, protection coverage gaps, VM snapshots and orphaned VMDKs, source schema drift sentinel.

## Later

- MDS OBFL history, FPIN and port-monitor trips (need probe output first, docs/congestion.md).
- Transit lanes in impact: read `show fspf internal route` or `show topology` per switch (probe first).
- ESXi DAVG/KAVG in the slow-VM diagnosis.
- PowerFlex 5.x Gen2 (/dtapi metrics). Refused today (docs/versions.md).
- Intersight-managed UCS domains: invisible today, would need the Intersight PVA API.
- k3s certificate-expiry alert: no metric reaches VictoriaMetrics yet.
- helm rollback re-applies the old Settings ConfigMap (workaround in docs/upgrade.md).

## Done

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
