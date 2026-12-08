# SANset AI and feature research: verified shortlist

Verifier pass, 2026-12-08. Inputs: BRIEF.md, vendor-ai.md, commercial.md, opensource.md, ai-ops.md (about 70 ideas).
Each idea was checked against the SANset repo (docs/roadmap.md, ai.md, brief.md, changes.md, checks.md,
diagnosis.md, plus a grep of the code). I opened the key source links and checked them with WebFetch.
"Verified" means I opened the page and it says what the research says. "Partly" means the page exists, but some detail
in the research is wrong or overstated.

What the repo already has and the research did not always respect:
- `/mcp` with 24 read-only tools.
- A per-call audit log. The `sanset_ai_tool_calls_total` metric.
- Tool output is marked as data. Ask is capped at 10 tool rounds.
- Normals = the 4-week median of write latency, stored as `sanset_baseline_write_latency_ms`.
- Home shows one row per root cause.
- Morning brief.
- What-changed diff in 15 kinds.
- Check a change (the model only splits the plan into steps; it gives no verdicts).
- An app showback field in `internal/api/breakdown.go`.
- "Ignore with reason" for health checks.

Not in the repo: anomaly scoring beyond the median, syslog or events, incidents, ack or assign, advisories, config
backup, ransomware signals, simulation of moves, PVC fullness, and Ask returning tables.

---

## A. Ranked shortlist (20 merged ideas)

Effort: S = days, M = 1-2 weeks, L = more.

### 1. Investigation agent with a hypothesis tree (ticket or complaint in, evidence page out)
- **What it does:** You paste a ticket or symptom, including a past window ("payroll slow since Tuesday, worst at
  02:00"). The agent tests one hypothesis per targeted SANset or PromQL query. It saves a page with the leading
  cause, cited evidence, the causes it ruled out, and next steps.
- **Why it matters here:** "Why is it slow" judges one VM, now. This works across many objects and past windows, and
  it keeps the negative evidence. It is real AI work, not a rephrase. Gilad's rule is met.
- **Merged from:**
  - vendor #1 (canvas), #18 (scheduled digest agent);
  - ai-ops #1, #2 (precomputed context pack), N5 (complaint to evidence);
  - opensource #2 (HolmesGPT).
- **Who has it:** Cisco AI Canvas, Datadog Bits AI SRE, HolmesGPT (OSS), Grafana Assistant Investigations (cloud).
- **Verification:**
  - **Cisco:** Verified. Fault tree, "hypothesize, test, correlate, self-correct", human approves, verifies after.
  - **Datadog:** Verified. One query per hypothesis. A single summary prompt "led to a wrong root cause". Labelled
    benchmark with an LLM judge.
  - **HolmesGPT:** Verified. Apache-2, CNCF sandbox, Anthropic supported, read-only by design. Note that its K8s
    remediation toolset writes, so leave it off.
  - **PagerDuty context pack:** Verified (about 60 s down to about 10 s).
- **Effort:** M for the loop and report page. Needs past-window diagnosis.
- **Needs from Gilad:** gateway limits (tokens and concurrency) for background runs.
- **Links:**
  - https://www.cisco.com/c/en/us/products/collateral/networking/cloud-networking/resolve-dc-issues-faster-agentic-ai-operations-so.html
  - https://datadoghq.com/blog/building-bits-ai-sre/
  - https://github.com/HolmesGPT/holmesgpt

### 2. AI guardrails and an evaluation harness (number checker, sansim scenarios, replay)
- **What it does:**
  - Every number and object name in an AI answer must appear in a tool result from that run, or the answer is
    flagged.
  - sansim gets faults with a known cause. The agent is scored against them every night and per model version.
  - Stored runs can be replayed on current data.
- **Why it matters here:** The gateway model can change under SANset. Without a test, items 1, 7 and 8 cannot be
  trusted at a dark site. The audit log and the "tool output is data" rule already exist; the rest does not.
- **Merged from:** ai-ops #13, vendor #17.
- **Who has it:** Datadog (labelled incident benchmark).
- **Verification:** Verified (Datadog). The NetApp Console "read-only vs read-write modes, audit trails" is only a
  vague blog sentence. See D.
- **Effort:** M.
- **Needs from Gilad:** nothing.
- **Links:** https://datadoghq.com/blog/building-bits-ai-sre/

### 3. Topology incident grouping (one incident, not 400 alerts)
- **What it does:**
  - Grafana alerts (via webhook), off-normal events and new findings that start close together and share a path
    element become one incident. The incident names the lowest shared element and has a start, an end and a blast
    radius.
  - SANset also exports a root-cause series, so Grafana can inhibit the per-VM alerts.
- **Why it matters here:** Home groups slow VMs by cause right now. Grafana alerting still fires per series, and
  nothing has a lifecycle. The path table is the hard part, and SANset has it.
- **Merged from:** vendor #5, commercial #18, opensource #6, ai-ops #4.
- **Who has it:** Dynatrace Davis, PagerDuty, Keep (topology processor), Dell AIOps (Moogsoft), Virtana.
- **Verification:**
  - **Dynatrace:** Verified. Merges events by topology. A 90-minute merge cutoff. A 5 or about 15-minute start gap.
  - **Keep:** Verified. The topology processor groups per application. It is off by default. OSS vs EE was not
    found.
  - **Virtana "AI event intelligence":** marketing only.
- **Effort:** M. The grouping is deterministic; the LLM only names the incident.
- **Needs from Gilad:** a Grafana contact point to SANset. This is an inbound call, inside the site.
- **Links:**
  - https://docs.dynatrace.com/docs/dynatrace-intelligence/root-cause-analysis/concepts
  - https://docs.keephq.dev/overview/correlation-topology.md

### 4. Ask returns live filtered tables (and validated PromQL)
- **What it does:** The model compiles a question into the list API's own filter JSON, which code validates. SANset
  shows the real paged table, with "open as list" and "pin". For time-series questions it shows the PromQL and runs it
  through vmauth with limits.
- **Why it matters here:** The brief lists this as not built. Grounding in the metric catalogue and topology is what
  makes it work.
- **Merged from:** vendor #2, ai-ops #6, commercial #15 (saved Ask answers become reports).
- **Who has it:** Dell AI Recommendations (tables, charts, Workspaces), Pure1 Copilot.
- **Verification:**
  - **Dell Workspaces:** Verified. 12-column grid of table and chart widgets.
  - **PromCopilot:** Verified, with one correction. The 2.6% bare-prompt result is GPT-4-Turbo, not GPT-4. Full
    PromCopilot is 69.1%. Without component knowledge it is 12.2%.
- **Effort:** S-M.
- **Needs from Gilad:** nothing.
- **Links:**
  - https://arxiv.org/pdf/2503.03114v3
  - https://www.delltechnologies.com/asset/es-es/products/storage/industry-market/dell-aiops-a-detailed-review.pdf

### 5. Peer outliers and "what do the slow VMs share" (path BubbleUp)
- **What it does:**
  - **Peer outlier:** one host of 40 on a device at 5x latency points at that host, HBA or path. The same works for
    one FE port among its director peers, one SDS in a PD, or one port-channel member.
  - **Path BubbleUp:** compare the slow set with the normal set over every path attribute (array, director, ISL, FI,
    ESXi build, HBA driver or firmware, PD, OCP node). Example: "82% of slow VMs use driver X; 12% of all do".
- **Why it matters here:** It finds causes no rule names, across 36k VMs. It partly fills the missing per-path and
  DAVG data. The core needs no model; the LLM only picks follow-up checks.
- **Merged from:** opensource #1 (peer outlier), ai-ops N6.
- **Who has it:** vmanomaly Peer Outlier model (Enterprise only). Honeycomb BubbleUp (traces). For a SAN path: new.
- **Verification:**
  - **vmanomaly licence:** Verified that it needs one. I did not open the models page itself.
  - **BubbleUp for SAN:** not a product claim, nothing to verify.
- **Effort:** S-M.
- **Needs from Gilad:** HBA driver and firmware in kuparashit (this is an open CLAUDE.md question).
- **Links:** https://docs.victoriametrics.com/anomaly-detection/faq

### 6. Offline advisory, bug-scrub and end-of-life pack
- **What it does:**
  - Vendor advisories, release notes, field notices and EoS dates are imported as a signed pack, like the upgrade
    bundle.
  - The LLM turns prose conditions into structured rules (versions, features, HBA firmware), and a human confirms
    them.
  - SANset matches the rules against the versions it already polls: "6 of 24 PowerMax match DSA-x".
  - The same pack can carry HCL rows.
- **Why it matters here:** CloudIQ and Cisco notices never reach a dark site. Reading prose and turning it into a
  rule is real LLM work, and the output can be checked.
- **Merged from:** vendor #10, commercial #1, #3, ai-ops N7.
- **Who has it:** Dell AIOps Security Advisories, Runecast (Dynatrace).
- **Verification:** Verified. Dell's page says advisories are matched to "systems and versions".
- **Effort:** M.
- **Needs from Gilad:** who builds the pack on the connected side, and how often. Signed import path.
- **Links:** https://www.dell.com/en-us/infohub/articles/dell-powermax-cybersecurity

### 7. Post-change verification: did the change do what the ticket said?
- **What it does:** After a window, take the plan from Check a change (keep it with its ticket ID). The model checks
  it against the topology diff and the metrics:
  - **Partly done:** "11 of 12 LUNs moved; 00A3F still in SG_FIN_01".
  - **Unplanned:** "zone added on fabric A, not in the ticket".
  - **Regressions:** VMs back on one path, latency off normal.
- **Why it matters here:** SANset checks changes before they happen. This closes the loop afterwards. Matching free
  text to diff rows is model work. The diff itself stays code.
- **Merged from:** vendor #8, ai-ops N2.
- **Who has it:** Cisco AI Canvas (verifies its own fix), ND delta analysis. Ticket vs diff: new.
- **Verification:** Partly. The Cisco part is verified. I did not open the ND delta analysis page.
- **Effort:** S-M.
- **Needs from Gilad:** nothing.
- **Links:**
  https://www.cisco.com/c/en/us/products/collateral/networking/cloud-networking/resolve-dc-issues-faster-agentic-ai-operations-so.html

### 8. Incident memory, team knowledge capture and runbook drafts
- **What it does:**
  - Each closed investigation becomes a record with a structural signature (cause code, path roles, metric shape)
    and what fixed it. New investigations get the nearest past ones.
  - A Claude Code skill offers "remember this" at the end of a session. It writes to SANset's own notes store only.
  - Confirmed patterns become runbook drafts in git.
- **Why it matters here:** Knowledge stays on site and grows from the team's work. It also gives a real shift
  handover.
- **Merged from:** ai-ops #3, #10, N12; vendor #15 (past incidents as corpus).
- **Who has it:** PagerDuty (recollections promoted to versioned playbooks), Azure SRE Agent, Cleric.
- **Verification:**
  - **PagerDuty promotion:** Verified.
  - **Azure, Cleric, RCACopilot:** not checked.
- **Effort:** M.
- **Needs from Gilad:** OK for SANset to keep its own writable notes store, with backup.
- **Links:** https://www.pagerduty.com/eng/context-over-cleverness-building-pagerdutys-sre-agent/

### 9. Event and log store: ONTAP EMS now, then syslog into VictoriaLogs (sense codes, new patterns)
- **9a. Harvest EMS collector (quick win):** Turn on Harvest's EMS poller, unchanged binary. It has 60+ default events
  with bookend resolution (`LUN.offline` cleared by `LUN.online`). Show them on the timeline and as ONTAP diagnosis
  evidence.
- **9b. Syslog store:**
  - MDS, ESXi vmkernel/vobd, UCS FI and PowerFlex push syslog to VictoriaLogs, filtered to storage tags.
  - Unisphere alerts and vCenter events are pulled.
  - Results show as markers on the timeline and as evidence in "Why is it slow".
- **9c. Built on 9b:**
  - Per-device × host × path SCSI sense-code counts (QUEUE FULL, aborts), which is the missing per-path error data.
  - Drain templates. Only new or spiking templates go to the LLM, once a day.
- **Why it matters here:** SANset has metrics and topology but no event stream. Syslog is push, so it puts zero load
  on the sources. It also covers the "not built" MDS port-monitor trips.
- **Merged from:** commercial #17, opensource #3, #4, #5, #9, ai-ops #8.
- **Verification:**
  - **Harvest EMS:** Verified. 60+ events, `resolve_when_ems`, and a warning that short intervals load ONTAP.
  - **VictoriaLogs syslog:** Verified. RFC3164/5424 over TCP/UDP, TLS on TCP, stream fields per listener.
- **Effort:** S for 9a. M for 9b. M for 9c.
- **Needs from Gilad:**
  - 9b: syslog forwarding on ESXi, MDS, FI and PowerFlex. These are other teams' settings, or SANset can take a copy
    from the SIEM.
  - 9b: one more pod (VictoriaLogs).
  - 9a: the Harvest config change.
- **Links:**
  - https://netapp.github.io/harvest/configure-ems
  - https://docs.victoriametrics.com/victorialogs/data-ingestion/syslog/

### 10. Contention attribution and "what moved first" for one slowdown
- **What it does:**
  - First it decides self-inflicted (own IOPS or I/O size rose) vs contention.
  - It ranks up to 5 objects whose activity correlates with the victim's latency in that window, drawn from every
    shared element on the path (HBA, FI uplink, ISL, FE port, director, pool, SRDF group).
  - It orders them by change-point time and hop distance.
- **Why it matters here:** The noisy-neighbours page is static, per FE port or pool. This works per incident, across
  layers and over time. No LLM is needed.
- **Merged from:** vendor #3, ai-ops #5.
- **Who has it:** Dell AIOps performance impact (Best Match / Most Active), DII Shared Resources Under Stress, HPE
  InfoSight "bully VMs".
- **Verification:** Partly.
  - **Dell Best Match:** It exists, but the Dell PDF describes it for **Unity XT pools, on IOPS and bandwidth charts,
    not latency**.
  - **HPE bully VMs:** Verified.
  - **RCAEval:** a 2026 paper shows a simple max-deviation heuristic is the strongest **cross-system**, 0.797 Avg@5.
    In-distribution it is not the strongest.
- **Effort:** M.
- **Needs from Gilad:** nothing.
- **Links:**
  - https://www.delltechnologies.com/asset/es-es/products/storage/industry-market/dell-aiops-a-detailed-review.pdf
  - https://arxiv.org/pdf/2609.27069

### 11. Better anomaly detection: seasonal normals, two-stage test, score series, weekly overlay
- **What it does:**
  - Replace the flat 4-week median with hour-of-week normals.
  - Flag an anomaly only when the Z-score is past about 3 **and** the value is outside an EWMA band **and** above an
    absolute floor.
  - Show "learning" until there is enough history.
  - Write `sanset_anomaly_score` to VictoriaMetrics so Grafana can alert on it.
  - Charts get a band and a "same time, last 5 weeks" overlay. Add an anomalies-by-owner table.
- **Why it matters here:** The normals today cover write latency only, with no seasonality. Backup windows and
  month-end cause false off-normals at 1M series.
- **Merged from:** vendor #4, opensource #1 (score series), ai-ops #7 (hour-of-week baseline first).
- **Who has it:** Hitachi VSP 360, DII anomaly monitors, Unisphere anomaly detection, vmanomaly.
- **Verification:**
  - **Hitachi:** Verified. Welford, Z ±3, 14-365 days learning, cache write-pending covered, top 5 related resources.
    The EWMA is named only in the paper's summary.
  - **DII:** Verified. Weighted weeks, low/medium/high, ignore floor, 1-week learning, 5-week trend.
  - **Unisphere:** Verified. 15-day seasonality, off by default.
- **Effort:** S-M.
- **Needs from Gilad:** nothing.
- **Links:**
  - https://www.hitachivantara.com/content/dam/hvac/pdfs/white-paper/vsp-360-ai-powered-anomaly-detection.pdf
  - https://docs.netapp.com/us-en/data-infrastructure-insights/concept_anomaly_detection.html

### 12. Application and owner inference across naming schemes
- **What it does:**
  - The model proposes application entities that tie together SG names, VM names, datastores, ONTAP volumes, OCP
    namespaces and vCenter folders. It uses names plus shared-path evidence, gives a confidence, and the team confirms
    in bulk.
  - Confirmed mappings become annotations. Impact, capacity and reports then speak in applications.
- **Why it matters here:** The roadmap's only open question to Gilad is the "real storage group naming pattern". DII
  users expect annotations. Fuzzy matching across five naming schemes is real LLM work.
- **Merged from:** ai-ops N4, commercial #6.
- **Who has it:** DII annotations (manual and rule-based). Inference: new.
- **Verification:** Not verified (link not opened). New idea, nothing to check.
- **Effort:** M.
- **Needs from Gilad:** the DII annotation export, if one exists, as seed data.
- **Links:** none confirmed.

### 13. Natural-language alert authoring with a backtest, and a monthly alert-noise review
- **What it does:**
  - "Alert me when SRDF/S lag stays over 2 s for 10 min outside backup hours" becomes MetricsQL plus Grafana rule
    YAML.
  - vmalert `-replay` shows "would have fired 4 times in 30 days", with links. The human commits the rule.
  - Monthly, the model reviews alert history: flapping, never fired, below normal. Each proposal is replay-checked
    first.
- **Why it matters here:** It writes and tests new rules, which is real work. vmalert is already in the stack, and
  nothing is written to Grafana.
- **Merged from:** vendor #12, opensource #7.
- **Who has it:** Nobody backtests NL rules. This is new.
- **Verification:** Verified. vmalert replay, `-replay.timeFrom/-replay.timeTo`, retroactive alerting rules.
- **Effort:** S-M.
- **Needs from Gilad:** nothing.
- **Links:** https://victoriametrics.com/blog/rules-replay

### 14. ESXi multipath best-practice checks (PSP, RR IOPS limit, SATP, queue depth)
- **What it does:** New health checks and diagnosis codes:
  - not Round Robin on PowerMax, PowerFlex or ONTAP;
  - RR IOPS limit still 1000;
  - wrong SATP or queue depth;
  - unequal path counts in a cluster.
- **Why it matters here:** "Slow VM, array fine" is a classic case, and SANset cannot see it today. It is not AI, but
  it gives high value per effort.
- **Merged from:** commercial #2.
- **Who has it:** Runecast, Aria compliance.
- **Verification:** Verified. Dell KB recommends `VMW_PSP_RR` with IOPS=1 (the PowerMax example). The KB does not
  cover PowerFlex.
- **Effort:** S once the data exists, M if kuparashit must grow.
- **Needs from Gilad:** whether kuparashit exports PSP, IOPS limit and per-path state. This is an open CLAUDE.md
  question.
- **Links:**
  https://www.dell.com/support/kbdoc/en-us/000207080/recommended-native-multipathing-round-robin-datastore-performance-settings-on-dell-storage-arrays

### 15. More read-only MCP servers for the team, and SANset recipes as MCP prompts
- **What it does:**
  - Add to the team's Claude Code:
    - `mcp-victoriametrics` (ad hoc PromQL through vmauth);
    - `mcp-grafana --disable-write --enabled-tools=...`;
    - kubernetes-mcp-server `--read-only`.
  - Publish "slow application", "before a fabric window", "array upgrade readiness" and "month-end capacity" as MCP
    prompts on `/mcp`.
- **Why it matters here:** It is cheap and immediate. Today the team cannot ask raw time-series questions.
- **Merged from:** ai-ops #11, #12, opensource #8.
- **Who has it:** DII MCP (preview, read-only, 6 recipes, windows of 30 days or less), Nexus Dashboard 4.3.1 MCP
  (read-only, RBAC).
- **Verification:**
  - **DII MCP, ND MCP, mcp-grafana flags:** Verified.
  - **ONTAP MCP:** Correction to ai-ops. It is GA and has CRUD write tools, **but it has a `--read-only` mode**. If the
    team adds it, use that mode with a read-only ONTAP role.
  - **Telemetry:** not checked for mcp-grafana or the VictoriaMetrics MCP.
- **Effort:** S.
- **Needs from Gilad:** mirror the images to the internal registry, and check they make no outbound calls.
- **Links:**
  - https://docs.netapp.com/us-en/data-infrastructure-insights/mcp_overview.html
  - https://raw.githubusercontent.com/grafana/mcp-grafana/HEAD/README.md
  - https://community.netapp.com/t5/Tech-ONTAP-Blogs/ONTAP-MCP-Goes-GA-Full-Stack-AI-for-NAS-SAN-amp-NVMe-oF/ba-p/467044

### 16. Bad-change detector (Gandalf vote and veto) for firmware campaigns
- **What it does:** For each rollout in What-changed (NX-OS, PowerMax code, PowerFlex, ESXi build, HBA driver), it
  counts faults on the objects after the change (votes) and before it (vetoes). Example: "hosts on the new ESXi build
  have 3x the path flaps". The LLM writes the stop/continue note.
- **Why it matters here:** Upgrades roll over 24 arrays, 12 switches, 20 PowerFlex and 2,540 hosts. The statistics
  are cheap.
- **Merged from:** ai-ops #9.
- **Who has it:** Microsoft Azure Gandalf.
- **Verification:** Verified. Vote/veto, 92.4% precision, 100% recall on data-plane rollouts, about 5 min decisions.
- **Effort:** M. Version changes are already in the versions poll. The What-changed kinds do not yet include
  firmware, so add a kind.
- **Needs from Gilad:** nothing.
- **Links:** https://web.eecs.umich.edu/~ryanph/paper/gandalf-nsdi20.pdf

### 17. Plan gaps and quiet windows for Check a change (and upgrade campaigns)
- **What it does:**
  - After the deterministic verdicts, the model looks for what is **missing** between steps:
    - no wait for fabric A re-login before fabric B;
    - no rollback;
    - an SDS reboot while the PD is still rebuilding;
    - another change on the same array.
    - Each finding is backed by a SANset tool call.
  - SANset suggests the quietest window from hour-of-week normals on the surviving paths.
  - The same loop can schedule a whole upgrade campaign.
- **Why it matters here:** It adds findings the rules do not produce. It does not repeat verdicts, so it is not the
  rejected Explain button.
- **Merged from:** ai-ops N3, N8, N11 (combinations of latent risks), commercial #21.
- **Who has it:** Hitachi Ops Center Analyzer ("evaluates a proposed change before it is implemented"). Gap-finding:
  new.
- **Verification:** Not verified (Hitachi brochure not opened). The rest is new.
- **Effort:** M. The quiet window alone is S once item 11 exists.
- **Needs from Gilad:** nothing.
- **Links:** none confirmed.

### 18. Workload simulation and placement
- **What it does:**
  - Pick SGs, volumes or VMs. Scale them, clone them, or move them to array or pool X.
  - See projected pool runway, FE and director busy, write-pending headroom, ISL load on both fabrics and SRDF link
    load, with a star map per array.
  - The same model ranks where a new LUN should go.
- **Why it matters here:** There are 24 PowerMax, 18 ONTAP and 20 PowerFlex systems, plus refreshes. All inputs are
  stored. The model is linear, so it is explainable.
- **Merged from:** vendor #6, #7; commercial #9, #10.
- **Who has it:** Pure1 Meta workload simulation, Turbonomic plans, Aria what-if.
- **Verification:** Verified (Pure1). Scale ×0.5-2, clone or migrate to target arrays, star map, 1-12 month horizon.
- **Effort:** M for "move SG A to B" only, L for everything.
- **Needs from Gilad:** nothing.
- **Links:** https://blog.everpuredata.com/products/pure1-meta-workload-simulations/

### 19. Ransomware / encryption signal from block storage
- **What it does:**
  - Learn each PowerMax SG's normal reducible / unreducible data share and alert on a jump.
  - Read ONTAP ARP/AI state per SAN volume (evaluation vs `Active_suitable_workload`), plus ARP EMS events (via 9a).
  - Show coverage gaps.
- **Why it matters here:** A dark site has no CloudIQ. It is read-only and uses data SANset is near already.
- **Merged from:** vendor #9.
- **Who has it:** Dell AIOps Ransomware Incidents (per SG, 2-week learning, **Beta**), NetApp ARP/AI, IBM FCM threat
  detection.
- **Verification:** Partly.
  - **ARP/AI for SAN FlexVol from 9.17.1:** Verified, with a 2-4 week evaluation.
  - **Dell per-SG reducible learning:** Verified.
  - **Unisphere per-SG fields:** The "Reducible DRR" and "Unreducible Data" values exist in Unisphere per SG/SRP, but
    **the REST field names were not found**. Probe first.
  - **Site ONTAP version:** It may be below 9.17.1. SANset supports 9.12.1+.
- **Effort:** M.
- **Needs from Gilad:** the ONTAP versions on site, and whether ARP is licensed and enabled.
- **Links:**
  - https://docs.netapp.com/us-en/ontap/anti-ransomware/learn-about-arpai.html
  - https://www.dell.com/support/kbdoc/000257400
  - https://www.dell.com/en-us/infohub/articles/dell-powermax-cybersecurity

### 20. Capacity surge with attribution, and PVC fullness
- **What it does:**
  - Each hour, flag a sudden pool or SRP surge and attribute it: "+9 TB in 3 h, 80% from 4 PVCs in ns `etl`".
  - Add time-to-full buckets.
  - Join `kubelet_volume_stats_*` from each OpenShift Prometheus with the array volume. This catches "PVC 97% full,
    array 20%" (an app problem) and "PVC 5% used, 2 TiB" (reclaim).
- **Why it matters here:** The runway forecast is daily and trend-based, and the array never sees fullness inside the
  filesystem. No LLM is needed.
- **Merged from:** vendor #13, opensource #10.
- **Who has it:** Dell AIOps (hourly capacity anomaly check), DII (K8s namespaces running out of space).
- **Verification:**
  - **Dell hourly capacity anomaly check:** Verified.
  - **kubelet metrics:** standard. The K8s doc link was not opened.
- **Effort:** S.
- **Needs from Gilad:** a read-only token for each cluster's Thanos querier.
- **Links:**
  https://www.delltechnologies.com/asset/es-es/products/storage/industry-market/dell-aiops-a-detailed-review.pdf

### Runners-up (good, not AI, do when there is room)
These are real gaps the repo confirms. They are lower priority for an AI push.
- **Findings lifecycle:** ack, assign, snooze, maintenance windows (commercial #4). Plus a ticket draft by the LLM
  (commercial #5).
- **MDS config backup and diff:** golden config and fabric-twin compare, with LLM diff review (commercial #11, opensource
  #12). Plus who-changed-it from the MDS accounting log and the Unisphere audit log (commercial #12). Probe whether the
  read-only role can read these.
- **Expiry tracker:** source TLS certificate expiry (`NotAfter` is free during the handshake), licences and contracts
  (commercial #14).
- **Estate XLSX export:** with a Live-Optics-style performance profile (commercial #16).
- **Protection coverage gaps:** what has no SRDF, SnapMirror, snapshot policy or Velero (opensource #14).
- **VM snapshots and orphaned VMDKs:** from Aria (commercial #20).
- **Source schema drift sentinel:** new, missing or re-unit fields after an upgrade (ai-ops N10).

---

## B. How vendors put AI into their products (verified lines only)

**NetApp DII**
- An AI Assistant chat opens from an owl icon. An Owner or Admin must accept the terms first. Its example prompts are
  look-ups ("pools with highest utilization", "alert counts last hour"), and it says to "verify with human
  oversight". It is SaaS.
- The DII MCP server is a **Preview** and **read-only**. It has 6 named recipes (storage health, capacity risk,
  troubleshoot performance and others) and windows of 30 days or less.
- Anomaly monitors use weighted past weeks, low/medium/high sensitivity, an ignore floor, 1-week learning and a
  5-week trend overlay.

**NetApp Console and ONTAP**
- Console "autonomous operations" has an open MCP server, BYO LLM and a local deployment for air-gapped sites. The
  read-only/read-write modes and audit trails are mentioned only as general principles.
- The ONTAP MCP is **GA**. It has write CRUD (LUNs, igroups, SVMs, snapshot policies) **and a `--read-only` mode**.
- ARP/AI covers SAN FlexVol from 9.17.1, with a 2-4 week evaluation.

**Dell (APEX AIOps / CloudIQ, Unisphere)**
- The Sept 2026 review doc (H15691.13) revision row says "**Removed AIOps Assistant / Added AI Recommendations**".
  This is verified. The assistant (Oct 2025 blog) had 133k docs, "@" mentions and Powers modes.
- Workspaces use a 12-column widget grid.
- An hourly capacity anomaly check.
- Best Match lists up to 5 correlated objects (Unity XT pools, IOPS and bandwidth).
- Ransomware Incidents learn reducible data per SG (Beta).
- Advisories are matched to systems and versions.
- Unisphere on-box anomaly detection uses 15-day seasonality and is off by default.

**Pure Storage (Everpure)**
- Pure1 Meta workload simulation: scale, clone or migrate volumes, with a star map 1-12 months ahead. It is old,
  proven ML.
- Copilot plus customer-run MCP servers plus Workflow Orchestration. Example workflow: a "Daily Fleet Health Check"
  posted to Slack. MCP access goes "via your account team".

**HPE**
- InfoSight cross-stack: bully VMs, ranked recommendations, a treemap and a Sankey (array → datastore → host). Colour
  shows **CPU contention**, not storage contention.
- GreenLake Intelligence / Copilot: agentic, with a Copilot beta in Q3 2025. MCP servers built into the X10000 were
  in preview.

**Cisco**
- Nexus Dashboard 4.3.1 MCP: "read only by design", RBAC per user. Tools cover fabric summary, anomalies, root cause,
  congestion and topology.
- AI Canvas: an agent with an exposed fault tree that "hypothesizes, tests, correlates, self-corrects". A human
  approves the fix, and it verifies stabilisation afterwards. It uses the Deep Network Model.

**Broadcom (SANnav / Autonomous SAN)**
- IO Insight baselines and Automatic Flow Learning (self-learning).
- Traffic Optimizer, slow-drain quarantine and port fencing (self-healing). These write to the fabric.

**Virtana**
- A Dec 2025 release lists an MCP server, a system dependency graph and AI event intelligence. "Up to 95% faster RCA"
  has no stated method.

**IBM**
- An open-source Storage Insights MCP server (FastMCP) for FlashSystem and DS8K.
- FlashSystem.ai: agents as "co-administrators" that explain their reasoning, move workloads and auto-assemble audit
  evidence. These are vendor claims.

**Hitachi**
- VSP 360 anomaly detection is the most open method published:
  - Welford running stats, Z ±3 plus an EWMA-adjusted range;
  - 14-365 day learning;
  - covers cache write-pending;
  - top 5 related resources (up to 10).

**What SANset should copy**
- Statistical baselines with a floor and a learning state (Hitachi, DII).
- Evidence-first agents with a fault tree and ruled-out list (Cisco, Datadog).
- Recipes as MCP prompts (DII).
- Read-only MCP by design (ND, DII).
- Workflow output (a table, a plan, a report) rather than chat (Dell's switch).
- Simulation (Pure).

**What SANset should avoid**
- A chat that answers "top N", which list pages already do (Dell dropped its chat).
- Anything that applies fixes (Broadcom self-healing, Cisco/Pure/IBM agents acting).
- Cloud backends (DII, CloudIQ, Pure1, Grafana Assistant).
- Unbacked "95% faster" claims.

---

## C. Rejected ideas

| Idea (file) | Reason |
|---|---|
| Grafana Assistant, Grafana ML, Sift (opensource) | Cloud only: self-managed still sends prompts to Grafana Cloud (verified). |
| Grafana OnCall OSS (opensource) | Maintenance mode 2025-03-11, archived 2026-03-24 (verified). |
| vmanomaly as a product (opensource #1) | Needs an Enterprise licence (verified). Copy the ideas in Go instead (items 5, 11). |
| Grafana LLM app (opensource) | OpenAI-compatible API only, and its features are the rephrase kind Gilad rejected. |
| K8sGPT (opensource #18) | Rule findings plus LLM wording: the rejected "Explain" pattern. |
| ONTAP MCP in write mode (ai-ops) | Writes to sources. Read-only mode is fine (item 15). |
| Broadcom self-healing, Cisco/Dell/IBM/Pure agents that act (vendor) | Write to sources. Brocade only anyway. |
| DII Storage Workload Security (vendor) | NAS user behaviour. The estate is block SAN. |
| Time-series foundation model pod: Chronos-2, Toto, TimesFM 2.5 (ai-ops #7) | Deferred, not rejected. Licences are Apache-2 (verified), but it needs a Python/torch pod. Build the hour-of-week baseline first (item 11); add the pod only if a backtest shows a clear win. Moirai 2.0 (CC BY-NC) and TimesFM 3.0 weights: avoid. |
| Contention treemap and Sankey (vendor #14) | UI only. The heatmap exists. HPE's version colours CPU contention, so the claimed storage use is a stretch. Low value. |
| Local docs/KB RAG (vendor #15) | Doc licensing for mirroring is unclear. The useful part (past incidents) is in item 8. |
| Audit evidence pack (vendor #16) | Only if auditors ask. All the parts are already in reports. |
| Chargeback rate card (commercial #8, opensource #15) | Not AI. A showback base already exists in breakdown.go. A config price table is a small later add. |
| SLOs and error budgets (commercial #7, opensource #16) | Useful later. Needs tier annotations (item 12) first. Not AI. |
| Report catalog with SMTP (commercial #15) | Saved Ask tables (item 4) cover most of it. SMTP is an outbound call that needs approval. |
| Security posture, NIST (commercial #13) | Aria compliance packs cover vSphere. Switch config needs the config backup runner-up first. |
| VMID per-VM flow metrics (commercial #19) | Needs VMID enabled on hosts. Outside SANset's control. Probe first. |
| NetBox drift (opensource #13) | Only if a NetBox exists. Unknown. |
| Dell CSM Observability reuse (opensource #11) | Conditional on CSM being installed. Worth one question to Gilad about double polling. |
| Community check lists: mds_traffic_monitor, ucs-exporter (opensource #17) | Not features. Mine them for new health checks (port-channel imbalance, FI port licence grace). |
| Rule forge (ai-ops N1) | Good later. Needs items 2, 8 and history first. L. |
| Support-case pack with redaction (ai-ops N9) | Needs the security team's rules for what may leave. Risky if the redaction misses. |
| Silent-risk sweep (ai-ops N11) | Duplicates the morning brief plus item 17. Merged there. |
| Separate scheduled digest agent (vendor #18) | Merged into item 1 (run at 07:00 on top incidents). |
| A chat that answers "top N by metric" (all) | List pages already do this. Dell removed its chat. |

---

## D. Claims I could not verify (or found wrong)

**Wrong or overstated**
- **PromCopilot "GPT-4 2.6%":** the baseline is GPT-4-**Turbo**. The 2.6%, 69.1% and 12.2% numbers are right.
- **RCAEval max-deviation heuristic:** "strongest baseline" holds only cross-system. In-distribution, learned models
  score higher (0.86-0.92).
- **Dell "Best Match up to 5 correlated objects":** the PDF describes it for Unity XT pools on IOPS and bandwidth
  charts, not latency or PowerMax.
- **HPE treemap and Sankey:** coloured by CPU contention, not storage contention.
- **ONTAP MCP "writes, do not use" (ai-ops):** incomplete. It has a `--read-only` mode.
- **PagerDuty "missing runbook main reason":** the page names a missing runbook **or** a missing integration, unranked.
- **Hitachi "two-stage Z-score AND EWMA":** Z ±3 and range validation are in the body. EWMA is named only in the
  summary.
- **Unisphere anomaly detection:** it is off by default, but the research's menu path differs from the KB (Settings >
  Performance - Anomaly detection).

**Not verified (no source found, or link not opened)**
- Unisphere REST field names for per-SG reducible or unreducible data. The UI values exist; the REST fields need the
  probe.
- Harvest MCP: the version that introduced it ("25.11+"), and whether it is strictly read-only. The doc implies
  query-only.
- NetApp Console read-only/read-write modes and audit trails as actual product features (the blog is vague).
- NDFC "SAN Insights does not use the newer AI features".
- Dell Incident Management coming from Moogsoft (link not opened).
- Chronos-2 "15k series in about 75 s on CPU".
- Moirai 2.0 licence and IBM TTM details.
- Virtana "up to 95% faster RCA" (vendor-reported, no method). IBM FlashSystem.ai "half the audit time" (vendor claim).
- Azure SRE Agent memory, Cleric, RCACopilot micro-F1 0.766, ITBench, Resolve (links not opened).
- Keep topology correlation: OSS vs Enterprise.
- HolmesGPT, mcp-grafana, mcp-victoriametrics: whether they make any default telemetry or outbound calls. Check
  before mirroring.
- MDS `show accounting log` readable by a network-operator role on NX-OS 8.4-9.4. Unisphere audit log endpoint.
- ND Insights delta and pre-change analysis whitepaper (not opened). Hitachi Analyzer "evaluate change before"
  (brochure not opened).
- Site-specific: kuparashit PSP, IOPS, driver and per-path fields; ONTAP versions (≥9.17.1 for ARP SAN); syslog
  ownership; CSM installed or not.
