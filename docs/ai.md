# AI: SANset in the brain, Ask SANset, insights

SANset already holds the joined-up picture no single-box tool has: every VM's
path from ESXi to the array device, latency history for every hop, 40 diagnosis
causes, capacity trends. This page covers the three ways that picture reaches
AI on the dark site. All three are read-only: no tool can change anything, on
SANset or on any source.

| Piece | Where | Needs a model? |
| --- | --- | --- |
| MCP server `/mcp` | `sanset api`, for the storage team's Claude Code brain | The brain's own |
| Ask SANset page | SANset UI | The site's model gateway (optional) |
| Check a change page | SANset UI, MCP tool `check_change` | Optional: the model reads free text; without it SANset matches names |
| Alert drafts page, MCP `draft_alert` | SANset UI | Optional: the model drafts from a sentence; without it keywords or a form |
| What if page | SANset UI, MCP tool `what_if` | No: the numbers and verdict are SANset's linear model |
| Insights: off normal now, filling up | Home page, `/api/insights`, Grafana series | No |
| Rollouts: stop/continue note | Rollouts page, `/api/rollouts/note` | Optional: the model words the 3-line note from SANset's numbers; checked, else SANset's own (docs/rollouts.md) |
| Advisory drafts | Advisories page: a text-only advisory becomes a draft rule (forced `advisory_rule` tool, strict schema, evidence quote); an admin confirms it | Optional: without it the rule is written by hand. Matching is SANset's code (docs/advisories.md) |
| Interop drafts | Interop page: a compatibility matrix carried as text becomes draft rows (forced `interop_rows` tool, strict schema, evidence quote per row); an admin confirms | Optional: without it rows come from the signed pack or a CSV / Broadcom export (docs/interop.md) |
| Ransomware signals | Ransomware signals page, MCP tool `ransomware_signals` | No (docs/ransomware.md) |
| Workload changes (fingerprints) | Workload changes page, MCP tool `workload_changes` | No: robust statistics, CUSUM, Mahalanobis, k-medoids (docs/fingerprints.md) |
| Slowly getting worse | Slowly getting worse page, MCP tool `slow_decay` | No (docs/decay.md) |
| Investigations page, MCP `investigate` | SANset UI | Optional: the model tests hypotheses; without it SANset's evidence and rules (docs/investigations.md) |

## 1. SANset as an MCP server (for the brain)

`sanset api` serves the Model Context Protocol at `/mcp` (Streamable HTTP,
plain JSON answers, protocol 2025-03-26 to 2025-11-25). Turn it on and make
client tokens on **Settings > MCP server**, and download the Claude Code plugin
(skills, agents, `.mcp.json`) there: docs/mcp-plugin.md. A tokens file still
works too:

```yaml
api:
  mcp:
    tokens_file: /etc/sanset/secrets/mcp-tokens   # key mcp-tokens in the credentials Secret
```

The file holds one client per line, `<name> <token>`; the name shows in the
audit log. Make a token per client (`openssl rand -hex 32`); the file is read
again every 30 seconds, so adding or revoking a client needs no restart.

Tools (`internal/api/tools.go`), all `readOnlyHint: true`:

| Tool | Answers |
| --- | --- |
| `search` | find a VM, host, datastore, LUN (NAA/WWN), PVC by any part of the name |
| `estate_summary` | counts and snapshot age |
| `slow_now` | slowest VMs now, causes, slow storage groups |
| `insights` | groups and volumes far off their 4-week normal; pools full soon |
| `headline_counts` | every headline count (open problems, slow VMs, fabric setup findings, sources needing you, open incidents, check findings, poor scores, slower than normal) with its label, definition and list page; unread counts say so (docs/counts.md) |
| `list_incidents` | incidents (problems that started together on one part of the SAN): id, element, start, end, blast radius; `state`, `since`, `query` (docs/incidents.md) |
| `incident` | one incident by id: element and its path, blast radius with sample VMs, hosts and PVs, every member signal, `LayerAtFault` (the layer at fault of its slowest sample VM) |
| `similar_incidents` | past incidents built like this one (weighted Jaccard over cause codes, element kinds, objects, metric shape, time of day; not text), with what people confirmed and fixed, and a "Seen before" line; by `incident`, `vm` + `case`, or `element` + `causes` (docs/memory.md) |
| `object_notes` | engineers' notes on objects (array, director, switch, storage group, host, incident); `element`, `query`. Read-only: notes are added on the object's page |
| `investigate` | investigate an incident, a complaint as written or an object over a past window: evidence, hypotheses tested, leading cause, unknowns, read-only next steps; or read one by `id` (docs/investigations.md) |
| `vm` | one VM's full SAN path and disks |
| `diagnose_vm` | why one VM is slow: verdict, cause code, every hop |
| `latency_budget` | one VM's latency split into ESXi host, path, array and unexplained over a range, the layer at fault (docs/latency-budget.md); `diagnose_vm` carries the split for now in `Layers` |
| `peer_outliers` | the odd one out among peers: a host slower than the others on its storage, a busy FE port, a slow SDS, one HBA with errors or all the traffic, one port-channel member carrying the channel's load (docs/outliers.md, docs/portchannel.md) |
| `slow_vms_share` | what the slow VMs share: path parts ranked by lift against all VMs (docs/bubbleup.md) |
| `rank_causes` | graph walk from the slow VMs: the shared elements most likely to be the cause, with evidence and BubbleUp agreement (docs/graph-rca.md) |
| `who_is_hurting` | one slow VM, group, PowerFlex volume or ONTAP LUN: self-inflicted or contention, top 5 neighbours that rose first; `end` for a past window (docs/contention.md) |
| `vm_latency` | one VM's latency and IOPS over 1 h to 30 d, summarised |
| `list_vms` | paged, filtered, sorted by latency or IOPS |
| `host` | one ESXi host: HBAs (login state, model, driver, firmware), LUNs, VMs |
| `lun` | one LUN by NAA: users, and the "can I remove it" check |
| `list_luns` | paged LUN list by kind, array, slow groups |
| `impact` | what breaks if a switch, port, fabric, FI, host, array port or director goes down |
| `failure_pairs` | two-failure sweep: the pairs of failure units (switches, FIs, directors, array ports, ONTAP nodes, one HBA + one infra unit, two SDSs of a PowerFlex domain) that cut VMs or PVs off, ranked, and per ESXi cluster the hosts one failure from an outage (docs/failure-pairs.md) |
| `nvme_paths` | NVMe/FC and NVMe/TCP: the subsystems hosts are connected to (array, transports, ANA states), or per host, controller and namespace the adapter, target address and ANA state; TCP paths skip the fabric (docs/nvme-paths.md) |
| `check_change` | a whole change plan, step by step (see section 3), with the plan's gaps and the quietest windows; optional `from`/`to` find other saved plans in the window |
| `verify_change` | did a saved change do what the ticket said: per step done / partly / not done, unplanned changes, regressions (docs/change-followup.md) |
| `what_if` | simulate scale, move, clone or a new workload: pool runway, FE busy, write pending, ISLs, SRDF before and after, or rank arrays for placement (docs/whatif.md) |
| `fabric_health` | both fabrics: ports with errors, slow drain, logged-out HBAs |
| `fabric_congestion` | congested switch ports and slow drain over time (docs/congestion.md) |
| `port_anomalies` | switch, PowerMax FE and NetApp FC ports off their own hour-of-week normal (traffic, utilization, errors, TxWait), with who is on the port (docs/port-normals.md) |
| `path_latency` | per-path ECT, DAL, IOPS, I/O size, outstanding I/Os and errors from SAN Analytics ITL rows; imbalanced paths; path vs array owner (docs/path-latency.md) |
| `slow_drain_coverage` | slow-drain protection per switch (DIRL, FPIN sent, portguard, slowport monitor, NX-OS release) and the 30-day repeat offenders, unprotected first (docs/slow-drain-protection.md) |
| `fabric_optics` | SFP optics near their limits (docs/optics.md) |
| `optics_forecast` | SFP optics getting worse: days until they cross their levels; port errors growing week over week (docs/optics.md) |
| `fabric_switch_health` | switch CPU, memory, fans, power, temperature (docs/switch-health.md) |
| `switch_config_diff` | MDS daily config backups: one switch's changes per day with the diff, hosts on changed ports and zones, twin and golden compare; without `switch`, golden and twin over every switch (docs/config-backup.md) |
| `port_monitor_audit` | MDS port-monitor policies from the config backups against Cisco's sample policies, the fabric twin and the majority: findings with severity and the config lines to fix them; filters switch, fabric, severity (docs/port-monitor.md) |
| `capacity` | every pool with growth and days until full |
| `replication_health` | SRDF and SnapMirror lag and state (docs/replication.md) |
| `capacity_surges` | pools that grew far more than usual in the last 3 hours, and who grew them |
| `perf_headroom` | performance headroom: FE directors and ports, ONTAP nodes and aggregates, PowerFlex pools: busy at the busy hour against the limit, days until the trend crosses it, room for N more average hosts (docs/headroom.md) |
| `recurring_patterns` | rows hot at the same hour of the week in 3 of the last 4 weeks (backup windows), from the heatmap (docs/heatmap.md) |
| `pvc_fullness` | OpenShift claims nearly full inside, or big and barely used |
| `capacity_by_owner` | allocated capacity per owner or per storage group |
| `reclaim` | orphan LUNs, stale RDMs, unused OpenShift volumes |
| `idle_storage` | PowerMax groups, PowerFlex volumes, NetApp LUNs and volumes with no I/O for 30 days that still hold space, with users and owner |
| `array_decommission` | one array, NetApp cluster, PowerFlex or VAST system: what still uses it (VMs, PVs, hosts, masking, zones, replication, snapshots, device I/O), verdict empty / not yet / cannot tell, next steps by owner (docs/decommission.md) |
| `migration_status` | saved migrations (old to new arrays): VMs still on old, moved, split, per cluster; progress per day; path health and latency before vs after for moved VMs (docs/migration.md) |
| `daily_report` | The daily health and capacity report as Markdown (headline, slow storage, fabric, checks, replication, capacity, idle storage, changes); `date` for a past day; `period` week or month for the manager summary against the period before (docs/report.md) |
| `make_ticket` | An incident, check (or one finding), VM slow verdict or investigation as a ticket: title, plain-text body from the site's template and JSON (`sanset.ticket/v1`, docs/tickets.md); `kind`, `id`, `object`. Creates nothing anywhere |
| `morning_brief` | What happened overnight as short Markdown: top 3 to do, root causes with start and end, stale sources, pools full in 30 days, new findings, changes; `hours` (default 12) |
| `ontap_events` | ONTAP EMS storage events (Harvest): LUN/volume offline, volume full, port down, ARP, SnapMirror; `naa` for one LUN's volume, aggregate and node; active first |
| `netapp_volume_sizes` | ONTAP volumes with LUNs that are too small or too big for them |
| `openshift_volumes` | PVs and the array behind each claim |
| `query_metrics` | one MetricsQL query over the whitelisted metric catalogue, last 1 h to 30 d, capped (docs/ask-tables.md) |
| `draft_alert` | an alert rule from a sentence or a query, replayed over 30 days, as Grafana and vmalert YAML (docs/alert-drafts.md) |
| `health_checks` | every check with its failing objects (docs/checks.md); area filters the summary, ref the findings of one host or array (zoned vs masked) |
| `health_scores` | health score per array, fabric and cluster (docs/health-score.md) |
| `noisy_neighbours` | who shares storage with a slow VM and is busy (docs/neighbours.md) |
| `recent_changes` | what changed in the topology and ONTAP events, newest first (docs/changes.md) |
| `as_of` | a VM, host or device as it was at a past time: path then vs now, changes before, incidents, latency around it (docs/time-machine.md) |
| `events` | syslog storage events (docs/events.md): QUEUE FULL and SCSI errors per device, host and path, dead paths, APD/PDL, port-monitor trips, link failures, credit loss, FPIN, zone changes |
| `fpin_notices` | FPIN notices the PowerMax arrays logged (Unisphere 10.5 REST, docs/powermax-105.md): congestion, peer congestion, link integrity, delivery disruption per host HBA, array port and time; also in `events` as ArrayFPIN |
| `powermax_telemetry` | Per PowerMax array: the performance source setting (poll, telemetry, auto) and how the last cycle read it (telemetry, poll, fallback, waiting), age of the last push, names not placed (docs/powermax-telemetry.md) |
| `new_log_patterns` | log templates new in the last 24 h or 5x their usual rate (Drain, counted by SANset; the model only labels them) |
| `sources` | each source's version, last success and lag |
| `metrics_storage` | SANset's own metrics database per VictoriaMetrics copy: used, free, floor, retention, samples/s, bytes per sample, GB/day, days left, steady state at retention |
| `source_fields` | expected source fields found, missing or under another spelling, and the pages a missing one empties |
| `rollouts` | version rollouts (ESXi, HBA driver, NX-OS, PowerMaxOS, PowerFlex, UCS) with progress and fault rates after the change vs the old version; verdict fine / watch / stop (docs/rollouts.md) |
| `definition_changes` | steps at a source upgrade that come from a new definition of the number, not the workload (ONTAP 9.18.1 show-space): marked, expected (known change), real; the baselines ignore marked ones (docs/definition-changes.md) |
| `advisories` | vendor advisories and end-of-support dates from the signed pack that hit polled versions: "6 of 24 PowerMax match DSA-2026-123 (fixed in ...)", the systems, the ones to check by hand (docs/advisories.md) |
| `interop_check` | interop (HCL) check: each ESXi host's HBA model, driver, firmware, ESXi build and UCS release, and the array and switch versions it uses, against the imported compatibility rows (bad, off-list, unknown, listed), plus mixed drivers and firmware per cluster or UCS domain (docs/interop.md) |
| `ransomware_signals` | PowerMax groups whose unreducible share jumped against their 2-week normal, ONTAP ARP state of SAN volumes, ARP events, coverage gaps (docs/ransomware.md) |
| `workload_changes` | objects whose workload changed against their own normal, ranked by impact, with what changed in plain words, since when, and the workload type they now act like (docs/fingerprints.md) |
| `slow_decay` | What got slowly worse over 5 weeks (this week vs 4 weeks ago): arrays, storage groups, FE directors and ports, pool growth speed, PowerFlex, ONTAP, switches, ESXi clusters, with the 5 weekly points (docs/decay.md) |
| `protection_gaps` | storage with no copy at all (no SRDF, SnapVX, SnapMirror, snapshots or snapshot policy), by owner (docs/protection.md) |
| `triage_state` | read only: acknowledged, assigned and snoozed findings and root causes, maintenance windows, audit trail (docs/triage.md); changes only in the pages |
| `rule_tuning` | read only: threshold proposals from the team's verdicts (snoozed or "expected" = noise, closed out as real = confirmed), each backtested over 30 days; accept or reject only on the Tune rules page (docs/rule-tuner.md) |
| `expiries` | source certificates, SANset's own and listed licences and contracts with days left (docs/expiry.md) |
| `settings_backups` | read only: the settings and state backups taken before each upgrade, rollback or restore, newest first (docs/upgrades.md); restore only on Settings > System |

Prompts (investigation recipes, `internal/api/recipes.go`), like NetApp DII's
MCP recipes: each returns one message telling the client model which tools to
call in which order, what to compare, and what a good answer holds (numbers
from tools, causes ruled out). In Claude Code they are `/mcp__sanset__<name>`.

| Prompt | Arguments | Plan in short |
| --- | --- | --- |
| `slow_application` | vm (required), window | search, diagnose_vm, vm_latency, then who_is_hurting / peer_outliers / fabric_congestion by cause, recent_changes, list_incidents |
| `before_fabric_window` | target (required), date | impact, health_checks (one-path hosts), fabric_health, fabric_congestion, fabric_switch_health of the other fabric, recent_changes |
| `array_upgrade_readiness` | array (required) | health_scores, check_change (director by director), health_checks, noisy_neighbours, replication_health, list_vms, ontap_events, capacity, sources |
| `month_end_capacity` | month | capacity, capacity_surges, capacity_by_owner, reclaim, idle_storage, pvc_fullness, netapp_volume_sizes |
| `lun_removal_check` | naa (required) | lun per NAA, check_change, recent_changes, idle_storage, ontap_events |
| `morning_check` | none | sources, morning_brief, problems, list_incidents, slow_now, fabric_congestion, replication_health, capacity_surges, health_checks |
| `after_change_verify` | change (required), since | check_change (objects), recent_changes, fabric_health, health_checks, slow_now, list_incidents, sources |
| `openshift_volume_slow` | namespace (required), pvc, cluster | openshift_volumes, pvc_fullness, who_is_hurting by backend, lun, query_metrics, list_incidents |

Resources: `sanset://docs/diagnosis` (every cause code and its rule, the
Causes section of docs/diagnosis.md), `sanset://thresholds` (the limits in
force now), `sanset://recipes` (the list above). A test checks that every
tool and check id a recipe names exists.

Ask SANset uses the same recipes: a question that matches one ("is it safe to
upgrade array X", "can I remove these LUNs", "we reboot switch Y on Sunday")
gives the model that recipe as its plan, and the answer says "Followed the …
plan". Without a model Ask answers as before.

Read-only companion servers for the brain (VictoriaMetrics, Grafana,
Kubernetes, ONTAP, Harvest MCP), with their read-only and no-telemetry
settings: docs/mcp-companions.md.

An answer over 48 KB keeps being JSON: the longest lists are shortened and `Cut` says which
(slow_now, fabric_health and fabric_congestion pass 48 KB at full scale).

Every tool is a GET on SANset's own API run in-process, so answers come from
the topology snapshot and the caches the UI uses: an AI client adds no call to
any array, switch or vCenter. Answers are capped at 48 KB (lists say how to
page), each client may run 4 calls at once, and every call is logged with
client, tool, arguments, time and size (`sanset_ai_tool_calls_total` counts
them).

### Add it to the san team's brain

In the team repository's `mcp.json` (the plugin carries it to every member):

```json
"sanset": {
  "type": "http",
  "url": "https://sanset.corp.local/mcp",
  "headers": {"Authorization": "Bearer <token for brain-san>"}
}
```

or for one person: `claude mcp add --transport http sanset https://sanset.corp.local/mcp --header "Authorization: Bearer <token>"`.

Better: download the SANset plugin from Settings > MCP server
(docs/mcp-plugin.md). Its `san-triage` skill tells the brain to start with
SANset for VM, LUN and "what breaks" questions and only then drill into one box
with powermax-mcp, powerflex-mcp, mds-mcp or ucsc-mcp; nine task skills and
three read-only agents come with it.

SANset can also read the brain itself, from its GitLab repository, and give
Ask SANset the team's skills, notes and read-only MCP servers: docs/brain.md.

## 2. Ask SANset (in the UI)

**Ask SANset** (left menu) takes questions in plain words. With a model set
up, the model answers using the same tools as the MCP server, only for the
signed-in user's question, at most 10 tool rounds, and shows which tools it
looked at.

```yaml
api:
  ai:
    base_url: https://ai-gateway.corp.local   # the brain's ANTHROPIC_BASE_URL
    key_file: /etc/sanset/secrets/ai-key       # optional: its own key, not a person's
    key_header: x-api-key                      # or bearer, as the gateway wants
    model: claude-opus-5-5                     # the name the gateway knows
    ca_file: /etc/sanset/ca/corp-ca.pem        # optional
    # insecure_skip_verify: true               # https without a CA file (lab only)
```

No key: leave `key_file` out. Requests then carry no key header, for a gateway
that takes none. No CA file: use an `http://` gateway, or set
`insecure_skip_verify: true` for `https://` (the image has no CA roots). A key
or CA file that cannot be read does not stop the api: it logs the error and Ask
gives SANset's own answers.

The gateway must speak the Anthropic Messages API (`POST /v1/messages`), the
same thing Claude Code uses through it. The API pods need network access to it
and nothing else new.

Without `base_url` (and in the browser demo) nothing breaks: Ask answers the
common questions itself (why is this VM slow, what is slow now, what breaks if
I reboot X, which pools fill up, what can I reclaim, what is wrong right now, what happened overnight,
is the fabric OK) by picking the tool from the question's words. It also answers: can I remove
<NAA or eui> (with or without `naa.`), which VMs use datastore D, which LUNs does VM V use, a host by
its short name or an HBA WWPN, how full is pool P (every array that has a pool of that name, or
"P on 0009"), why is group G or array A slow, what changed since yesterday or on a host, VM or LUN,
how many VMs/hosts/LUNs, top 10 busiest arrays or storage groups, replication and ransomware. A name
SANset does not know is said ("knows no VM named ...", with names that start alike), never answered
with something else. "What is slow now" counts slow VMs as Home does; "what is off normal" lists
the storage off its normal (Insights). Short PowerMax serials ("array 0009") and NetApp/PowerFlex
names work in list questions. The example "why is ... slow" names this site's slowest VM. "What is
wrong" ranks problems as Home does. "Fabric" lists congestion culprits, ports
flapping or down and failing switch checks. A VM name in several vCenters gets
one answer per vCenter, slow first; name the vCenter to ask about one. A slow VM's answer names the layer at
fault with its numbers ("Layer at fault: array (4.1 of 5.3 ms)", docs/latency-budget.md), from the diagnosis's
`Layers`, with or without a model; the model is told to cite those numbers, and the number check finds them in
`diagnose_vm`'s result. If the model fails or times out, the answer
falls back to the same basic answer and says why.

List questions ("VMs on array X slower than 10 ms", "PVCs in namespace etl") get the live list as a table,
and history questions ("write latency of SG_X last 7 days") a chart: the model only compiles the question into
the list's filters or a whitelisted query; SANset checks and runs it (docs/ask-tables.md). Without a model the
keyword router does the same for the common patterns.

Guardrails: the model gets only read-only tools; tool output is marked as data
in the system prompt (VM names and notes cannot steer it); answers must cite
tool results; at most 4 questions run at once. Every number, date and name in
a model's answer is checked against the tool results it got, and what they do
not hold is marked "not found in the data". Every model call is audited
(Settings > AI activity: user, tokens, tools, guard), AI can be switched off
whole or per feature, and `sanset ai-eval` scores a model on known questions
before the gateway's model is changed: docs/ai-guardrails.md.

## 3. Check a change (in the UI and as `check_change`)

Paste a change plan as written (CAB ticket, email, NAA list from Excel) on
**Check a change**. Each step becomes the things it takes down or removes,
and SANset checks every step against the SAN map:

| Step | Check | Verdict |
| --- | --- | --- |
| switch, port, fabric, FI, array port, director down | maintenance impact | Stop when a VM loses every path (it already runs on one path through it); else Safe, with how many drop to one path |
| host reboot, cluster patch | the host's cluster | Safe (maintenance mode first); Check when peers already miss a path or a third of the cluster goes at once; Stop when the whole cluster or a host in no cluster goes |
| LUN removal | `Delete` verdict per NAA | Stop when any is in use; Check when one needs unmasking first or is unknown |
| PowerFlex SDS, protection domain, pool, gateway down | SDS-down impact (docs/powerflex.md) | Stop on lose access; Check on survivable (never Safe: a rebuild runs) or check first; Check on management only (MDM quorum is not read). The PowerFlex verdict shows under the step verdict |
| config change (zoning, SG move) | none | Not checked, said so |

Then all network steps are checked **together**: steps that are each fine
can cut both paths of a VM in one window (fabric A switch + fabric B
switch). That row says which VMs and to split the windows. It also says
Stop when SDSs of one protection domain from different steps would be down
at once. A later step on a domain an earlier step took an SDS of says "wait
for the rebuild to finish between steps". A bare SDS name that several
PowerFlex systems have (`sds-03`) is listed as unknown: write `pflex-01/sds-03`
or "sds-03 of pflex-01".

Who reads the plan: with `api.ai` set, the model splits the text into steps
and names (any wording or language, ranges like `esx-r07-15/16`, "all hosts
in cluster X") with a forced `plan_steps` tool call, low effort, no tools that
reach anything. SANset then resolves every name itself, and names it does
not know are listed, never guessed. Without a model (and in the browser
demo) SANset reads one step per line and matches the host, cluster, switch,
port, fabric, FI and NAA names it knows. Verdicts never come from the model.
At full scale (sansim, 36k VMs) a 9-step plan takes about 1 s, then 10 ms
when re-checked (impact answers are cached per snapshot).

After the verdicts SANset also lists what the plan is **missing** (no wait
between a fabric A and a fabric B step, no rollback, a PowerFlex SDS step while
its domain rebuilds or two SDSs of one domain, another saved ticket on the same
switch or array in an overlapping window, firmware on a switch that carries a
host's only path) and the **quietest** 2-4 h windows of the next 7 days. A
checked plan can be saved with its ticket and window and followed up after it
(`verify_change`). Both are SANset code; see docs/change-followup.md.

## 4. Insights: off normal and filling up

`/api/insights` and the Home page's **Off normal now** panel list storage
groups, PowerFlex volumes and NetApp volumes whose write latency over the last
15 minutes is at least 2x their normal and over 5 ms (the same rule as a slow
VM). "Normal" is the 4-week median, the baseline the VM diagnosis uses.

The collector computes, every 6 hours, each object's normal and writes it as
`sanset_baseline_write_latency_ms{kind="sg|pflex|ontap",system,id}`, and every
15 minutes each pool's runway from the Capacity page's trend line:

- `sanset_capacity_days_left{platform,array,pool}`
- `sanset_capacity_growth_bytes_per_day{...}`
- `sanset_capacity_used_ratio{...}`

All are re-emitted every 5 minutes, so Grafana alerts never see a gap. Example
Grafana alert rules (the full set is in deploy/grafana, docs/grafana.md; state series carry the 5-minute boundary of their last re-emit, so read them with `last_over_time`):

```promql
# a storage group 3x its normal (and over 5 ms) for 15 minutes
(
  max by (array, id) (avg_over_time(sanset_powermax_storage_group_write_response_time[15m]))
  / on (array, id)
  max by (array, id) (label_replace(last_over_time(sanset_baseline_write_latency_ms{kind="sg"}[30m]), "array", "$1", "system", "(.*)"))
) > 3
and on (array, id) max by (array, id) (avg_over_time(sanset_powermax_storage_group_write_response_time[15m])) > 5
# a pool full within 60 days
last_over_time(sanset_capacity_days_left[30m]) < 60
```

Until the collector's first baseline run, `/api/insights` computes the medians
itself (slower, cached one minute); the answer's `BaselineFrom` says which.

Objects with enough history (learn_days, 14) are judged against their normal
for this hour of the week instead (docs/anomaly.md): off normal when
`sanset_anomaly_score` passes anomaly_z (3) and the latency is over slow_ms.
The rest show as "learning" and keep the 4-week rule. Sudden pool growth is
in docs/capacity-surge.md.
