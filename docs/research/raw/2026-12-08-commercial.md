# Commercial SAN / storage / VMware monitoring tools: non-AI features SANset lacks

Scope: Virtana (VirtualWisdom), Datadog NDM, SolarWinds SRM/VMAN, Dynatrace (now owns Runecast), LogicMonitor,
ManageEngine OpManager, Visual One Intelligence, Galileo, Live Optics, NetApp DII, Dell CloudIQ, Cisco NDFC SAN,
Broadcom SANnav, Veeam ONE, Turbonomic, Opvizor/Runecast, Aria Operations, RVTools.

Checked against BRIEF.md "already has" and sanset/docs (checks.md, capacity.md, diagnosis.md, roadmap.md).
SANset has no alert acknowledgment or assignment, no firmware/EOL/advisory matrix, no ESXi multipath settings
check, no HCL check, no chargeback, no what-if or placement, no switch config drift, no annotations beyond owner
regex, no SLO tracking, no ticket export, and no syslog/trap intake.

Ranked by value to this site (daily operator use first).

---

## 1. Version, EOL and security-advisory matrix (all sources)
**What.** One page with every array, switch, gateway, FI and ESXi host: model, software/firmware version, end-of-sale
and end-of-support dates, and the advisories (CVE / DSA / PSIRT / Field Notice) that apply to that version, with
fix version and count of affected systems. CloudIQ lists each advisory with impact, component, number of systems
and publish date, opens the affected systems with current versions and CVEs, and exports to CSV. Runecast
(Dynatrace) does the same for VMware KBs and VMSAs. Cisco publishes EoL notices per MDS NX-OS train.
**Sources.**
- https://www.dell.com/en-us/infohub/articles/dell-powermax-cybersecurity (CloudIQ System Risk and Security Advisories)
- https://www.delltechnologies.com/asset/en-ca/products/enterprise-infrastructure/briefs-summaries/cloudiq-security-advisory-blog.pdf
- https://www.cisco.com/c/en/us/products/collateral/storage-networking/mds-9000-nx-os-san-os-software/mds-nx-os-eol.html
- https://www.cisco.com/c/en/us/products/collateral/storage-networking/mds-9000-nx-os-san-os-software/mds-nx-os-8-4-2-2a-2b-2c-2d-2e.html (8.4(2x) EoL; the site runs NX-OS 8.4 to 9.4)
- https://www.cisco.com/c/en/us/support/storage-networking/mds-9000-nx-os-san-os-software/products-field-notices-list.html
- https://www.runecast.com/issue-prevention (runecast.com now redirects to dynatrace.com, so Runecast is part of Dynatrace)
**Fit.** Needed: on a dark site nobody gets CloudIQ or Cisco emails, so this gap is real. Versions are already
read (plan.md polls "Versions, licences, firmware" daily: Unisphere/PowerMax ucode, ONTAP via Harvest
`cluster_new_status`/version labels, NX-OS `show version`, PowerFlex, UCS Central firmware, ESXi build from Aria or
kuparashit). Advisories cannot be fetched offline, so ship a signed **advisory pack** (JSON with product, affected
version ranges, fixed-in, CVE, severity, EoS dates) that the team builds outside and imports the same way as the
signed upgrade bundle. The offline import is the key design point. The MCP/LLM can help write the pack from vendor
PDFs on the connected side.
**Effort.** M (matrix and version-range matcher), plus about S per vendor parser for the pack.

## 2. ESXi storage best-practice checks (multipath policy, IOPS limit, queue depth, APD/PDL)
**What.** Per-host and per-device checks against vendor guidance: PSP is Round Robin for PowerMax/PowerFlex/ONTAP
devices, RR IOPS limit = 1 (or latency-based RR), the right SATP claim rule exists, HBA driver queue depth and
`Disk.SchedNumReqOutstanding` match the guide, VAAI/ATS on, path count equal on all hosts of a cluster, and no
"Fixed" or "MRU" on active/active arrays. Runecast and Aria Operations compliance do this with VMware KB rules.
Dell's PowerMax vSphere configuration guide and KB give the PowerMax values.
**Sources.**
- https://www.dell.com/support/kbdoc/en-us/000207080/recommended-native-multipathing-round-robin-datastore-performance-settings-on-dell-storage-arrays
- https://infohub.delltechnologies.com/l/day-one-best-practices/vmware-esxi-round-robin-path-policy
- https://knowledge.broadcom.com/external/article?articleNumber=323117 (Adjusting Round Robin IOPS limit from 1000 to 1)
- https://www.dell.com/support/kbdoc/en-ie/000018034/ (tuning an ESXi server connected to a Symmetrix)
- https://www.vladan.fr/runecast-analyzer-product-review-2019 (Runecast best-practice and KB checks)
**Fit.** Very relevant: a wrong PSP or the default IOPS=1000 is a classic cause of "slow VM, array looks fine", and
SANset's diagnosis cannot see it today. Data: needs `esxcli storage nmp device list` / `esxcli storage core device
list` style output per host (PSP, IOPS, SATP, queue depth, path states). This is the CLAUDE.md open question on
kuparashit (does the export include per-path state?). If kuparashit or vCenter MOB exports include
`MultipathInfo.lun[].policy` and path state, it costs nothing extra. Add as new rows in /checks plus a diagnosis
cause code (`esx-psp-wrong`, `esx-rr-iops-1000`).
**Effort.** S (rules) once the data exists; M if the kuparashit export has to grow.

## 3. HBA / VIC driver and firmware vs compatibility matrix (HCL)
**What.** Compare each host's HBA model, driver (nfnic/lpfc/qlnativefc) and firmware with the VMware HCL and the
array vendor's support matrix (Dell E-Lab, NetApp IMT, Cisco UCS HCL). Flag hosts that are off the list or on a
known-bad combination. Runecast does automated VMware HCL checks with overrides. vSAN Health has the "Controller
Driver" HCL check. vLCM checks firmware/driver vs HCL.
**Sources.**
- https://www.runecast.com/blog-posts/hardware-compatibility-with-runecast
- https://runecast.com/blog/runecast-analyzer-support-for-vmware-hcl-beta
- https://kb.vmware.com/s/article/2109263 (vSAN HCL Health - Controller Driver)
- https://knowledge.broadcom.com/external/article?articleNumber=318542 (recommended drivers/firmware for ESXi hosts)
**Fit.** Good fit for UCS: UCS Central gives VIC adapter firmware per blade, and ESXi exports give the nfnic driver
version. The HCL data must be imported offline as a file (the VMware/Broadcom HCL is downloadable as JSON; the
Cisco UCS HCL as a spreadsheet). Same "pack import" as idea 1. Also catches a mixed-firmware fleet: hosts in one
cluster on different VIC firmware/driver.
**Effort.** M.

## 4. Findings and alert lifecycle: acknowledge, assign, note, snooze, maintenance window
**What.** Every finding (health check, off-normal, slow VM, congestion port, advisory) gets a state: New, In
progress (owner), Resolved, Dismissed. It also gets comments, a ticket number field, "snooze until", and history.
Maintenance windows mute chosen objects (an array, a fabric, a host list) for a time range so planned work does not
light up Home. DII alerts have New/In Process status, Dismiss, comments, "Has Corrective Action" and maintenance
windows. Veeam ONE alarms have resolve/acknowledge plus a knowledge base per alarm. SANset today has only
"Ignore with reason" for checks and Grafana's own silences.
**Sources.**
- https://docs.netapp.com/us-en/data-infrastructure-insights/task_view_and_manage_alerts.html
- https://docs.netapp.com/us-en/data-infrastructure-insights/task_create_monitor.html
- https://helpcenter.veeam.com/docs/one/alarms/vsphere_alarm_rules.html
- https://www.veeam.com/blog/vmware-alarms-management-tips-tricks.html
**Fit.** Needed for a team with shifts: the morning brief says what is wrong, but not who is on it. Data is all
SANset-internal (store in the Settings overlay or a small state file next to topology.db, replicated like
settings). Maintenance windows also feed the Grafana alert pack (export a `sanset_maintenance{object=...}` series
for alert rules to inhibit on). Read-only to sources.
**Effort.** M.

## 5. Ticket export (ITSM hand-off)
**What.** "Open ticket" on a finding or a diagnosis writes a ready ticket: title, CI names (VM, host, array, port),
SAN path, evidence charts as links, suggested owner group, severity. DII, Veeam ONE (ServiceNow integration, SNMP,
syslog) and LogicMonitor all push to ServiceNow or a webhook.
**Sources.**
- https://helpcenter.veeam.com/docs/one/alarms/vsphere_alarm_rules.html (ServiceNow Integration, SNMP Traps, Syslog Integration in the alarm docs)
- https://docs.netapp.com/us-en/data-infrastructure-insights/pdfs/sidebar/Monitor__Alerts__and_Notifications.pdf
**Fit.** On an air-gapped site the ITSM is internal. Phase 1 needs no network call: copy-to-clipboard and
`.eml`/text templates per team (storage, network, VMware). Phase 2, only if the owner agrees: a webhook to the
internal ITSM. That is an outbound call inside the site, not to a source, so it does not break "read-only to
sources", but it needs a decision. The on-site LLM can draft the ticket body from the diagnosis evidence. That is
real work, not a rephrase.
**Effort.** S (templates), S-M (webhook).

## 6. Annotations (business context on any object, set by rules)
**What.** Typed attributes on any object: Application, Environment (prod/test), Tier, Service level, Data center,
Sunset date, Hot, Criticality, free text notes. They are set by hand or by **annotation rules** (name regex, folder,
cluster, SG, namespace). Then every list filters and groups by them, and impact answers "this reboot hits 4 Tier-1
apps". DII annotations are the backbone of its reports, chargeback, service-level policies and Kubernetes views.
**Sources.**
- https://docs.netapp.com/us-en/data-infrastructure-insights/task_defining_annotations.html
- https://docs.netapp.com/us-en/cloudinsights/pdfs/sidebar/Working_with_Annotations.pdf
**Fit.** SANset has owner-by-SG regex (capacity.md `api.owners`). This generalizes it: owner becomes one annotation
among several, and it also applies to VMs (vCenter folder or tag from Aria), hosts, switches and PVCs
(namespace labels). Users replacing DII will expect this, because their DII reports were built on annotations.
Import the existing DII annotation export (CSV) once as seed data. Stored in SQLite topology, so no source cost.
**Effort.** M.

## 7. Service levels / performance policies per tier, with monthly SLO compliance
**What.** Define a policy per tier, for example "Tier 1: latency under 1 ms in 99 % of 5-minute intervals, IOPS
floor". SANset then shows compliance per app/owner/SG per month, error budget used, and violations with the cause
from the existing diagnosis. DII performance policies (thresholds per annotation-based tier, violations list), the
Virtana SLA views and the DII "Application/Host Service Level Capacity and Performance" reports do this.
**Sources.**
- https://docs.netapp.com/us-en/oncommand-insight/howto/creating-performance-policies.html
- https://docs.netapp.com/us-en/oncommand-insight/config-admin/performance-policy-management.html
- https://docs.netapp.com/us-en/data-infrastructure-insights/reporting_predefined_reports.html
**Fit.** It differs from SANset's "normals": normals say "unusual for this object", while an SLO says "worse than
we promised". Data: latency series already in VictoriaMetrics, joined with tier annotations (idea 6). Use
VictoriaMetrics recording rules for per-interval compliance so the monthly report is cheap.
**Effort.** M (needs idea 6 first or a simple SG-to-tier rule list).

## 8. Chargeback / showback report
**What.** A monthly cost per owner/application/business unit: allocated and used capacity per tier times a cost per
GB from config, with history and CSV export. Optionally it adds per-VM-storage cost. DII has a predefined
Chargeback report (it advises counting VMs, not ESX hosts, to avoid double counting). Dell SRM and IBM Storage
Insights have chargeback/consumer reports.
**Sources.**
- https://docs.netapp.com/us-en/data-infrastructure-insights/reporting_predefined_reports.html
- https://docs.netapp.com/us-en/oncommand-insight/howto/introduction-to-configuring-your-system-for-chargeback.html
- https://www.dell.com/support/kbdoc/en-uk/000183385/srm-chargeback-reporting?lang=en
- https://www.ibm.com/docs/en/SSQRB8/com.ibm.spectrum.si.doc/rpt_cap_chargeback_reports.html
**Fit.** SANset already computes capacity by owner/SG. The missing parts are a price table per tier/platform in
config, month-end snapshots kept for 13+ months (small SQLite table), and the counting rules (shared datastore
split by VM provisioned size; thin vs thick; replication copies counted or not). Read-only, no source cost.
**Effort.** S-M.

## 9. What-if / scenario planning
**What.** Model a change before buying or moving. Examples: "add 300 VMs like these 20 to cluster X", "move storage
group SG_ERP from array A to array B", "array C is retired". SANset would show the projected pool capacity runway,
front-end director/port busy, fabric port use and replication headroom after the change. Turbonomic runs "plans" on
a digital twin. Aria Operations has what-if for capacity. Virtana has capacity planning (Capacity Auditor).
**Sources.**
- https://community.ibm.com/community/user/blogs/simon-ravenscroft/2022/04/05/5-great-ways-storageops-can-get-the-most-from-turb
- https://www.storagereview.com/news/virtana-announces-virtualwisdom-6-3
- https://www.ibm.com/docs/en/SSFV9Z_8.x.0/ux-app/_Target_Configuration_Topics/Storage_Intro.html
**Fit.** Strong for a 24-array estate with array refreshes and migrations. All inputs already exist: per-SG IOPS,
MB/s, I/O size, capacity, 28-day history, FE director and port utilization, and pool runway. It is a model (add the
source SG's 95th-percentile load to the target's components) with clear "estimate" labelling. It fits well with
"Check a change": a migration step gets a load verdict, not only a path verdict.
**Effort.** L (M for a first "move SG A to B" scenario only).

## 10. Placement recommendation for new storage
**What.** "Where should a new 20 TB, Tier-1, SRDF-protected LUN for cluster X go?" SANset ranks arrays/pools by
capacity runway, FE headroom on ports zoned to that cluster, director busy, replication pair availability and
fabric balance, and explains each rank. Turbonomic and Aria Operations workload placement do this for VMs and
datastores. Turbonomic also does it for volumes.
**Sources.**
- https://community.ibm.com/community/user/blogs/simon-ravenscroft/2022/04/05/5-great-ways-storageops-can-get-the-most-from-turb
- https://ibm.github.io/aiops-pot/docs/Turbonomic%20POT/actions
**Fit.** Recommendation only (SANset never provisions), so it stays read-only. It uses the same model as idea 9.
Operators ask this weekly at this scale.
**Effort.** M.

## 11. Switch configuration drift (golden config and fabric-pair compare)
**What.** SANset pulls `show running-config` (read-only NX-API) daily from each MDS. It diffs against yesterday,
against a golden template (NTP, AAA, logging, port-monitor policy, congestion timeouts, `system timeout
congestion-drop`, FPIN, device-alias mode, zone mode enhanced), and switch A vs its fabric-B twin. Drift becomes a
finding. NDFC "Configuration Monitor" compares to a golden config and raises alarms. LogicMonitor ConfigSources
capture configs, diff them and run Config Checks. NDFC/DCNM also keep config backups.
**Sources.**
- https://blogs.cisco.com/datacenter/top-ten-benefits-of-upgrading-from-dcnm-to-ndfc-san
- https://logicmonitor.com/support/logicmodules/articles/creating-a-configsource
- https://www.logicmonitor.com/support/configs-tab
**Fit.** SANset's What-changed timeline diffs topology (zones, logins), not switch config text. Config text catches
silent drift: port-monitor policy missing on one switch, different congestion timeouts per fabric. That matters for
the congestion pages. One call per switch per day, so the load is negligible. Store the configs compressed. Mask
secrets (`snmp-server user ... auth`, `username ... password`) before storing.
**Effort.** M.

## 12. Change attribution: who changed it (MDS accounting log, Unisphere audit log)
**What.** For each zoning/device-alias/port change and each array masking/SG change, show the user and the time. It
reads the MDS `show accounting log` and the Unisphere audit log (and ONTAP audit via Harvest/REST if available).
NDFC Event Analytics and SANnav keep the change history with users. CloudIQ's Unisphere RBAC cybersecurity check
covers related ground.
**Sources.**
- https://cisco.com/c/en/us/td/docs/dcn/whitepapers/monitoring-and-alerting-in-san-fabric-with-mds9000-and-ndfc.html
- https://www.dell.com/support/kbdoc/en-us/000319062/ciq-cybersecurity-check-for-unisphere-rbac
**Fit.** A deeper version of SANset's What-changed timeline: the timeline knows what changed between snapshots, and
this adds who did it and the exact time. It speeds up "this started at 02:14, who touched the fabric?". It is a
read-only incremental pull (from the last-seen record), so it is light. Needs the probe to confirm that the
monitor/read-only role can read the accounting log on NX-OS 8.4 to 9.4 and the Unisphere audit endpoint.
**Effort.** S-M.

## 13. Security configuration posture (CloudIQ-style, NIST-grouped)
**What.** Per array/switch/gateway: tests grouped by NIST 800-53 control family (NTP set, LDAP/AD auth, no default
or local admin in use, audit logging, SNMPv3 only, telnet/HTTP off, encryption at rest on, login banner,
session timeout, certificate validity). It rolls up to a risk level (Normal/Low/Medium/High/Unknown, with the
rules CloudIQ documents). Aria Operations does the same for vSphere (CIS, DISA STIG, vSphere Security
Configuration Guide benchmarks).
**Sources.**
- https://www.dell.com/en-us/infohub/articles/dell-powermax-cybersecurity (risk-level rules, NIST 800-53 R5 grouping)
- https://www.dell.com/support/kbdoc/en-us/000205045 (enabling cybersecurity in CloudIQ)
- https://knowledge.broadcom.com/external/article/371283/cis-compliance-in-aria-operations-onprem.html
- https://knowledge.broadcom.com/external/article/371287/support-for-defense-information-systems.html (DISA STIG)
**Fit.** Dark sites usually face audits. Data: MDS running-config (idea 11) covers most switch tests. Unisphere
exposes some system settings (needs probe). Harvest already ships ONTAP security/compliance data (its "Security"
dashboard reads cluster security settings). The vSphere side probably stays with Aria compliance packs, so link to
them rather than duplicate them. Read-only.
**Effort.** M.

## 14. Hardware, licence, contract and certificate expiry tracker
**What.** One list of dates that bite: support contract end per serial (imported CSV, since there is no vendor
portal offline), hardware end-of-support per model (from the pack, idea 1), MDS port licences and grace periods,
ONTAP licences, PowerFlex licence expiry, and TLS certificate expiry on every source endpoint (SANset sees each
cert during the TLS handshake). DII has a "License Details" report and a Sunset annotation. CloudIQ shows
contract/health status. SolarWinds SRM shows hardware health.
**Sources.**
- https://docs.netapp.com/us-en/data-infrastructure-insights/reporting_predefined_reports.html (License Details)
- https://docs.netapp.com/us-en/data-infrastructure-insights/task_defining_annotations.html (Sunset annotation)
- https://www.solarwinds.com/storage-resource-monitor/use-cases
**Fit.** Easy and useful. Certificate expiry of Unisphere/ONTAP/NX-API/PowerFlex gateway endpoints is free: the
collector already connects, so it can record `NotAfter`. An expired Unisphere cert silently stops collection.
The roadmap already lists k3s cert expiry; this extends it to the sources.
**Effort.** S.

## 15. Report catalog with scheduled exports
**What.** Named, parameterized reports that run on a schedule and drop CSV/XLSX/PDF to a share or send them to
internal SMTP. DII predefined reports: Mapped-but-not-Masked Volumes, Host HBAs, VM Paths, Fabric Summary, ESX vs
VM Performance, Scorecard, Storage Summary, capacity by thin pool. SolarWinds SRM and Galileo ship prebuilt
templates. Virtana has "portable reports".
**Sources.**
- https://docs.netapp.com/us-en/data-infrastructure-insights/reporting_predefined_reports.html
- https://community.netapp.com/fukiw75442/attachments/fukiw75442/CloudInsights/241/1/Data%20Infrastructure%20Insights%20Reporting%20Catalog%20for%20Business%20Intelligence%20-%20November%202024.pdf
- https://galileosuite.com/project/infinite-infrastructure-monitoring-with-galileo-performance-explorer/
- https://www.storagereview.com/news/virtana-announces-virtualwisdom-6-3
**Fit.** SANset has one daily printable report. People who leave DII will ask for "the report I used to get every
Monday". Most data already sits behind the list APIs with server-side filters. A report is a saved filter plus
columns plus a schedule. Fold in "Ask returning filtered tables" (listed as not built): an Ask answer can be saved
as a report. Watch the CLAUDE.md "no outbound" rule for SMTP: internal relay only, if allowed.
**Effort.** M.

## 16. Estate inventory export (RVTools / Live Optics style)
**What.** One-click XLSX with one tab per object type: VMs, vDisks, hosts, HBAs, paths, LUNs/devices, SGs,
zones, switch ports, PVCs, with the SAN path columns that RVTools lacks. Add a Live Optics-style "performance
profile" tab per cluster/array: peak and 95th-percentile IOPS, MB/s, read %, average I/O size, capacity growth.
Arrays need this for refresh sizing and vendor quotes without letting a Live Optics collector onto the dark site.
**Sources.**
- https://www.dell.com/support/kbdoc/en-ca/000296715/live-optics-optical-prime-faq
- https://dell.com/support/kbdoc/en-sg/000299135/live-optics-optical-prime-vmware-guest-vm-performance
- https://www.dell.com/support/kbdoc/en-aw/000228827/live-optics-netapp-performing-a-storage-array-profile
**Fit.** Strong. On a dark site, Live Optics (cloud upload) is not an option, so sizing data for vendors is
assembled by hand today. All data exists. Streaming XLSX writer in Go (excelize or a hand-rolled one; check the
air-gap dependency policy).
**Effort.** S-M.

## 17. Syslog / SNMP trap intake from MDS (passive events)
**What.** A passive receiver for MDS syslog (and optionally traps): link up/down with reason, port-monitor
(PMON) alerts, slow-drain/credit-loss events, zone commits with user, FPIN and congestion-drop events, as events on
the timeline and the port page. Datadog NDM, LogicMonitor, ManageEngine OpManager and NDFC Event Analytics (fed by
MDS Port-Monitor alerts) all ingest these.
**Sources.**
- https://docs.datadoghq.com/network_monitoring/devices/getting_started
- https://docs.datadoghq.com/network_monitoring/devices/topology/
- https://cisco.com/c/en/us/td/docs/dcn/whitepapers/monitoring-and-alerting-in-san-fabric-with-mds9000-and-ndfc.html
- https://manageengine.com/network-monitoring/storage-monitoring.html
**Fit.** It covers the "not built: MDS port-monitor trips" gap with zero load on switches. It is push, not poll,
and SANset still writes nothing to the source. The switch side needs a `logging server` line pointing at SANset,
which is a config change done by the network team, not by SANset. Many sites already send syslog to a SIEM, so
SANset could instead read a forwarded copy. It gives second-level timing, which 5-minute polls lack.
**Effort.** M.

## 18. Topology-aware alert grouping for Grafana (one alert per root cause)
**What.** When an ISL or array port fails, send one alert naming the root object, with the affected VMs/hosts
attached, instead of 400 VM latency alerts. Dynatrace (Smartscape/problem correlation), LogicMonitor (dependency
mapping with root-cause alert suppression), Virtana and Turbonomic (supply chain) all do this.
**Sources.**
- https://community.ibm.com/community/user/blogs/simon-ravenscroft/2022/04/05/5-great-ways-storageops-can-get-the-most-from-turb (supply chain)
- https://docs.datadoghq.com/network_monitoring/devices/topology/
**Fit.** SANset Home already groups by root cause. The gap is Grafana alerting, which fires per series. Option:
SANset exports `sanset_root_cause{cause, object, impacted_vms}` series and the alert pack alerts on those, with
inhibition of per-VM rules when a root-cause series is firing for their path. Uses the path table that already
exists.
**Effort.** S-M.

## 19. VM-level FC flow metrics (VMID: VM Insight / NDFC VM-ITL)
**What.** Per-VM exchange completion time, first-response time and outstanding I/O measured on the fabric. The ESXi
HBA tags frames with a VM ID. Broadcom SANnav VM Insight needs Gen6/7 + ESXi 6.5+. Cisco NDFC correlates ITL/ITN
flows to VMs (VM-ITL).
**Sources.**
- https://docs.broadcom.com/doc/VM-Insight-SB
- https://blogs.cisco.com/datacenter/top-ten-benefits-of-upgrading-from-dcnm-to-ndfc-san
**Fit.** A deeper version of SANset's SAN flows (IT-L only today). With VMID, SANset can tell which VM on a shared
datastore LUN suffers, while today it can only say "this LUN". It depends on VMID being enabled on hosts and
supported by the nfnic driver and MDS SAN Analytics release, which is a host change outside SANset's control.
Add to the probe: check whether `show analytics` exposes VM-ID columns. If not, park it.
**Effort.** M (only if data exists).

## 20. VMware-side leftovers: VM snapshots, orphaned VMDKs, datastore overcommit
**What.** VM snapshots older than N days or bigger than X % of the disk, orphaned VMDKs and powered-off VMs older
than N days that still hold datastore space, thin overcommit per datastore (provisioned / capacity), and
datastores under X % free. Veeam ONE alarms and reports, RVTools (vSnapshot, vHealth tabs), Opvizor and Aria
reclamation do this.
**Sources.**
- https://helpcenter.veeam.com/docs/one/alarms/vsphere_alarm_rules.html
- https://www.vladan.fr/runecast-analyzer-product-review-2019
**Fit.** SANset reclaim covers the array side (unused LUNs, stale RDMs, idle volumes) and array snapshot sprawl,
not VM snapshots, which are a top cause of datastore-full outages and latency. Data: Aria has snapshot and
provisioned metrics per VM. The kuparashit export may have disk lists. No extra source load if taken from data
already pulled. Check first whether Aria's metric set in sources.md includes snapshot size.
**Effort.** S.

## 21. Quiet-window finder for maintenance
**What.** For any object in an impact check (array, director, switch, fabric, host cluster), show the historically
quietest windows over the last 28 days (lowest I/O on the paths that would fail over, lowest replication
traffic), so the change gets scheduled when the surviving paths have the most headroom. Commercial tools show
history charts but leave the choice to the operator. No tool answers this directly. Closest: Turbonomic plans and
Virtana capacity views.
**Sources.** New. Related: https://community.ibm.com/community/user/blogs/simon-ravenscroft/2022/04/05/5-great-ways-storageops-can-get-the-most-from-turb
**Fit.** It adds to "what breaks if I reboot X" and "Check a change": "and the best time is Sunday 03:00 to 05:00,
when the surviving fabric-B ports peak at 31 %". It uses stored normals and per-hour profiles already kept.
**Effort.** S.

---

## Notes for the main session
- Several ideas share one mechanism: an **offline signed "knowledge pack"** (advisories, EoS dates, HCL rows,
  vendor best-practice values) built outside the site and imported like the upgrade bundle. That unlocks ideas 1,
  2, 3 and 14 together and is the main thing commercial cloud tools (CloudIQ, Runecast, DII) have that an air-gapped
  tool cannot fetch. The on-site LLM plus the team's Claude Code could help turn vendor PDFs and KBs into pack
  entries on the connected side.
- Ideas 6 (annotations) and 7 (SLOs) feed 8 (chargeback) and 15 (reports). They are what DII users will notice is
  missing on day one.
- Idea 2 depends on the open CLAUDE.md question about kuparashit per-path state. Worth asking now, because it is
  probably the highest diagnostic value per effort.
- Weak or skipped: Visual One Intelligence and Galileo pages gave little feature detail beyond capacity and
  performance reporting (covered by 8 and 15). vSAN features from Aria do not apply (FC SAN estate). The
  ManageEngine storage features (RAID/LUN/capacity alerts) are already covered by SANset.
