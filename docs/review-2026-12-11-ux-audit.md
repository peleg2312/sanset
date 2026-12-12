# SANset UX audit: 2026-12-11

Scope: the running demo at http://127.0.0.1:8081 at site scale, with made-up data. I only read pages and changed nothing.

**Screenshots.** `SS/` stands for `/tmp/claude-0/s/786695201182/scratchpad/ux/`.

**Not reported here.** These are already being fixed elsewhere:
- NetApp aggregate root-cause naming
- incident grouping across arrays
- VM checklist changes / worst-in-24h
- per-path latency wording
- game-day spoilers and ticket times
- Storage card leading with a healthy object
- VM page time windows
- team-notes matching
- NVMe "LUN" label
- PowerMax SRP missing on the VM path
- tab badges counting flagged rows
- capacity "full in" on array rows
- Home arrays ×N badge
- demo ISLs
- mobile overflow of Home and Fabric

---

## 1. Page tree architecture

### 1.1 Menu tree

```
Start here
  Home /                         → Needs you now, area cards, arrays busiest first, changes 24h
  Incidents /incidents           → /incidents/:id (detail)
  Investigations /investigations
  Ask /ask
  Daily report /report
  [no menu link] NOC wall /wall
What changed (hub "changes")
  History /history · Events /events · Rollouts /rollouts · Definition changes /defchanges
  Advisories /advisories · Interop /interop
Plan a change (hub "plan")
  Check a change /change · What if /whatif · Maintenance impact /impact
  Two failures /failure-pairs · Migrations /migrations → /migrations/:id
Game day /gameday · Alerts /alerts · Tuner /tuner
Find
  Hosts and VMs /vms  [tabs VMs | ESXi hosts]
      → /vms/:vc/:name (VM) → /hosts/:vc/:name (host)
  LUNs /luns → /luns/:naa
  Arrays /arrays → /arrays/:name [tabs per platform] → /arrays/:name/decommission
  NVMe paths /nvme
  OpenShift volumes /ocp → /o/ocp-pvc
Performance (hub "perf"; the menu item lands on Heatmap, and the hub has no landing page)
  Heatmap · Health · Decay · Neighbours · Array ports (/array-ports in pages.ts, but the tab goes to /o/array-load)
  Replication · Ransomware · Workload changes
Capacity (hub)
  Overview /capacity · ?view=pools · owners · groups · headroom · Reclaim /reclaim
Setup checks /checks
Fabric (hub)
  Fabrics and zones /fabric → /fabric/:switch (tabs) → ?port= (port card)
                            → /fabric/fi/:domain/:side (FI page; no list page, not in menu)
  Congestion · Optics · Switch health · Top ports · Port normals · Flows · Paths
  Fabric map · Switch inventory · Zones (→ /o/mds-zone) · Devices · Switch config
System
  Sources /sources · API docs /api-docs · Settings /settings

Object pages /o/<kind> (search, crumbs and tables only; never in the menu)
  VMware:    vcenter → vm-cluster → datastore     (lun-vms: orphan)
  NetApp:    netapp-node → netapp-aggr → netapp-volume ; netapp-svm → lif / igroup
  PowerMax:  pmax-srp → pmax-sg ; pmax-director → pmax-port ; pmax-ig ; pmax-mview
  PowerFlex: pflex-system → pflex-pd → pflex-pool → pflex-volume ; pflex-sds ; pflex-sdc
  Fabric:    mds-zone
  Other:     array-load, vast-cluster/view/volume (no demo data)
```

### 1.2 Main cross-links

- **Up chain: VM to fabric to array.** VM → host, datastore, LUN, SG/SRP/director/port, MDS port and FI. VM → array only when the VM uses one array.
- **LUN page.** Links to array, SRP, SG, masking view, datastore, NetApp volume/aggr/node/SVM/igroup, PowerFlex objects, VMs and hosts.
- **SG page.** Links to array, SRP, LUNs, VMs, hosts, FE port, director and MDS port. This is the best-connected PowerMax page.
- **LIF page.** Links to MDS port, zone, igroup and hosts. This is the best-connected NetApp page.
- **Situation pages to objects.** Home, Report, Incidents, Perf and Capacity mostly link to filtered lists (`/luns?group=`, `/capacity?pool=`, `/vms?cluster=`), not to the object pages.
- **Fabric.** Switch, port card and FI page link to each other. FI pages are reached only from the "8 / 8" uplink count and from the port card's "Behind UCS FI".
- **Impact.** Reached from host, vm-cluster, switch, port, pmax-port and SDS pages, and from Two failures.

### 1.3 Problems

**Orphans and hard-to-reach pages**
- `/wall` has no link anywhere (F20).
- `/o/lun-vms` is a dead end: no Up link and no link to the LUN (F77).
- FI pages: no menu entry, no list page, and FI names are plain text elsewhere (F138).
- `/o/vcenter`: no menu entry and no Up link (F67).
- `pmax-ig` and `pmax-mview` are not linked from the array or host page. `pflex-sdc` and `pflex-pd` are plain text on the array tabs (F92).
- `mds-zone`, SRP, director, FE port, PD, SDC and port group are not searchable (F91).
- `/o/vast-*`: not found, with no way back (F78).

**Broken links**
- Report root causes go to `/arrays/ucs-dc19` (404) (F7).
- Array ports go to `/o/netapp-node?node=ntap-01-08` (404) (F102).
- The ntap-ocp SVM table links `/o/netapp-aggr?cluster=…` with no aggregate (HTTP 400) (F62).
- The running build returns 404 for `/array-ports` (F114).

**Dead ends**
- `/gameday` and `/alerts` have 0 outbound links.
- `/change` and `/whatif` link only to their hub tabs.
- `/o/array-load` drops the Performance tab bar (F114).
- `/migrations` points back to "‹ Arrays", the wrong parent (F23).

**Duplicated questions, with different answers**
- `/flows` vs `/paths`: both answer "which path is slow" (F133).
- `/o/pflex-system` vs `/arrays/pflex-*`: different verdicts (F82).
- `/o/pflex-volume` vs `/luns/eui…`: different consumers (F86).
- `/o/array-load` vs the array Front end tab.
- Health vs Capacity Headroom vs Neighbours: the same headroom metric in three different windows (F106).
- Advisories vs Interop: different version coverage (F2).
- Home vs Report vs Wall: four counting nouns (F10, F20).

### 1.4 Recommended structure changes (small)

1. **Fabric hub.** Add a "Fabric interconnects" list tab (`/fabric/fi`, grouped by UCS domain). Link FI names everywhere.
2. **Merge flows and paths.** Fold `/paths` into `/flows` as a view "Imbalanced vs siblings", and drop one menu entry.
3. **New Protection hub.** Move Replication and Ransomware out of Performance into a "Protection" hub, or into Capacity. This also fixes the tab bar overflow at 1440 px (F124).
4. **Fix the Array ports tab.** Point it at `/array-ports`, rendered inside the Perf hub (F114).
5. **Small redirects and links.**
   - Redirect `/o/lun-vms` to `/luns/:naa`.
   - Make `/o/pflex-system` the target of the PowerFlex Arrays row, or merge its verdict with the array page.
   - Add a "Wall screen" link under System.
   - Add a "vCenters" entry to Find, or make the vCenter link clickable in the VM and host crumbs.
6. **One rule for links.** Every object name opens its `/o/` page. A filtered list appears only as a secondary "list" icon. This is already stated in `docs/ui-objects.md`, but not enforced.

---

## 2. Data completeness matrix

Legend: **P** present · **~** partial · **–** missing · n/a.

### 2.1 The 10 most valuable missing items

1. **Total time-series charts** (IOPS r/w, MB/s, r/w latency, normal band, limit) on the NetApp aggregate, PowerMax SRP, director and FE port, PowerFlex pool/PD/system, array, ESXi host, MDS switch, FI, fabric and port-channel (summed). Today only VM, LUN, SG, volume, LIF and single MDS ports have real charts (F30, F51, F64, F87, F105, F131, F128).
2. **An incident chart** of the root metric with normal band, start marker and signal ticks (F9).
3. **Capacity on pool headers:** used/size %, free, days-to-full, and a limit line on the Space chart. Affects aggregate, SRP and PowerFlex pool (F64, F88, F122). Also an estate trend chart on `/capacity` (F120).
4. **Totals rows** on every member table, so tiles can be checked against members (F72, F95).
5. **"Who uses it" as a share, not whole-object totals.** VM IOPS on SG, LUN and MDS port pages (F85, F43, F130). OpenShift consumers on PowerFlex volume, pool and SDC (F86).
6. **Load on the surviving side** in Maintenance impact (F13).
7. **NetApp NVMe/Trident:** namespaces, size, aggregate, node, performance and the PVC user (F61, F44).
8. **Freshness of Harvest and the kuparashit/vCenter inventory** on Sources (F11).
9. **ESXi host performance columns and ESXi build** in the host list and on the host page (F36, F51).
10. **Config facts:** aggregate RAID/disk, FE port speed and IOPS, director emulation and ports, NetApp node HA partner and model, PowerFlex SDS load and SDC state/version (F46, F48, F69, F75, F96, F98).

**Keeping it complete.** Add a table-driven Go test over every `/o/` kind and the array, host and fabric handlers. It should check that each response has:
- at least one total metric with Normal and Limit
- a capacity metric for pool kinds
- Totals on numeric member tables
- non-empty Up links
- no list-type href on an object name

Run it in the quick tier, so missing data fails before merge.

### 2.2 Situation pages

| Object | Total chart | Normal / peak | Members with totals | Who is affected | Problems | Up/down links |
|---|---|---|---|---|---|---|
| Home `/` | – (no estate IOPS/latency trend) | ~ | ~ (array rows show IOPS only) | P | ~ (4 counting nouns, F10) | ~ (lists instead of objects, F8) |
| Incidents list | – (count over time) | n/a | – (no VM total, no owner) | P | P | ~ (some "Where" cells plain) |
| Incident detail | – (F9) | ~ (normal only as text) | ~ | ~ (array-wide blast radius, F4; "nothing mapped", F3) | P | ~ (aggregate, SRP and cluster go to lists) |
| Daily report | – (no charts, no day-over-day delta) | – | ~ (no sorting) | P | ~ (self-contradicting, F6, F18) | ~ (404 FI links, F7) |
| Sources | – (no pull-lag chart) | n/a | ~ | n/a | ~ (Harvest and vCenter missing, F11) | P |
| Maintenance impact | – | – (surviving-side load, F13) | ~ | P | ~ (fabric picker has no site, F14) | ~ |
| Two failures | n/a | n/a | – (no totals) | P | ~ (trivial pairs first, F15) | ~ (node and cluster go to lists) |
| Migration | ~ (3-min chart) | P | ~ (33 "gone" VMs not counted, F17) | P | P | P |
| Rollout | – (fault rate over time) | P | – (no per-cluster split) | P | P | ~ (links with empty text) |

### 2.3 VMware / OpenShift

| Object | Total chart | Normal / peak | Capacity trend | Members with totals | Who uses it | Config facts | Problems | Up/down |
|---|---|---|---|---|---|---|---|---|
| VM | P | ~ (two normals, F42) | n/a | P | n/a | P | ~ (stale ignored, F27) | ~ (no crumb to `/vms`; multi-array not linked, F41) |
| ESXi host | – (F51) | ~ | n/a | ~ (totals don't add up, F29) | P | ~ (no ESXi build) | P | ~ |
| Hosts list | n/a | – | n/a | – (no perf columns, F36) | n/a | ~ | – | P |
| vCenter | – | – | – | ~ (cluster slow column sums 50 vs 433, F57) | n/a | – (no version) | P | ~ (no Up link, F67) |
| vSphere cluster | – (VM latency only) | ~ (peak only) | – | ~ (datastore size only) | P | – (no About tab) | ~ (no redundancy risk, F16) | ~ |
| Datastore | P (array side) | P | – (no used/free, F70) | P | P | – (no VMFS/PSP) | P | ~ (DS cluster crumb has no page) |
| OCP PVC | ~ (latency only, no IOPS/MB/s, F73) | P | P (space) | n/a | ~ (pods not linked) | P | ~ | ~ |
| `/ocp` list | n/a | P | – (no used % column) | P | P | n/a | P | – (cluster, namespace, array, pod plain, F52) |

### 2.4 Arrays and LUNs

| Object | Total chart | Normal / peak | Capacity trend | Members with totals | Who uses it | Config facts | Problems | Up/down |
|---|---|---|---|---|---|---|---|---|
| Array list | n/a | ~ | P (full-in) | – (no totals row, F55) | n/a | n/a | ~ (27/32 "to look at") | P |
| Array PowerMax | – (F30) | ~ (two normals, F54) | P | ~ (SG size reads as PB, F31; FE IOPS "–", F46) | P | P | P | ~ (replicated SGs go to lists, F40) |
| Array ONTAP | – | ~ | P | ~ (135 vs 136, F32) | P | – (no ONTAP version/model, F48) | P | ~ (no Nodes/Aggregates tab, F49) |
| Array PowerFlex | – | ~ | ~ (growth shown in bytes, F47) | ~ (30 vs 32) | ~ (SDC state "–", F48) | – | P | ~ (SDC and PD plain, F92) |
| Array load | – | ~ (range picker ignored, F68) | n/a | ~ (LIF and port listed twice) | n/a | n/a | ~ (pools left out of verdict) | ~ (404 node link, F102) |
| LUN list | n/a | ~ ("max 5m" = now, F38) | n/a | – (no read latency, no totals, F39) | ~ (datastore not linked) | P | ~ ("Unused" with I/O, F28) | ~ (SG goes to list) |
| LUN / device | ~ (PowerMax latency only) | ~ (learning vs 4-week) | n/a | ~ (whole-VM IOPS, F43) | P | P | ~ | ~ (no back link, no SRP name, F56) |
| NetApp NVMe namespace | – (array numbers not read, F44) | – | n/a | ~ | P | ~ | ~ | ~ |
| NVMe paths | – | – | n/a | ~ | P | P | ~ (not grouped by host, F53) | ~ (arrays plain) |
| Decommission | n/a | n/a | n/a | ~ (first 500 of 12,034, F50) | P | P | P | P |

### 2.5 PowerMax objects

| Object | Total chart | Normal / peak | Capacity trend | Members with totals | Who uses it | Config facts | Problems | Up/down |
|---|---|---|---|---|---|---|---|---|
| Storage group | P (Graphs tab, no band) | P | – | ~ (sorted by id, F95) | ~ (whole-VM IOPS, F85) | ~ (host I/O limit not read) | ~ (SLO unused, F90; no stale flag, F83) | P |
| SRP | – (no IOPS/MB/s, F87) | ~ (no band) | ~ (About tab only, F88) | ~ (subscribed ≠ sum of SGs, F89) | – (no VMs/hosts) | – (no disk/RAID/DRR) | ~ (ignores slow SG, F80) | ~ (not searchable) |
| Director | – (F87) | ~ | n/a | ~ (whole-object numbers, F93) | – | – (About empty, F98) | ~ (ignores served slow SG, F81) | ~ (not searchable) |
| FE port | ~ (0 charts on default tab) | P | n/a | ~ | P | ~ (no speed, no IOPS, F98) | ~ | ~ (no zones; search opens MDS port, F91) |
| Initiator group | P (SG charts) | P | n/a | P | P | ~ | P | ~ (not linked from array or host) |
| Masking view | P | P | n/a | ~ (shared-port context missing, F94) | P | ~ (port group has no page) | P | P |

### 2.6 NetApp objects

| Object | Total chart | Normal / peak | Capacity trend | Members with totals | Who uses it | Config facts | Problems | Up/down |
|---|---|---|---|---|---|---|---|---|
| Aggregate | ~ (IOPS only, no MB/s, no r/w latency, F64) | ~ (no band) | – (growth all 0) | – (no totals, F72) | P | – (no RAID/disk, F75) | ~ (worst volume not linked, F60; CP not in verdict, F76; disks vs headroom, F104) | P |
| Volume | P | P | – (no space chart, F74) | P | P | ~ (no efficiency/tiering) | P | P |
| Volume (NVMe/Trident) | – (F61) | – | – | – | – (no PVC) | – | – | – (empty cells link to a 400, F62) |
| Node | ~ (CPU only; no IOPS/MB/s/latency) | P | n/a | ~ ("Now on" blank, F63) | n/a | – (no HA partner/model, F69) | P | ~ (no takeover-impact action) |
| SVM | ~ (IOPS > array, F58) | ~ | – | – | P | ~ | ~ | P |
| FC LIF | P | P | n/a | P | P | ~ (no speed) | P | P |
| igroup | ~ | ~ | n/a | P | P | – (OS type, ALUA) | ~ | P |
| FC port | – (no page of its own, F102) | ~ | n/a | – | – | – | ~ | – |

### 2.7 PowerFlex objects

| Object | Total chart | Normal / peak | Capacity trend | Members with totals | Who uses it | Config facts | Problems | Up/down |
|---|---|---|---|---|---|---|---|---|
| System | ~ (IOPS only, no MB/s) | ~ | – | ~ | – (no OCP clusters) | – (no version) | ~ (disagrees with array page, F82) | ~ (search opens a list) |
| Protection domain | ~ (write only) | ~ | – | ~ | – | – (no fault sets) | ~ (copies system numbers, F101) | ~ (not searchable) |
| Pool | ~ (no MB/s) | P | ~ (About only; raw < used, F84/F108) | ~ (capped at 300 rows) | – ("VMs 0", F86) | ~ | P | P |
| SDS | – ("No numbers", F96) | – | n/a | ~ | n/a | – | – | P |
| SDC | – | – | n/a | P | – (no OCP node link) | ~ (no version) | – | ~ (not searchable) |
| Volume | P | P | – | P | – (OCP consumer missing, F86) | ~ (no QoS limits) | P | P |

### 2.8 Fabric

| Object | Total chart | Normal / peak | Capacity trend | Members with totals | Who uses it | Config facts | Problems | Up/down |
|---|---|---|---|---|---|---|---|---|
| Fabric A/B per site | – (F131) | – | – (no port runway) | ~ (site cards repeat fabric numbers, F129) | – (no busiest hosts/FIs) | P | ~ | P |
| MDS switch | – (F131) | – | ~ (free ports only in inventory) | ~ (counts disagree, F134) | ~ | – (hardware not read) | P | ~ (FI names plain, F138) |
| MDS port | P | P | n/a | ~ (VM totals, not per port, F130) | P | ~ (no zones, FCID, port-monitor policy) | P | P |
| Port-channel | ~ (one member's bytes, F128) | ~ | n/a | ~ (no totals) | P | ~ | – (no imbalance flag) | P |
| UCS FI | – | – | n/a | ~ (login ports contradict the PC, F127) | P | – (no model/firmware) | P | ~ (no domain page or list) |
| MDS zone | n/a | n/a | n/a | P | – (no IG/MV/SG served) | ~ (no active state, no last change) | P | ~ (not searchable, no zoneset crumb) |
| Flows / paths | n/a | ~ (multiple only, no ms) | n/a | – (no per-port totals) | P | n/a | P | ~ (`/paths` has no links, F133) |
| Switch inventory | n/a | n/a | n/a | P | n/a | – (model, serial, PSU, licences) | n/a | P |

### 2.9 Capacity and protection

| Object | Total chart | Members with totals | Reconciles | Links |
|---|---|---|---|---|
| Estate capacity | – (F120) | – | – (65 pools vs 26+48+SRPs, F107; 12 vs 20 vs 35 PB, F109) | ~ (pools go to forecast, not object pages) |
| Reclaim | n/a | – | – (21 devices missing, F110) | – (datastore → LUN page, F113) |
| Replication | – (no lag history) | – | – (PVs counted twice, F118) | – (SnapMirror volumes plain) |
| Ransomware | n/a | n/a | n/a | – (raw event codes, Jan 1 date, F103) |

---

## 3. Findings by severity

**Verdict:**
- **C** = confirmed
- **C(p)** = confirmed in part (the note says which part)
- **U** = unverified

Overlap with in-flight work is noted where it could apply.

### High

| ID | Page | What | Expected | Evidence | V | Fix hint |
|---|---|---|---|---|---|---|
| F3 | /incidents/:id (port) | Slow drain on array-facing mds-a-03 fc9/13 (PowerMax 745 FA-3D:4) says "Blast radius: nothing mapped" | Blast radius = hosts/VMs zoned to the attached target port, with the device linked | SS/incidents/incident_365b_nothing_mapped.png | C | Incident blast-radius resolver: FLOGI → array port → zones → hosts |
| F4 | /incidents, /investigations | Blast radius is the whole array: 2,270 VMs vs 227 affected; Investigations sorts by it | Show "affected 227" first and "reachable 2,270" as context; sort by affected | SS/incidents/incident_0b6b_227_vs_2270.png | C | Union of signals' affected VMs; InvestigationsPage sort key |
| F5 | Home, incident, /sources | Arrays called "25 min old" while Sources shows stream data 40–74 s old | Stale decided per array from the last sample | SS/sources/sources_telemetry_setting_poll.png | C | Stale calculation per array, not per Unisphere instance |
| F6 | /report | "1 pool full within 30 d", "0 within 90 d" | Cumulative buckets | SS/report/report_capacity_0_in_90d.png | C | report.go ~1194: buckets are exclusive |
| F7 | /report | Top 3 root causes (UCS FIs) link to /arrays/ucs-dc19 etc. → 404 | /fabric/fi/<dom>/<side> | SS/arrays/arrays_ucs_dc19_404.png | C | ReportPage cause→URL: use the shared helper |
| F1 | /advisories, /sources, /rollouts, /switch-inventory | NX-OS versions differ (9.3(9)/9.4(2) vs 9.3(2)/8.4(2c)); critical advisory and EOS row may be false alarms | One version source | SS/advisories/advisories_mds.png | C | Advisories and Sources read the switch-inventory version; check the demo seed |
| F2 | /advisories vs /interop | Advisories says ESXi/HBA are "not polled"; Interop knows 2,540/2,540; VMSA-2026-0021 matches nothing | One shared version resolver | SS/advisories/advisories_not_polled.png | C(p): ONTAP 31 vs 1 is partly a scope difference | advisories*.go uses the interop resolver |
| F26 | /vms | Cause card shows 3 Warning FI causes of 15 VMs first; the 227/204-VM Critical causes sit behind "Show all 83" | Sort by severity, then VMs affected | SS/find/vms_causes_all.png | C | VmList cause sort + API grouping |
| F27 | /vms/…/hana-prd-01 | "Healthy, all 13 steps fine" under a stale-array banner | Verdict "Unknown, data 25 min old"; stale steps greyed | SS/find/_vms_vcsa-prod-01_hana-prd-01.png | C (may touch VM checklist work in flight) | VmAnswer, Diagnosis, Stale |
| F28 | /luns, /luns/:naa | LUN 0011E labelled "Unused" at ~1k IOPS; "Its users feel it" with no users | Never "Unused" when IOPS > 0; name the initiators | SS/find/_luns_naa.60000970000197900412533030313145.png | C | LUN usage classification |
| F29 | /hosts/…/esx-r25-15 Paths | Total < DAVG; AO 114 + ANO 2 ≠ 120; three different LUN counts | Total = DAVG + KAVG; counts reconcile | SS/find/host_tabs_Paths.png | C | HostPaths.tsx + host paths handler |
| F30 | /arrays/:name | No array-level chart (IOPS, MB/s, r/w latency, WP%) | Performance block with normal band and limit | SS/find/_arrays_000197900412_platform_powermax.png | C | ArrayPage + aggregate series endpoint |
| F31 | /arrays/000197900412 | SG Size column adds up to ~6 PB on a 952 TB SRP | "Provisioned" vs "Allocated" columns, totals row | SS/find/_arrays_000197900412_tab_capacity_platform_powermax.png | C | SG size field, dedupe of shared devices |
| F57 | /o/vcenter | Cluster "Slow VMs" column sums to 50; verdict says 433; PROD-ORA page says 227 | GROUP BY over all slow VMs | SS/obj/vcenter-tab-clusters.png | C | obj_vmware.go objVCenter ~435 |
| F58 | /o/netapp-svm | SVM 570k IOPS > array 361k | One IOPS definition and window | SS/obj/svm.png | C | arrays.go vs obj_netapp.go |
| F59 | /o/netapp-aggr | "Worst volume latency" 6.3 ms vs 7.8 ms on the array page (average vs write) | Same metric, labelled | SS/obj/aggr-tab-graphs.png | C | obj_netapp.go lat spec |
| F60 | /o/netapp-aggr (svm, igroup) | Verdict doesn't name or link the worst volume; it is row 26/71; "Rose at" empty | Linked culprit; sort by latency | SS/obj/aggr-tab-volumes.png | C | Verdict Href; ObjTable.SortBy |
| F61 | NetApp volume/SVM (NVMe) | Trident volumes empty: size 0, no aggregate/node/namespaces/PVC | Namespaces, subsystem, size, aggregate, node, "Used by PVC" | SS/obj/svm-ocp.png | C | objNetAppVolume/SVM + topology |
| F64 | /o/netapp-aggr | Only IOPS total: no MB/s, r/w latency, band or days-to-full | Total tiles and charts with band and limit; growth and days-to-full | SS/obj/aggr-tab-graphs.png | C | objNetAppAggr specs |
| F80 | /o/pmax-srp | "Normal" while member SG_GEN_09 is at 5.7 ms; array health "70 poor" | Verdict rolls up member problems | SS/obj/_o_pmax_srp_array_000197900523_srp_SRP_1__ob-tab-graphs.png | C | objPmaxSRP Problems |
| F81 | /o/pmax-director, pmax-port | "Normal" while a served SG is slow | "Busy fine; SG_GEN_09 slow; not this director" | SS/obj/_o_pmax_director_array_000197900523_director_FA_1D__ob-tab-about.png | C | objPmaxDirector/Port |
| F82 | /o/pflex-system vs /arrays/pflex-dc1 | "Normal" vs "Health 70 poor"; different normals | One verdict, or merge the pages | SS/obj/peek__arrays_pflex_dc1_platform_powerflex.png | C | obj_powerflex.go uses array health |
| F83 | all PowerMax /o/ pages | No stale notice and a green verdict while unis04 is stale | Stale banner; verdict "?" | SS/obj/_o_pmax_sg_array_000197900523_sg_SG_HANA_PRD.png | C | ObjPage.Stale + Stale.tsx |
| F84 | /o/pflex-pool | Raw 6.0 TB vs used 185 of 253 TB | Raw ≥ usable ≥ used | SS/obj/_o_pflex_pool_pool_pool_ssd_01_system_pflex_dc1__ob-tab-about.png | C | obj_powerflex.go:170 raw_bytes, units |
| F85 | /o/pmax-sg | "Busiest VM 2.6k IOPS" on a 2.1k IOPS SG (whole-VM IOPS) | Per-SG share, or relabel | SS/obj/_o_pmax_sg_array_000197900523_sg_SG_HANA_PRD__ob-tab-vms.png | C | objPmaxSG VM table |
| F86 | pflex volume/pool/SDC | "VMs 0, None"; LUN page shows the OCP PVC; SDCs not matched to OCP nodes | "Who uses it" with PVC, pod and node | SS/obj/_o_pflex_volume_system_pflex_dc1_volume_k8s_2eb0ca55_4__ob-tab-vms.png | C | OCP consumer table; SDC→node match |
| F102 | /o/array-load | Top problem links to /o/netapp-node?node=ntap-01-08 → 404 | A port page, or an existing node page | SS/perfcap/netapp_node_notfound.png | C | obj_arrayload.go; netapp-fcport kind |
| F103 | /ransomware | ARP events all show raw "arw.volume.state"; one dated "Jan 1 00:00"; volumes not links | Plain text, severity, real times, links | SS/perfcap/ransomware_arp_events.png | C | RansomwarePage + EMS handler |
| F104 | /health vs aggregate page | "Disks 124% of optimal" vs disk busy 20% (normal 22%) | Call it "headroom"; explain why it is over 100% | SS/perfcap/obj_o_netapp-aggr_cluster_ntap-01_aggr_aggr2_04.png | C | HealthPage wording; aggregate verdict |
| F105 | aggr, SRP, director, port, pflex-pool | No total chart row with band and limit | First row of total charts | SS/perfcap/obj_o_pmax-srp_array_000197900597_srp_SRP_1.png | C(p): aggregate has an IOPS total; port has MB/s detail | ObjectPage "Totals" row |
| F127 | /fabric/fi/ucs-dc2/A, switch Connected | FI uplinks are a port-channel to mds-a-03, but vHBAs log in on physical ports of 3 switches; FI list ≠ "Via" column; a VIC logs in directly | Hosts behind an FI log in on the PC; one model | SS/fabric/fi_servers_login_ports.png | C (demo estate, outside the ISL fix) | sim/estate.go, fabric.go, SwitchConnected |
| F128 | /top-ports, port-channel card | PC bytes ≈ one member; busy % against the bundle | Sum of members; busy = sum / bundle speed | SS/fabric/topports_pc118.png | C | Port-channel aggregation; PortTraffic |
| F129 | /fabric | Site cards repeat fabric-wide counts; problem ports taken from the first site; DR shows red because of a maof switch | Count per site | SS/fabric/fabric_cards.png | C | FabricPage.tsx ~244/250/344 |
| F130 | MDS port card | Busiest VMs ~370 MB/s on a 157 MB/s HBA link | Per-path share, or "VM total"; totals row | SS/fabric/fc2_26_vms.png | C | PortLoad.tsx |
| F131 | switch, FI, fabric | No aggregate traffic chart | Rx/Tx, busy, TxWait, with normal band and peak | /fabric/mds-a-01 canvas = 0 | C | PortTraffic with sum query; new endpoints |

### Medium

| ID | Page | What | Expected | Evidence | V | Fix hint |
|---|---|---|---|---|---|---|
| F8 | Home, Report, incidents, failure-pairs, advisories, defchanges, interop, impact | Object names open lists or unrelated pages | `/o/` object pages, list as secondary | SS/home/home_arrays_links.png | C | Shared objectHref in infraLinks.ts; API Link fields |
| F9 | /incidents/:id | No chart | Root metric ±2 h with band, limit and markers | SS/incidents/incident_0b6b_227_vs_2270.png | C | IncidentsPage + obj metrics |
| F10 | Home, Report | Issues 38 / problems 87 / incidents 44 / root causes 63, unexplained | One hierarchy with a "how counted" line | SS/home/home_top.png | C | Home.tsx, openProblems.ts |
| F11 | /sources | No Harvest or kuparashit/vCenter rows | Per-cluster Harvest age; inventory file age | SS/sources/sources_collectors_versions.png | C | Sources handler |
| F12 | /sources, /events | Setting "poll" while the cycle says "stream"; Unisphere 10.1 vs 10.5 | Configured mode shown; one version | SS/sources/sources_telemetry_setting_poll.png | C(p): Events text not rechecked | SourcesTelemetry.tsx |
| F13 | /impact (FI) | "Safe" without checking surviving-FI uplink and port-channel load | Survivor busy % now and at peak | SS/impact/impact_fi_dc19B_safe.png | C | Impact handler; reuse What-if load model |
| F14 | /impact vs /failure-pairs | Fabric picker has no site | Group by site (maof/fn/dr A/B) | SS/failure/failure_pairs_onehba.png | C | ImpactPage picker |
| F15 | /failure-pairs | Trivial fabric+HBA pairs first; single points merged into one cell | Hide one-HBA pairs by default; one point per line | SS/failure/failure_pairs_onehba.png | C | FailurePairsPage |
| F16 | /o/vm-cluster | "Normal" while Two failures lists NA-SQL first | Redundancy line in the verdict | /o/vm-cluster NA-SQL | C | objVMCluster |
| F17 | /migrations/:id | "0.517948717948718%"; 33 VMs missing from tiles; raw ISO time | 52%, a Gone tile, a formatted time | SS/migrations/migration_done_float.png | C | MigrationPage |
| F18 | /report | Optics 2 vs 4; worst-24h table repeats "now"; "–" for UCS unexplained | One count; drop the duplicate | SS/report/report_congestion_fc9_13.png | C(p): the 24h table may overlap in-flight work | ReportPage |
| F32 | /arrays vs array page | 16 vs 18 SGs, 135 vs 136, 30 vs 32, 22 vs 21 | Same counts | SS/find/_arrays.png | C | Shared count function |
| F33 | /vms | Tile 14 opens a list with 15; chips 8 + "+9" ≠ 15 | Counts match | SS/find/_vms_problems_1_tile_fabric.png | C | VmList kpi math |
| F34 | /vms?slow=1 | Only 200 of 719 shown; no CSV | Paging and CSV | SS/find/_vms_slow_1.png | C | VmList.tsx:357 |
| F35 | /vms tile | "2 HBAs down" opens /fabric | A filtered HBA/host list | link list | C | VmList.tsx:306 |
| F36 | /vms?view=hosts | No perf or health columns; 2,456 LUNs (over the ESXi 1,024 limit) not flagged | DAVG, IOPS, MB/s, slow VMs; flag the limit | SS/find/_vms_view_hosts.png | C | hostCol + hosts list API |
| F37 | /vms, /luns, /arrays | ×N, Health 0–100, "60?", "43 of 135" unexplained | Headers, tooltips, units | SS/find/_arrays.png | C | Term.tsx |
| F38 | /luns, host | "max 5m" always equals now | Hide it, or show the 24 h peak | /luns rows | C | Stats.tsx |
| F39 | /luns | SG goes to a list; datastore plain; no read latency or totals | SG and datastore pages; columns | SS/find/_luns.png | C | LunList |
| F41 | VM/host path strip | Multi-array card is plain text; tick shown while the array is at fault | Links; tone from the worst array | SS/find/_vms_vcsa-prod-03_app-na-throttle.png | C(p): tone not verified | SanPath.tsx |
| F42 | VM app-na-throttle | Two normals; QoS cap new but "nothing changed" | One normal; QoS policy changes in the feed | VM page text | C (could touch VM time-window work) | VmAnswer, change feed |
| F43 | /luns/:naa | Device 15 ms > VM 11 ms; VM IOPS 3.5k vs LUN 987; "Normal" column has no unit | Same window; per-LUN share; totals | SS/find/_luns_naa.60000970000197900412533030313033.png | C | LunPage |
| F44 | NVMe namespace LUN | Array numbers "–"; two different VM load figures | Harvest namespace counters | SS/find/_luns_uuid.e447382bf350fdbe79540f476f42b668.png | C | Harvest template + LUN load |
| F45 | PowerFlex LUN | "VMs ask for more than the array sees" (6x) unexplained | Explain; show the share | LUN page text | C | LunPage |
| F46 | array Front end tab | IOPS "–"; peak = now; badge 16 vs 12 rows | Real IOPS, peak, totals | SS/find/_arrays_000197900412_tab_frontend_platform_powermax.png | C (badge part is in flight) | PortLoad; Unisphere FE IOs |
| F47 | pflex capacity tab | Growth "2 B/day" | GB/TB per day | SS/find/_arrays_pflex-01_tab_capacity_platform_powerflex.png | C | Unit formatter |
| F48 | pflex/NetApp array header, SDC tab | SDC State and Version "–"; no ONTAP/PowerFlex version | Read them | pflex hosts tab | C | powerflex collector, Harvest |
| F49 | /arrays/ntap-01 | No Nodes/Aggregates tab | New tab with links | SS/find/_arrays_ntap-01_platform_ontap.png | C | ArrayPage ontap tabs |
| F50 | decommission | 23k px tall; first 500 of 12,034 devices; "team team" | Paging, filter, export | SS/find/_arrays_000197900412_decommission.png | C | DecommissionPage |
| F51 | host page | 0 charts; no ESXi build; RDM mixing unexplained | Host chart, build, split | SS/find/_hosts_vcsa-prod-03_esx-r25-15.png | C | HostPage |
| F52 | /ocp | Claim 8.9 ms > array "worst" 7.5 ms; no used %; no links | Consistent worst; column; links | SS/find/_ocp.png | C | OcpPage, arrays aggregation |
| F53 | /nvme | Arrays plain; "4 paths" hides a host with no redundancy | Group by host; links; latency | SS/find/_nvme.png | C | NvmePage |
| F62 | ntap-ocp SVM | Empty aggregate/node cells link to an HTTP 400 | No link when empty | SS/obj/svm-ocp.png | C | cLink empty check |
| F63 | /o/netapp-node | LIF "Now on" blank | Same fallback as the LIF page | SS/obj/node-tab-ports.png | C | obj_netapp.go ~981 |
| F66 | aggr/volume/datastore VM tables | "Uses it through" datastore is plain text | Link it | SS/obj/aggr-tab-vms.png | C | VM table builder |
| F67 | /o/vcenter | "433 slow" links to one VM; no More link; no Up; counts not links | List link, More, Up | SS/obj/vcenter-tab-vms.png | C | objVCenter |
| F68 | /o/array-load | Range ignored; pools at 131% left out of verdict; LIF and port listed twice | Honour or hide the range; include pools | SS/obj/arrayload-tab-pools.png | C | obj_arrayload.go |
| F69 | /o/netapp-node | No node IOPS/latency, HA partner or takeover impact | Add them | SS/obj/node-tab-ports.png | C | objNetAppNode |
| F70 | /o/datastore | No used/free/trend; no path state | Capacity tiles; paths table | SS/obj/datastore-tab-hostsandports.png | C | objDatastore |
| F71 | /o/vm-cluster | VM latency only; no IOPS or datastore capacity; no About tab | Add them | SS/obj/vmcluster-tab-datastores.png | C | objVMCluster |
| F72 | all /o/ tables | No totals row | Server-side Totals + tfoot | SS/obj/svm-tab-volumes.png | C | obj.go ObjTable; ObjectPage ~171 |
| F73 | /o/ocp-pvc | No IOPS/MB/s; "Why slow" opens a list | Namespace ops; a diagnosis | SS/obj/pvc.png | C(p): volume link and pods line do exist | obj_ocp.go |
| F87 | SRP, director, PD, system, SDS, SDC | No total IOPS/MB/s/latency | Totals with band | SS/obj/_o_pflex_pd_pd_PD_A_system_pflex_dc1__ob-tab-graphs.png | C | obj_powermax/powerflex specs |
| F88 | SRP, pflex pool | Capacity only on About; Capacity action goes to global /capacity | Header tile, limit line, pool forecast link | SS/obj/_o_pmax_srp_array_000197900523_srp_SRP_1.png | C | usedb Limit; Actions href |
| F89 | SRP | Subscribed 1.3 PB ≠ SG sum 1.74 PB | Reconcile, or explain | SS/obj/_o_pmax_srp_array_000197900523_srp_SRP_1__ob-tab-about.png | C | capFacts vs pmaxGroupsTable |
| F90 | SG_GEN_09 | Array ×6.3 "slow" vs SG ×5.4 "worth a look"; Diamond SLO ignored | One normal; SLO in the verdict | SS/obj/peek__arrays_000197900523_platform_powermax.png | C | obj_pmaxslo.go |
| F91 | /api/search | SRP, PD, SDC, zone, PG not found; FE port opens the MDS port; pflex-dc1 opens a list | Index them; array hits open the array | /api/search results | C | topology search index |
| F92 | pflex/PowerMax array tabs, pmax-port | SDC and PD plain; no IG/MV table; no zones on the port | Links and tables | crawl | C | ArrayPage; objPmaxPort zones |
| F93 | pmax-port/director | "Through it" tables show whole-object numbers; stacked counts | Label or share; one count line | SS/obj/_o_pmax_port_array_000197900523_port_FA_1D_3A4__ob-tab-about.png | C | Titles and notes |
| F94 | mview, IG | 45 MB/s vs 817 MB/s with no context | "Ports shared with 6 PGs" | SS/obj/_o_pmax_mview_array_000197900523_name_SG_HANA_PRD_HANA_MV.png | C | obj_pmax_masking.go |
| F95 | SG devices, pool volumes | Sorted by id with "–" rows first; capped at 300 | Busiest first; paging; totals | SG_HANA_PRD_RDM | C | ORDER BY; limit |
| F96 | /o/pflex-sds | "No numbers"; "–" cells unexplained | SDS load, rebuild cost | SS/obj/_o_pflex_sds_sds_sds_01_system_pflex_dc1.png | C | objPflexSDS |
| F106 | health/headroom/neighbours/node/aggr | Same headroom shows 111/115/120% (different windows), mostly unlabelled | Window label on every value | /health, /capacity?view=headroom | C | format.ts helper |
| F107 | /capacity | 65 pools vs 26 + 48 + SRPs | One count | chips | C | Capacity API |
| F108 | pflex-pool SP_DISK | Raw 6 TB < used 112 TB | Same as F84 | About tab | C | Same as F84 |
| F109 | /capacity owners | 35 PB and 34 PB in one sentence; written 20 > used 12 | Reconcile | owners line | C | OwnersView |
| F110 | owners vs reclaim | 21 unmasked devices missing from Reclaim | Same set | cards | C | Shared unused-device query |
| F111 | perf/capacity/reclaim pages | SG names go to /luns?group= | /o/pmax-sg | heatmap links | C | sgHref in links.ts |
| F112 | neighbours/decay/capacity/health/checks | Pools, directors, ports, nodes plain or go to array tabs | `/o/` links | link dumps | C | links.ts |
| F113 | replication/ransomware/neighbours/workload/reclaim | Volumes, datastores, hosts, VMs go to lists or plain text | Object pages | link lists | C | netappVolumeHref, datastoreHref |
| F114 | /array-ports | 404 in the running build; tab bar lost on /o/array-load | Route inside the hub | SS/perfcap/array_ports_404.png | C (source already fixed; redeploy) | pages.ts:50 |
| F115 | /o/array-load | IOPS "–"; "Peak 24h" with a range picker; no limit column | IOPS, range, limit | page | C(p): the busy count is consistent | obj_arrayload.go |
| F116 | /decay | "Steady" on all rising rows | still rising / levelled / recovering | SS/perfcap/decay_full.png | C | DecayPage |
| F118 | /replication | PVs counted twice (1,481 + 1,481); no RPO; no destination link | Dedupe; RPO; links | SS/perfcap/replication_full.png | C | protection.go |
| F119 | capacity groups | PowerFlex pool listed as an SG; arbitrary shared owner | Exclude it; "358 namespaces" | rows | C | GroupsView |
| F120 | /capacity | No chart; no totals; Holds "–"; mixed 5,302 rows | Trend chart, totals, sorting | SS/perfcap/capacity_overview_full.png | C | CapacityPage uPlot |
| F121 | /heatmap | 14/15 rows are bare k8s volumes | PVC/namespace; group by pool | SS/perfcap/heatmap_full.png | C | HeatmapPage |
| F122 | SRP/aggr/port/director/SG | Config facts missing; SG host I/O limit not read | Facts on the header | SS/perfcap/obj_o_pmax-srp_array_000197900597_srp_SRP_1.png | C | Facts/Metrics |
| F132 | /top-ports | PC members say "nothing logged in"; FI not linked | "Member of PC118 → FI" with a link | SS/fabric/topports_pc118.png | C | TopPortsPage:44 |
| F133 | /flows vs /paths | Two pages, different counts; /paths has 500 rows, no links | Merge; paging | /paths 16,028 px | C | FlowsPage tab |
| F134 | /fabric/mds-a-01 | 8 vs 6 problem ports; 900 vs 208 flows; health warns missing on /switch-health | One definition per count | SS/fabric/switch_health_full.png | C | SwitchPage KPIs |
| F135 | congestion vs switch health | Credit loss 3 vs 1 vs none | One counter | rows | C | congestion.go |
| F136 | fabric hub | Port totals 5,909 / 5,967 / 5,889; windows from 15 min to 4 weeks | Same totals; window in every header | page headers | C | Shared RangePicker |
| F137 | /fabric-map | ISL-only map is empty here; "459 FI uplinks" vs 318 | Draw FI→MDS port-channels | SS/fabric/fabric_map_full.png | C (separate from the demo-ISL fix) | FabricMapPage |
| F138 | FI pages | Not in menu, no list; names plain elsewhere | Links, list, domain crumb | link lists | C | pages.ts, SwitchConnected:108 |
| F139 | congestion/optics/port-normals | Array port links go to the port list or overview | `&port=` highlighted | link lists | C | ArrayLink.tsx |
| F140 | /devices | "In no zone 319" vs "1 device" | Count only the real one | page | C | DevicesPage |

### Low

| ID | Page | What | Expected | Evidence | V | Fix hint |
|---|---|---|---|---|---|---|
| F20 | /wall | Unlinked; 29 d vs 30 d; 86 vs 87 | Link under System; same rounding | SS/wall/wall.png | C | wall.ts |
| F22 | /tuner, /defchanges | Shows config keys (`api.tuner.min_verdicts`) | Settings path with a link | page text | C | TunerPage, DefChangesPage |
| F23 | /migrations | "‹ Arrays" back link | Remove it | page | C | MigrationPage |
| F24 | /gameday | "other VMs on … complain" placeholder | Fill it or hide the case | page | C (may overlap game-day work) | GamedayPage |
| F25 | Report, Home, migrations | Mixed time zones and raw ISO | One zone label | Home row | C | fmtTime |
| F40 | array Replication tab | SG goes to a list; remote array link has no platform | `/o/pmax-sg`; `?platform=` | links | C | ArrayPage |
| F54 | array SG tab | Two normals (0.8 vs 0.7 ms) | One source | page | C | ArrayPage |
| F55 | /arrays | No totals; VAST promised but absent; 27/32 flagged | Totals; tighter flag | SS/find/_arrays.png | C | ArrayPage list |
| F56 | LUN, VM pages | No crumb back to the list; SRP link without a name | Crumbs; `srp=` | links | C | LunPage, VmPage |
| F74 | /o/netapp-volume | No space chart or efficiency facts; LUN QoS blank | Add them | SS/obj/volume-tab-luns.png | C | objNetAppVolume |
| F75 | /o/netapp-aggr About | Node, Size, Free only; "1 volumes" | RAID/disk facts; plural | SS/obj/aggr-tab-about.png | C | Facts |
| F76 | aggr1_28 | CP 98% not in the verdict; b2b has no time base | Add to verdict; "per min" | SS/obj/aggr28-tab-graphs.png | C(p): y-tick issue not checked | Verdict lines |
| F77 | /o/lun-vms | Dead end | Redirect to the LUN | SS/obj/lunvms.png | C | Router |
| F78 | /o/vast-* | Bare not-found | Search/back links; "no VAST source" | SS/obj/vast.png | C | ObjectPage error state; sansim VAST |
| F79 | /o/datastore | Lowercase platform; plain DS-cluster crumb; peak vs normal | Consistent | SS/obj/datastore.png | C | objDatastore |
| F97 | /o/mds-zone | No zoneset/VSAN crumb; no IG/MV/SG served; no last change | Add them | SS/obj/peek__o_mds_zone_fabric_A_fsite_maof_vsan_10_name_z_esx_r04_02_hba0_0523.png | C(p): wrong-switch claim not reproduced | objZone |
| F98 | director/port About | No emulation, speed or IOPS | Facts | API | C | Unisphere fields |
| F99 | SRP/pflex charts | Legends unsorted; chart and table rank differently | Sort by value | SS/obj/_o_pmax_srp_array_000197900523_srp_SRP_1__ob-tab-graphs.png | C | ObjectPage ~287 |
| F100 | SRP crumb, port tile | "PowerMax PowerMax"; "29% of full 100%" | Dedupe; show limit | header | C | obj_powermax.go:401 |
| F101 | /o/pflex-pd | Copies system numbers | Say so; PD-specific data | tiles | C | objPflexPD |
| F123 | /workload | Distance/Impact have no visible unit; "open" goes to lists | Units; object links | page | U (tooltips exist) | WorkloadPage |
| F124 | Perf hub | Replication/Ransomware under Performance; tab bar cut at 1440 px | Protection hub; tabs wrap | SS/verify/decay_top.png | C | pages.ts, styles.css |
| F125 | /reclaim | "Back x of y" unexplained; 451/453 "Check" | Column help; split by reason | page | C | ReclaimPage |
| F141 | /switch-health | Matrix shows dots only; "7 pass" heading over 12 | Values in cells | SS/fabric/switch_health_full.png | C | SwitchHealthPage |
| F142 | /optics | Header leaves out trending and error rows | Split counts | page | C | OpticsPage |
| F143 | /flows | No normal in ms; no r/w split; no totals | Add them | row | C | FlowsPage |
| F144 | /zones | No smart-zoning roles; no list of A/B-only zones | Column and diff list | page | C | ZonesPage |

---

## 4. Work packages

Ordered by value for a SAN admin during an outage. None of them touches the in-flight items listed at the top.

### WP1: Trust the screen in an outage (stale data and blast radius)

**Findings:** F5, F27, F83, F3, F4, F26, F28

**Files:**
- `internal/api` stale computation (per array, from the last sample time)
- `internal/api/obj.go` (`ObjPage.Stale`)
- `web/src/components/Stale.tsx`
- `web/src/pages/ObjectPage.tsx`
- `VmAnswer.tsx`, `components/Diagnosis.tsx`
- the incidents blast-radius resolver (port kind: FLOGI → array port → zones → hosts/VMs; blast radius = union of the signals' affected VMs)
- `IncidentsPage.tsx`, `InvestigationsPage.tsx` sort key
- `VmList.tsx` cause sort (crit first, then VMs)
- LUN usage classification (never "Unused" when IOPS > 0)

**Check:**
- With unis04 stale, an array streaming data is not listed as stale.
- The hana-prd-01 verdict is "?" and its PowerMax steps are greyed.
- The SG page shows the stale banner.
- INC-…365b lists the hosts zoned to FA-3D:4.
- INC-…0b6b shows affected 227 / reachable 2,270.
- `/vms` top 3 causes include the 227-VM and 204-VM causes.
- LUN 0011E is no longer "Unused".

### WP2: Fabric model and aggregates

**Findings:** F127, F128, F129, F131, F130, F132, F137

**Files:**
- `internal/sim/estate.go` (FDISC on the FI port-channel)
- `internal/api/fabric.go`, `congestion.go` (port-channel = sum of members; speed = members × speed)
- `diagnose_fi.go`
- new switch/FI/fabric total endpoints in `routes_fabric.go`
- `components/PortTraffic.tsx`, `PortChannels.tsx`, `PortLoad.tsx` (per-path share, totals row)
- `FabricPage.tsx` (fabParts site filter ~244/250/344)
- `FIPage.tsx`, `SwitchConnected.tsx`, `TopPortsPage.tsx:44`, `FabricMapPage.tsx` (FI→MDS port-channels)

**Check:**
- The FI-A vHBAs of ucs-dc2 all log in on mds-a-03 port-channel102.
- PC118 Tx ≈ sum of its 8 members, busy ≈ 91% of 256G.
- The DR card shows only mds-a-06's counts.
- mds-a-01, ucs-dc2/A and `/fabric` each draw a total chart.
- The fc2/26 VM rows add up to ≤ 157 MB/s.

### WP3: Total charts and capacity on every aggregate object

**Findings:** F9, F30, F51, F64, F87, F88, F105, F122, F120, F69, F71, F73

**Files:**
- `internal/api/obj_powermax.go` (SRP sum of SG IOPS/MB/s/r-w RT; director sum of its ports)
- `obj_netapp.go` (aggregate and node ops/data/weighted r-w latency, growth and DaysLeft)
- `obj_powerflex.go` (PD, pool, system read/MB/s; SDS; SDC sum)
- `obj_vmware.go` (cluster IOPS/MB/s)
- `obj_ocp.go` (PVC ops)
- array handler aggregate series
- `ObjectPage.tsx`: a "Totals" chart row with normal band and limit, plus capacity tile with size limit line
- `ArrayPage.tsx`, `HostPage.tsx`, `IncidentsPage.tsx` (chart of the root metric ±2 h with markers)
- `CapacityPage.tsx` (estate trend)

**Check:** every page listed in matrix 2.1 item 1 draws at least one canvas with a band. Extend the completeness test from section 2 to cover it.

### WP4: Verdicts roll up members and use one normal

**Findings:** F80, F81, F82, F90, F104, F60, F76, F68, F16, F106, F54, F59

**Files:**
- `obj_powermax.go` (SRP, director, port Problems from served SGs; SLO targets from `obj_pmaxslo.go`)
- `obj_powerflex.go` (reuse array health)
- `obj_netapp.go` (worst-volume Href; CP/b2b in verdict; write-latency label)
- `obj_arrayload.go` (pools in verdict; honour or hide the range)
- `obj_vmware.go` (failure-pair line on vm-cluster)
- one normal function shared by the array groups handler and `objMetrics`
- `HealthPage.tsx` wording plus window labels via `format.ts`

**Check:**
- SRP SG_GEN_09 → "Worth a look", with a link.
- `/o/pflex-system` and `/arrays/pflex-dc1` give the same verdict.
- SG_GEN_09 shows the same × normal on both pages.
- aggr1_02 verdict links vol_esx_network.
- Every headroom value carries its window label.

### WP5: Maintenance impact and redundancy answers

**Findings:** F13, F14, F15, F53, F69 (takeover action)

**Files:**
- impact handler (survivor uplink, port-channel and other-fabric busy % now and at the peak hour; "Safe" only when under the limit)
- `ImpactPage.tsx` (site-grouped fabric picker from `/api/sites`)
- `FailurePairsPage.tsx` (hide one-HBA pairs by default; one single point per line)
- `NvmePage.tsx` (group by host: "N of N namespaces on one controller")
- `objNetAppNode` (impact action)

**Check:**
- `/impact?kind=fi&value=ucs-dc19/B` shows the FI-A survivor load and is not "Safe" when that load is over 100%.
- The picker lists maof/fn/dr A/B.
- esx-r09-02 shows up as a host with no NVMe redundancy.

### WP6: One object-link helper, plus search

**Findings:** F7, F8, F102, F62, F111, F112, F113, F39, F40, F41, F66, F67, F92, F138, F139, F35, F49, F91, F114, F56

**Files:**
- `web/src/links.ts` / `infraLinks.ts` objectHref (sg, srp, aggr, node, cluster, fi, volume, datastore, pmax-port; array port with `&port=`); no href when the name is empty
- `ArrayLink.tsx`
- callers: Home, Report, Incidents, FailurePairs, Advisories, DefChanges, Interop, Impact, Heatmap, Decay, Neighbours, Replication, Ransomware, Workload, Capacity*, Reclaim, Health, Checks, LunList, ArrayPage, SanPath, SwitchConnected, TopPorts, Congestion, Optics, PortNormals
- API Link fields in incidents, report, failure pairs and obj tables
- `obj_arrayload.go` (NetApp FC port → LIF, or a new fcport kind)
- topology search index (SRP, director, FE port, PD, SDC, zone, PG; array hits → array page)
- ArrayPage: ONTAP "Nodes and aggregates" tab, IG/MV table
- `pages.ts`: FI list tab, `/array-ports` (then redeploy)

**Check:**
- A crawler over every page finds 0 hrefs to `/luns?group=`, `/capacity?pool=` or `/vms?…cluster=` on an object name.
- 0 links return 404/400.
- Searches for SRP_1, FA-1D:4, PD-A and z_esx-r04-02 each return their `/o/` page.

### WP7: Totals rows and "share vs whole" labels

**Findings:** F72, F95, F31, F89, F85, F43, F93, F94, F57, F58, F29, F46, F34, F50, F45, F38

**Files:**
- `internal/api/obj.go` `ObjTable.Totals`, computed over all rows
- `ObjectPage.tsx` tfoot; one "N; top M shown" line
- `objVCenter` (GROUP BY over all slow VMs)
- one IOPS definition in `arrays.go` and `obj_netapp.go`
- `objPmaxSG` (per-SG VM IOPS or relabel; busiest-first ORDER BY; no-data rows last)
- `objPflexPool` paging
- SG Provisioned/Allocated columns
- HostPaths (Total = DAVG + KAVG; counts reconcile)
- ArrayPage FE IOPS and real 24 h peak
- VmList slow paging and CSV
- DecommissionPage paging, filter and export
- LunPage share labels

**Check:**
- Add tests that the totals equal the tiles: vCenter slow column = 433; SVM ≤ array IOPS; SRP subscribed ≈ Σ SG.
- The SG busiest-VM IOPS is ≤ the SG IOPS.
- The host Total is ≥ DAVG on every row.

### WP8: Source coverage and consistent counts

**Findings:** F1, F2, F11, F12, F48, F44, F61, F86, F84/F108, F6, F10, F18, F32, F33, F107, F109, F110, F118, F119, F134, F135, F136, F140, F142

**Files:**
- `internal/api` advisories and sources (shared version/interop resolver; Harvest and kuparashit freshness rows; telemetry Setting column)
- `internal/sources/powerflex` (SDC state/version, system version, raw capacity units)
- Harvest RestPerf namespace template
- `obj_netapp.go` (NVMe namespaces/subsystems, Trident aggregate/node, `Used by` PVC)
- PowerFlex OCP consumer and SDC→node match
- `report.go` ~1194 (cumulative buckets; one optics count)
- `Home.tsx` / `openProblems.ts` ("how counted" line)
- shared count functions for arrays list vs detail, capacity pools, unused devices, `protection.go` dedupe, groups-view filter
- fabric count definitions (switch KPIs, credit loss, port universe, devices chip, optics header)

**Check:**
- The NX-OS version is identical on 4 pages.
- VMSA-2026-0021 matches 2,524 hosts.
- Sources lists 4 Harvest clusters with their age.
- The Trident volume shows size, aggregate and PVC.
- Report 30 d ≤ 90 d.
- "No copy at all" = 1,515.
- The switch header counts match the `/fabric` row and the tab badges.

**Status (branch wp8):** done: F1, F2, F6, F11, F12, F32, F48, F61, F84/F108, F86, F118,
F119, F140, F142; partly: F10 (a "how counted" line on Home, not on the Report), F18 (one optics count, no repeated VM
table, UCS "–" explained; health fails vs warns are different scopes), F33 (the tile lists its own kind; the
cause card's chips were not reproduced), F44 (namespace numbers via RestPerf `Namespace`; the two VM-load figures
remain), F107 (one row per pool on headroom; headroom still lists only pools with headroom metrics), F109 (one total,
written explained), F134 (ports-to-look-at and SAN flows labels; the three port totals remain), F135 (switch health
adds the port counters; the Health tab's syslog line is unchanged); left: F110, F136. Tests:
internal/api/wp8_counts_test.go.

### Leftovers (branch leftovers)

**Status:** done: chart y-axes sized to their labels on every uPlot chart, MB/s ticks in GB/s and TB/s (switch and
fabric totals read "500 GB/s", not "00,000 MB/s"); a change's LUN that is no longer in the map (`Gone` on each change,
e.g. naa…0111533030304646 unpresented) is named without a link on Home and What changed, and Home's brief no longer
reads a NAA's digits as an array serial; F38 (a list's "max 5m" hidden when it equals the average); F110 (Reclaim's
"Masked to no host" line: the same 7 groups, 21 devices, 11 TB as Capacity › Owners); F60 (aggregate and SVM volumes
slowest first, SVM table gains latency, empty "Rose at" hidden); F68 (array load: one row per NetApp FC port, its LIFs
nested, the port's MB/s and IOPS their sum); F136 (one port universe: Top ports "5,903 of 5,909 ports + 46
port-channels", Optics names the switch ports with no optic; Port normals names its windows); F138 (UCS domain page
/fabric/fi/<domain>: both FIs, their uplinks and every server's vHBA on each FI, linked from Fabrics, the FI list and
the FI page's crumbs). Tests: internal/api/ux_leftovers_test.go, TestLinkCheckGoneLUN, web/test/axis.test.ts.
