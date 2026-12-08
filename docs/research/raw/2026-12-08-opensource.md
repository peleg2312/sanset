# Open-source tools and the Grafana / VictoriaMetrics / Prometheus / Kubernetes-storage ecosystem

Research for SANset (air-gapped, read-only). Scope: what an offline site can run as-is, or borrow ideas from.
Date: 2026-12-08.

## First: what is NOT usable at this site (so nobody plans on it)

| Thing | Why not | Source |
|---|---|---|
| Grafana Assistant (incl. "on-prem" since Apr 2026) | Self-managed Grafana must connect to a Grafana Cloud stack. Prompts and query context go to Grafana Cloud. No air-gap mode. | https://grafana.com/whats-new/2026-04-21-grafana-assistant-becomes-available-on-prem/ , https://grafana.com/docs/grafana-cloud/machine-learning/assistant/get-started/self-managed/ |
| Grafana ML (forecasting, outlier detection, dynamic alerting) and Sift | Grafana Cloud features. The OSS forecast guide only offers `predict_linear`. | https://grafana.com/docs/plugins/grafana-ml-app/latest/intro/ , https://grafana.com/docs/grafana/latest/alerting/guides/alerting-on-forecasts/ |
| Grafana OnCall OSS | Maintenance mode since 2025-03-11, archived 2026-03-24. Do not build on it. | https://grafana.com/blog/grafana-oncall-maintenance-mode/ |
| VictoriaMetrics vmanomaly | Works offline, but needs an **Enterprise licence**. Worth it only if they already pay for VM Enterprise. Its ideas are easy to copy (see idea 1). | https://docs.victoriametrics.com/anomaly-detection/faq |
| Grafana LLM app (`grafana-llm-app`) | OSS, but it speaks OpenAI-compatible APIs only. It works only if the internal gateway has an OpenAI-compatible endpoint, for example a LiteLLM proxy in front of Claude. Its features are panel explain and incident summaries: the "rephrase" type of AI that Gilad turned down. Low value. | https://grafana.com/grafana/plugins/grafana-llm-app/ |

What the site *can* run offline: VictoriaLogs (Apache-2), vmalert (incl. replay), the VictoriaMetrics/VictoriaLogs MCP servers
(Apache-2), HolmesGPT (Apache-2, CNCF sandbox), Keep (self-hosted, air-gap documented), K8sGPT (local backends),
Oxidized, NetBox, Harvest EMS collector, Dell CSM Observability, kube-state-metrics/kubelet stats from OpenShift's own Prometheus.

---

## Ideas

### 1. Anomaly-score series with peer-group outliers (copy the vmanomaly model set, in Go)
- **What:** vmanomaly writes a continuous `anomaly_score` series (about 0-1 normal, >1 anomalous) plus `yhat/yhat_lower/yhat_upper`
  back into VictoriaMetrics with the input labels kept. Alerts become `anomaly_score > 1` in vmalert/Grafana. Models: online MAD,
  online z-score, "temporal envelope" (seasonality, holidays), seasonal quantile, multivariate envelope, and a **Peer Outlier** model
  that flags one member of a group of similar things. Alerts carry an `investigation_url` annotation that opens the right view.
- **Different from what SANset has:** SANset stores "normals" and flags off-normal. This adds (a) a score written as a metric,
  so Grafana alerting and dashboards can use it, (b) online models that update every cycle without retraining, and
  (c) **peer comparison**. A PowerMax device seen by 40 ESXi hosts, where 1 host shows 5x latency, points at the host, HBA or path,
  not the array. The same works for one FE port among its director peers, one SDS among a PD, or one ISL in a port-channel.
- **Fit:** Strong. All data is already in VM. Peer groups come from the SANset path table (same device, same FE director,
  same PD, same port-channel). No licence needed if built in Go. Keep it to roughly 50k key series (not all 1M).
- **Sources:** https://docs.victoriametrics.com/anomaly-detection/faq , https://docs.victoriametrics.com/anomaly-detection/components/models ,
  https://docs.victoriametrics.com/guides/guide-vmanomaly-vmalert.html
- **Effort:** M

### 2. Agentic alert investigation on the on-site Claude (HolmesGPT pattern, or HolmesGPT itself)
- **What:** HolmesGPT (CNCF sandbox, Apache-2, from Robusta) takes a firing alert and runs an agent loop. It calls read-only
  "toolsets" (Prometheus, Kubernetes, Grafana, any REST API, MCP servers), collects evidence and writes a root-cause report.
  It supports Anthropic models, custom toolsets and runbooks, and is read-only by design.
- **For SANset:** a Grafana contact point (webhook) → SANset → agent run with tools: SANset MCP (path, diagnosis, impact),
  VM PromQL, VictoriaLogs (idea 3), OpenShift API read-only. Output: a short report attached to the alert/incident with the
  **queries it ran as evidence**, a ranked cause list and the affected VMs/owners. This is "AI does work": it chains 10-30 queries
  an engineer would run by hand, unlike the rejected "Explain" button.
- **Fit:** Strong. The LLM and the read-only MCP servers already exist. Rate-limit runs (one per alert group, cached) so sources
  are not hammered. HolmesGPT can run as-is pointed at the gateway (supports Anthropic; LiteLLM-style config). Or
  re-implement the loop inside SANset to keep one binary.
- **Sources:** https://github.com/HolmesGPT/holmesgpt , https://www.cncf.io/blog/2026/04/21/auto-diagnosing-kubernetes-alerts-with-holmesgpt-and-cncf-tools/
- **Effort:** M (using HolmesGPT plus a SANset toolset), L (native)

### 3. Event and log store: VictoriaLogs for MDS syslog, ESXi vmkernel, Unisphere alerts, vCenter events, OCP events
- **What:** VictoriaLogs (OSS) takes syslog RFC3164/5424 over TCP/UDP/TLS natively, with per-listener stream fields
  and compression. LogsQL has `stats` pipes, so log lines can be turned into counts. There is a Grafana datasource plugin.
  Grafana Alloy (OSS) can sit in front as a relay and filter.
- **For SANset:** sources **push** syslog, which costs them nothing (it fits the "light on sources" rule). Keep only storage-relevant
  facilities: MDS (link up/down, FPIN, port-monitor, zone changes, `%PORT-5-IF_DOWN_*`), ESXi vmkernel/vobd (APD/PDL, path state,
  SCSI sense codes `H:0x.. D:0x.. P:0x..`, "lost access to volume"), UCS FI faults, PowerFlex MDM events, and the Unisphere alert
  log by pull. Show them as markers on the What-changed timeline and as evidence in "Why is it slow".
- **Fit:** Strong, and it fills a gap: SANset has metrics and topology but no event stream. Sizing: 2,540 ESXi can be very chatty,
  so filter at Alloy/rsyslog to storage tags only. Retention 30-90 days. Single node, 1 more pod.
- **Sources:** https://docs.victoriametrics.com/victorialogs/data-ingestion/syslog/ , https://docs.victoriametrics.com/victorialogs/logsql/ ,
  https://grafana.com/grafana/plugins/victoriametrics-logs-datasource/
- **Effort:** M (ingest + timeline markers), L (with parsing per vendor)

### 4. ESXi SCSI sense-code analytics per device (from idea 3's vmkernel logs)
- **What:** Parse vmkernel `NMP`/`ScsiDeviceIO` lines into a per-`naa` × host × path counter of sense codes (busy, queue full,
  unit attention, check conditions, aborts, resets). No tool in this list does this per device across a fleet. vROps/Aria only
  shows latency, and esxtop shows ABRTS/RESETS on one host at a time.
- **Why it matters:** this is per-path *error* evidence, which the brief lists as missing (no per-path I/O in Aria, no DAVG/KAVG).
  QUEUE FULL from one PowerMax FE port, or aborts on one fabric, show up here before latency does.
- **Fit:** Needs ESXi syslog forwarding (a host setting the VMware team owns, read-only for SANset). Map naa → SANset device via path table.
- **Sources:** https://knowledge.broadcom.com/external/article/344099/using-esxtop-to-identify-storage-perform.html (esxtop storage counters,
  what ABRTS/RESETS mean), VictoriaLogs syslog above.
- **Effort:** M

### 5. "New log pattern since yesterday" with LLM labelling
- **What:** Group log lines into templates (Drain-style: replace numbers/WWNs/naa IDs with placeholders), keep a store of
  known templates, and every morning pass only **new or 10x-spiking templates** to the LLM. The LLM classifies them
  (benign / degradation / config change / hardware) and links them to SANset objects. Output goes in the morning brief.
- **Different from existing morning brief:** that summarises metric and topology changes. This finds unknown unknowns in logs,
  a task where the LLM does real reading work over thousands of lines and humans would not.
- **Fit:** Needs idea 3. VictoriaLogs `stats by (_stream)` + a Go Drain implementation. LLM calls: ~1/day with a few hundred patterns.
- **Sources:** https://docs.victoriametrics.com/victorialogs/logsql/
- **Effort:** M

### 6. Topology-aware alert grouping and suppression (Keep topology correlation + Alertmanager inhibition, driven by SANset paths)
- **What:** Keep (open-source AIOps; self-hosted, air-gap documented, LLM backends include Anthropic and Ollama) has a
  Topology Processor that folds alerts on services of one application into one incident. Alertmanager/Grafana inhibition rules
  mute alerts that share labels with a firing "cause" alert.
- **For SANset:** SANset already knows the dependency graph. Two options: (a) export `sanset_dependency_info{vm,host,mds_port,array_port,sg,...}`
  so Grafana alert rules can carry upstream labels and inhibition can use `equal: [mds_port]`; (b) a small correlator endpoint:
  the Grafana webhook sends all firing alerts, SANset groups them by **lowest shared component** in the path table and returns
  one incident ("MDS-A1 fc1/12 down → 312 VM latency alerts, 4 owners"). Option (b) can then call the agent from idea 2 once per incident, not per alert.
- **Fit:** Strong. Grafana alerting is the site's alert path. Keep is optional; the logic is small inside SANset.
- **Sources:** https://docs.keephq.dev/overview/correlation-topology.md , https://raw.githubusercontent.com/keephq/keep/HEAD/README.md ,
  https://grafana.com/docs/grafana/latest/alerting/configure-notifications/inhibition-rules/
- **Effort:** M

### 7. Rule backtesting with vmalert replay, plus an LLM alert-noise review
- **What:** vmalert `-replay.timeFrom/-replay.timeTo` evaluates rules over past data through `/query_range` and writes the results.
  Use it to (a) backfill new recording rules so dashboards have history from day 1, and (b) answer "would this rule have fired in
  the last 90 days, how often, and on what". It runs offline as a one-shot job. Grafana alerting keeps doing the live alerting.
- **AI part:** a monthly job gives the LLM the alert state history (the `ALERTS` series or Grafana state history) and the
  replay results. It proposes concrete changes (flapping, never fired, always firing, duplicates, thresholds below normal), and
  each proposal is **checked by replay before it is shown**. That is real work, not rephrasing.
- **Fit:** Strong. VM and vmalert are already in the stack. Run replay against the vmauth read path at low concurrency.
- **Sources:** https://victoriametrics.com/blog/rules-replay , https://docs.victoriametrics.com/vmalert/
- **Effort:** S (replay job) + M (review agent)

### 8. Give Claude Code raw metrics and logs: mcp-victoriametrics and mcp-victorialogs
- **What:** Official community MCP servers (Apache-2). The VictoriaLogs one is read-only: query, stats_query(_range), hits, facets,
  field/stream names and values, and docs search that works offline. The VictoriaMetrics one does the same for PromQL/MetricsQL.
- **For SANset:** the team's Claude Code already has SANset /mcp and vendor MCPs. These add **ad hoc time-series questions**
  that SANset does not precompute ("which ISLs had TxWait > X during last night's batch window"). Point them at vmauth with a read-only token.
- **Fit:** Easy and offline (point at internal URL; ship images in the air-gap bundle). Note: the Harvest MCP server (Harvest 25.11+)
  is the same idea for Harvest data; the brief says the team already runs a harvest MCP, so this extends it to all of SANset's metrics.
- **Sources:** https://pkg.go.dev/github.com/VictoriaMetrics/mcp-victorialogs , https://mcpservers.org/servers/VictoriaMetrics-Community/mcp-victoriametrics ,
  https://netapp.github.io/harvest/26.02/mcp/overview
- **Effort:** S

### 9. Turn on Harvest's EMS collector for ONTAP events (bookend-aware)
- **What:** Harvest has an EMS collector (ONTAP REST, read-only user) with a default template of 60+ important events
  (LUN offline, aggregate issues, SnapMirror, hardware). It exports `ems_events` metrics and handles **bookend** events
  (`LUN.offline` cleared by `LUN.online`) with `resolve_when_ems` and `resolve_after`. Harvest also ships an EMS alert runbook.
- **For SANset:** it is the same unchanged Harvest binary, just add the EMS poller. Use the events in the timeline and as ONTAP
  diagnosis evidence. Keep `data` schedule at 3-5 min; the docs warn short intervals load ONTAP.
- **Fit:** Strong, S. No new code beyond reading `ems_events`.
- **Sources:** https://netapp.github.io/harvest/configure-ems , https://netapp.github.io/harvest/25.02/resources/ems-alert-runbook
- **Effort:** S

### 10. PVC fullness and volume health from OpenShift's own Prometheus (join with the array view)
- **What:** OpenShift already scrapes `kubelet_volume_stats_used_bytes/capacity_bytes/inodes*` per PVC and
  `kube_persistentvolumeclaim_info`, and ships `KubePersistentVolumeFillingUp`. CSI Volume Health (alpha, `CSIVolumeHealth`)
  adds abnormal-condition status on PVCs/pods where the driver supports it.
- **Why:** The array sees thin allocation. Only the kubelet sees **filesystem fullness inside the PVC**. Joining both gives:
  "PVC 97% full but array volume 20% allocated" (app problem, not storage), "PVC 5% used, 2 TiB provisioned" (reclaim),
  and "PV abnormal on node X + array path down" correlation.
- **Fit:** Strong. Read-only query to each cluster's Thanos querier (4 clusters, every 5 min, ~12k series), no array load.
  Extends the existing OpenShift PV page.
- **Sources:** https://kubernetes.io/docs/concepts/storage/volume-health-monitoring/ , https://kubernetes-csi.github.io/docs/volume-health-monitor.html ,
  https://github.com/stratus-ss/ocp-prometheus-runbooks/blob/master/KubePersistentVolumeFillingUp.md
- **Effort:** S

### 11. Reuse (or deliberately avoid) Dell CSM Observability, and watch for double polling
- **What:** CSM Observability is an OTel collector that polls PowerFlex/PowerMax/PowerStore/PowerScale and exports Prometheus metrics,
  plus a **topology service** mapping PV → PVC, namespace, storage class, array, pool, backend volume. PowerFlex metrics include
  per **export node (SDC)** read/write latency, IOPS and bandwidth (`powerflex_export_node_*`), per volume, and pool capacity.
- **For SANset:** (a) per-SDC latency is host-side latency for PowerFlex hosts. If SANset does not collect it yet, it is
  the PowerFlex equivalent of the missing DAVG. (b) If any OpenShift team has CSM Observability on, it is a **second poller** on the
  same gateways/Unisphere. SANset's source-load page should list known other clients, or SANset can scrape CSM's endpoint instead of
  polling twice.
- **Fit:** Medium. Ask whether CSM modules are installed. CSM Resiliency (podmon) also emits `NodeFailure` events and taints;
  ingest them read-only as timeline events (via idea 3/10). Do not deploy Resiliency from SANset: it fences volumes, so it is not read-only.
- **Sources:** https://dell.github.io/csm-docs/v3/observability , https://dell.github.io/csm-docs/v3/observability/metrics/powerflex ,
  https://dell.github.io/csm-docs/v3/resiliency
- **Effort:** S (SDC metrics) / S (other-poller detection)

### 12. MDS and UCS config backup and semantic diff (Oxidized pattern) with AI review
- **What:** Oxidized (and RANCID) log in read-only, pull `show running-config`, commit to git on every change, and expose diffs
  via REST and web. SANset's What-changed diffs *topology*. This diffs *config*: port-monitor policies, VSAN membership,
  port speed/BB-credit, device-alias, zoning, FI uplink pinning and vHBA templates in UCS.
- **AI part:** for every daily diff, the LLM explains what it means **in SANset terms** ("zone Z_app12 removed pWWN 21:00:..;
  that WWN is host esx-0412 fabric B → 23 VMs now single-fabric") and checks it against the "Check a change" plans from that day:
  planned, unplanned or drift. Rules alone cannot read free-form config diffs well; an LLM can.
- **Fit:** Strong. Read-only `show` over SSH or NX-API once per day per switch (12 switches), so very light. Either run Oxidized
  (Ruby, offline OK) or a tiny Go puller.
- **Sources:** https://www.github.com/ytti/oxidized , https://blog.zabbix.com/monitoring-configuration-backups-with-zabbix-and-oxidized/28260/
- **Effort:** M

### 13. NetBox as the documented truth: discovered vs documented drift
- **What:** NetBox models devices, interfaces (FC types and WWN field), racks and **cables**. Many sites already keep it.
- **For SANset:** if a NetBox exists on the dark side, read it (API, read-only token) and compare it with what SANset discovers:
  undocumented links, a cable documented to fc1/5 but FLOGI shows fc1/7, a decommissioned host still logged in, and
  rack/room location so the impact page can say "both fabrics for this host share one PDU/rack". It can also export a SANset → NetBox
  CSV for their team to import; SANset itself never writes.
- **Fit:** Conditional. Ask whether a NetBox (or another CMDB) exists. No value otherwise.
- **Sources:** https://netboxlabs.com/docs/netbox/en/stable/models/dcim/interface/ , https://netboxlabs.com/blog/understanding-cable-profiles-in-netbox-4-5/
- **Effort:** M

### 14. Protection coverage gaps (what has no copy at all)
- **What:** SANset's replication page shows SRDF/SnapMirror lag and snapshot sprawl for things that *are* protected. Invert it:
  list VMs, datastores, SGs and PVCs with **no** SRDF, no SnapMirror, no snapshot policy and (for OCP) no Velero `Schedule`/`Backup`
  covering their namespace. Group by owner. Velero objects are CRs readable with a read-only kube token.
- **Fit:** Good; all data is in sources SANset already reads, plus Velero CRs if Velero/OADP is installed.
- **Sources:** Velero/OADP CRs (velero.io API group); kube-state-metrics PVC info as in idea 10.
- **Effort:** M

### 15. Showback with a rate card (OpenCost on-prem pricing idea)
- **What:** OpenCost supports on-prem custom pricing (per GB-month storage etc.) and attributes PV cost to namespaces.
  SANset already has capacity by owner/SG. Adding a simple **rate card per tier** (PowerMax Diamond, ONTAP SAN, PowerFlex, replicated vs not)
  turns it into money per owner per month, and turns reclaim results into a money figure ("reclaim list = 412 TB = $X/yr").
- **Fit:** Easy, no new data. Prices from a config file. OpenCost itself is not needed.
- **Sources:** https://opencost.io/docs/configuration/on-prem/ , https://github.com/opencost/opencost
- **Effort:** S

### 16. Storage latency SLOs and error budgets per owner/application
- **What:** Standard Prometheus SLO tooling (multi-window burn-rate rules, as in sloth/pyrra) applied to storage: "95% of 5-min
  intervals with read latency < 2 ms for app X". Recording rules are backfilled with vmalert replay (idea 7) so budgets have history at once.
- **Different from baselines:** baselines say "unusual for this object". SLOs say "bad for the business owner, and how much budget is left".
  This fits the daily report and owner views.
- **Fit:** Good. Needs owner → VM mapping (already exists via capacity-by-owner).
- **Sources:** https://victoriametrics.com/blog/rules-replay (SLO backfill use case)
- **Effort:** S-M

### 17. Checks worth copying from community exporters and NMS plugins
Not tools to deploy, but checklists to compare with SANset's health checks:
- **mds_traffic_monitor** (NX-API, read-only account): "hottest/coldest SFP, lowest Rx/Tx power" fleet-wide top-N, port-channel
  traffic **distribution** (imbalance across members), top-10 ports by congestion/errors. Imbalanced port-channels are a cheap new check.
  https://github.com/paregupt/mds_traffic_monitor
- **sapcc ucs-exporter**: UCS chassis faults, **CRC faults on all ports**, **port licence state** (expired/grace). Licence grace on FI FC
  ports is a silent outage risk. https://github.com/sapcc/ucs-exporter
- **Harvest CiscoRest**: NX-API collector (optics etc.), documented for switches in NetApp's Hardware Universe (Nexus); MDS support is
  not stated. Worth a probe because it would reuse the Harvest pipeline. https://netapp.github.io/harvest/25.05/configure-cisco-rest
- **Checkmk exchange PowerMax special agents** (Unisphere REST): community check sets to compare against SANset's PowerMax root-cause codes.
  https://exchange.checkmk.com/p/unisphere-powermax , https://exchange.checkmk.com/p/powermax-special-agent
- **vmware_exporter / govc_exporter**: vCenter-wide alarms and events as metrics. Triggered vCenter storage alarms (datastore,
  path redundancy lost) are cheap extra evidence from 14 vCenters. https://github.com/pryorda/vmware_exporter , https://pkg.go.dev/github.com/intrinsec/govc_exporter
- **Effort:** S each

### 18. K8sGPT for the OpenShift side (low priority)
- **What:** K8sGPT runs analyzers (PVC analyzer on by default, storage analyzer optional) and explains findings with a local or
  OpenAI-compatible backend. It also has an MCP server (`k8sgpt serve --mcp`).
- **Fit:** Low for SANset. Its analysis is rule-based findings plus LLM wording, close to the rejected "Explain" pattern. Useful
  only as an extra read-only MCP for the OpenShift admins.
- **Sources:** https://raw.githubusercontent.com/k8sgpt-ai/k8sgpt/main/README.md
- **Effort:** S

---

## Suggested priority
1. Idea 3 + 9 + 10 (events and PVC fullness: new data, cheap, passive).
2. Idea 6 + 2 (topology-grouped incidents, then one agent investigation per incident): the strongest "AI does real work" pair.
3. Idea 1 (peer outliers) and 4 (sense codes): best new diagnosis signal for the missing per-path data.
4. Idea 12 + 7 (config diff review, rule review): AI as a reviewer that checks its own proposals.

## Open questions this raises
- Can ESXi, MDS, UCS FI and PowerFlex send syslog to SANset (who owns those settings)?
- Is Dell CSM Observability or Resiliency installed on any OpenShift cluster (double polling)?
- Is there a NetBox or other CMDB on the dark side?
- Does the LLM gateway offer an OpenAI-compatible endpoint (needed by HolmesGPT/Keep/Grafana LLM app without changes)?
- Is OADP/Velero used on the OpenShift clusters?
- Do they have VictoriaMetrics Enterprise (would make vmanomaly usable as-is)?
