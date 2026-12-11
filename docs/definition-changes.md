# Definition changes: steps at an upgrade that are not real

Some source upgrades change how a number is computed. ONTAP 9.18.1, for example, changed how
`volume show-space` computes logical referenced and unreferenced capacity
(https://docs.netapp.com/us-en/ontap/release-notes/whats-new-9181.html). The chart then steps at the
upgrade, but the workload did not change, and every baseline would call the step news: an
off-normal latency, a capacity surge, a pool filling faster. SANset marks such a step as
"definition changed with upgrade X → Y, not real" for that object, and the baselines start again from it.

Code: `internal/defchange` (logic, no I/O; `rolling.go`: how each vendor upgrades),
`internal/api/defchange.go` (reads, API, MCP).
No model. No new source calls.

## How SANset knows it was upgraded

Not every system upgrades at one moment. SANset follows each vendor's own way, so each object is
marked at its own upgrade time, and the window where versions were mixed is shown on the marker.

Every poll already reads the versions and writes them as series. SANset reads them over the last
5 weeks at 10-minute steps (4 range reads), plus the topology's version history for ESXi hosts:

| Platform | Series | One upgrade per | Version |
| --- | --- | --- | --- |
| ONTAP | Harvest `node_labels` | `node` (at its giveback), and the `cluster` when its last node is done | `version` ("NetApp Release 9.18.1: ..." → 9.18.1) |
| PowerMax | `sanset_powermax_array_info` | `array` | `ucode` |
| PowerFlex | `sanset_source_info{source="powerflex"}` | `instance` (the system) | `version` |
| MDS | `sanset_source_info{source="mds"}` | `instance` (the switch) | `version` |
| ESXi | topology `versions` / What changed (kuparashit esx export `build`) | host | build ("8.0U3c") |
| Unisphere | `sanset_source_info{source="unisphere"}` | `instance` (the Unisphere server) | `version` |
| vCenter | `sanset_source_info{source="vcenter"}` (new) | `instance` | "8.0.3 build 24022515" → 8.0.3-24022515 |
| Aria | `sanset_source_info{source="aria"}` (new) | `instance` | release ("8.18.2") |
| Harvest | Harvest `metadata_component_status{version}` | `poller` | `version` |

At each step an object's version is the newest one that appeared (the lookback window holds both for
a while). The first step on the new version is the upgrade time (source time); the last step on the
old one is its start. What lies between is left out of the step test (see below).

### NetApp ONTAP: HA pair by HA pair

- How it upgrades: the automated nondisruptive upgrade (ANDU) installs the new image on every node,
  then upgrades one HA pair after the other (rolling, the default under 8 nodes) or in two batches of
  HA pairs (from 8 nodes). In a pair, the partner takes over a node's storage (takeover), the node
  reboots on the new release, gets its storage back (giveback), then the same for the partner. The
  cluster runs mixed versions until the last node is done (up to 90 days are allowed); new
  cluster-wide behaviour starts when every node runs the new release (the effective cluster version).
- What SANset does:
  - **each node** is one upgrade, at its own giveback (its first `node_labels` sample on the new
    release). Its own numbers are tested: the LUN write latency and the aggregate used space with
    `node` = that node (Harvest's node label), with that node's LUN IOPS and MB/s as the workload.
  - **the takeover is left out**: from 30 minutes before the node's last old sample to 15 minutes
    after its giveback, joined with the same span of every other node of the cluster that starts
    within an hour (the partner is taken over right after). While a node is taken over its partner
    serves both: the load moved, which is real and short, not a definition change.
  - **the cluster** is one more upgrade, when its lowest node reaches the new release (the last node
    done). Known-changes rows are cluster-wide by default (the 9.18.1 space accounting) and land here.
    Its numbers are the cluster totals; its left-out span is the last pair's.
  - a node marker at the same moment and number as the cluster's (the last node) is dropped: the
    cluster's says it.
  - The marker shows the cluster's mixed-version window: from the first node off the old release to
    the last one on the new; "still mixed since ..." while some nodes have not moved.

### A takeover is not an upgrade

A node is also taken over when it fails (panic, hardware fault) or is halted by hand, not only during an
upgrade. Only a change of that node's own ONTAP version (`node_labels{version}`) across the takeover
makes it part of an upgrade. A takeover alone never makes an upgrade or a marker, and the 30-minute pad
and the 1-hour join above only ever stretch the span of a node whose version changed, joined only with
other nodes whose version changed. So an unplanned takeover keeps its numbers: it is in the baselines,
the anomaly normals, decay, the alert-draft replay, and no window around it is left out. A node that
fails during another node's mixed-version window counts too: the alert replay only lets a node marker
explain a firing of that same node (`node` label), not of its neighbour. A node that fails right after
its own upgrade (a second takeover on the new version) is a new, real event, not part of the upgrade.

SANset shows an unplanned takeover as a real event: "node X taken over by Y (not an upgrade: version
unchanged, 9.15.1)". It reads the node state already stored, no source call: `node_labels{state}`
(`taken_over`, `waiting_for_giveback`, `down`; SANset's direct ONTAP reader writes it, and Harvest templates
that export it) or Harvest's `node_new_status` (0 = not up), with the partner from `node_labels{ha_partner}`.
It shows in the ONTAP events (`/api/ontap/events`, category `ha`: the NetApp LUN page for LUNs on that node,
the brief, the `ontap_events` tool), in `Takeovers` of `GET /api/defchanges` (every takeover in 5 weeks,
`Upgrade` true or false), and as an incident signal on the cluster (source `takeover`) while it lasts and
30 minutes after the giveback. The node state comes with the hourly inventory: a takeover shorter than the
gap between two reads may not be seen. With neither series in VictoriaMetrics no takeover is listed (and
still none is ever marked).

### Dell PowerMax: the whole array at once

- How it upgrades: PowerMaxOS is loaded director by director, then activated on all directors
  together in a few seconds; directors stay online, no failover, ports do not drop.
- What SANset does: one upgrade per array when `ucode` changes; numbers per array (storage group
  write response time, SRP used; IOPS and MB/s as the workload). 15 minutes after are left out.
- **Unisphere itself** is tracked apart: `sanset_source_info{source="unisphere"}` carries each Unisphere
  server's version. A Unisphere upgrade can change what a metric means while no array changed: it
  is one upgrade of that server, tested on the storage group write response time of all its arrays
  together (`instance`), and the marker counts for each of its arrays (`Covers`).

### Dell PowerFlex: one system

- How it upgrades: rolling, one SDS (node) at a time in maintenance mode (several at once only in the
  same fault set), with the MDM cluster upgraded before; SDCs are upgraded on the hosts apart.
- What SANset does: SANset reads only the system's version (the MDM's), not each SDS's. So one upgrade
  per system, at the system version change; numbers per system (volume write latency, pool used).
  A per-SDS change during the rolling part is not seen. An SDC upgrade on ESXi is a host change
  (it is not in SANset's version history today).

### Cisco MDS: per switch, ISSU or reload

- How it upgrades: each switch on its own. ISSU keeps the data plane passing traffic (the supervisor
  restarts); a failed ISSU, a BIOS or EPLD change, or a chosen reload is disruptive.
- What SANset does: one upgrade per switch when its NX-OS version changes. Its number is TxWait
  summed over the switch's ports, read as raw counters and turned into rates by SANset: a drop is a
  restart (a reload, a cleared counter) and that interval has no rate, so a reset is never a step.
  The marker says "counters restarted at the upgrade" when it saw one. Workload: port use.

### VMware ESXi and vCenter, Aria

- ESXi upgrades host by host across a cluster (vSphere Lifecycle Manager: maintenance mode, VMs moved
  by vMotion, then the next host). SANset has each host's build in the topology (`versions`, the
  kuparashit esx export), and its changes in What changed. One upgrade per host, at the hourly
  topology build that first saw the new build; from the build before it is left out (maintenance
  mode, VMs away). Numbers per host: HBA write latency, with HBA IOPS and MB/s as the workload (a host
  whose VMs moved back unevenly is `real`, not marked). The window is the cluster's (first host to
  last; "still mixed" while hosts are left on the old build). ESXi rows are per host by default.
  A measured step alone is never marked on a host: a new build often brings a new HBA driver
  (nfnic), which really changes latency, and that must stay visible. It is listed as `real`; only a
  known-changes row (`vendor: esxi`) marks it.
- vCenter and Aria can rename or redefine counters for every host and VM they report: a source-wide
  upgrade. SANset now writes their versions as `sanset_source_info` (vCenter at sign-in, Aria's
  release when the collector first reads it). No number is tested for them; known-changes rows
  (`vendor: vcenter` or `aria`) mark them `expected`.

### NetApp Harvest

- Harvest's own version and its templates decide how NetApp numbers are named and computed. Harvest
  writes its version on `metadata_component_status{version}` per poller: one upgrade per poller when it
  changes, marked from known-changes rows (`vendor: harvest`). A template change without a new
  version is not visible to SANset.

## The step test

For each upgrade and each number SANset reads for it:

| Upgrade | Latency | Used space | Workload (must stay steady) |
| --- | --- | --- | --- |
| PowerMax array | storage group write response time, average | SRP used | storage group IOPS, MB/s |
| ONTAP node | its LUNs' write latency, average | its aggregates' used space | its LUNs' IOPS, MB/s |
| ONTAP cluster (last node) | LUN write latency, average | aggregate used | LUN IOPS, MB/s |
| PowerFlex system | volume write latency, average | pool used | volume IOPS, MB/s |
| MDS switch | TxWait rate, all ports | – | port use |
| ESXi host | HBA write latency, average | – | HBA IOPS, MB/s |
| Unisphere server | storage group write response time of its arrays | – | their IOPS, MB/s |
| vCenter, Aria, Harvest | – | – | – (known-changes rows only) |

- The median of the 2 hours before the left-out span against the median of the 2 hours after it.
  The span is the object's own (last old sample to 15 minutes after the first new one), widened per
  vendor: ONTAP 30 minutes before for the takeover, joined with the other nodes' spans that touch it.
  5-minute steps; at least 6 samples each side.
- A **step**: the medians differ by at least 15% of the level before (`min_step_pct`) and by at
  least 4 noise widths (1.4826 × the median absolute deviation, both sides pooled); and at least
  80% of the samples before sit below the midpoint and 80% after above it (or the other way round
  for a step down). A spike, a slow ramp or a step an hour earlier fails this.
- **Workload steady**: IOPS and MB/s moved less than 25% (`driver_tol_pct`) and have no step of
  their own.

| Status | When | Baselines |
| --- | --- | --- |
| `marked` (not real) | the number stepped and the workload stayed steady (or, with no workload numbers, a known-changes row covers it) | ignore the step |
| `expected` | a known-changes row covers this upgrade; no step measured (yet, or too small) | ignore it too (the old level is left out) |
| `real` | the number stepped and IOPS or MB/s moved too: a real change | see it, as before |
| `waiting` | the 2 hours after the left-out span are not over yet | see it; judged when the numbers are in |

Reads stay cheap: upgrades of one system close in time (one ONTAP cluster's nodes, one vCenter's
hosts within 2 days, at most 60) share one range read per number (`by (node)` or `by (host)`). A
finished upgrade is judged once and kept in memory; each api replica and the collector read the
version history again every 10 minutes. The page answers from that cache.

## Known changes

A table in code (`defchange.Builtin`) lists changes the vendors published, so an upgrade is
marked `expected` even before a step is seen:

| Vendor | From version | Where | Kind | Number | Link |
| --- | --- | --- | --- | --- | --- |
| ontap | 9.18.1 | the cluster, when its last node is done | capacity | logical referenced / unreferenced capacity (volume show-space) | https://docs.netapp.com/us-en/ontap/release-notes/whats-new-9181.html |

An upgrade from below the version to it or later matches, at the row's scope: `system` (the
default; for ONTAP the cluster at its last node) or `object` (each node or host; the ESXi default). Add rows in `api.defchange.known`
(docs/config.md). The link is shown as text; SANset fetches nothing.

## What the baselines do

| Baseline | What it does with an active marker |
| --- | --- |
| Hour-of-week normals (docs/anomaly.md, collector) | a past week from before the change is multiplied by the step (after / before), so the normal is on today's definition; with no measured step, or a step of one node only (a cluster's number cannot be scaled by one node's step), the week is left out |
| 4-week median (Insights, Home, collector) | a step in the last 2 weeks: the median times the step (no measured step: no normal, judged by the slow limit alone); an older step: the median is already the new level |
| Slowly getting worse (docs/decay.md) | rows whose system had a step of that kind in the 5 weeks are left out, listed under the report ("N left out") |
| Capacity surge (docs/capacity-surge.md) | a pool whose system had a used-space step in the last 4 hours is not a surge |
| Full date / runway (Capacity, `sanset_capacity_days_left`) | the trend is fitted on the days after the change only (under 7 days: "no trend yet") |
| Alert drafts and noise review (docs/alert-drafts.md) | a firing that starts within 30 minutes of a step on its object is listed with "not counted: definition changed" and left out of the count and verdict |
| Workload fingerprints (docs/fingerprints.md) | they read workload counters only, which a marked step cannot have moved; a known-changes row of kind `workload` leaves the system's objects out of the changed list for 2 days |

## Where it shows

- **What changed > Definition changes** (`/defchanges`): every marker with the upgrade, the
  number before and after, IOPS and MB/s before and after, why, and the known-changes table.
  "Also show real changes" lists `real` and `waiting` too.
- **Charts**: a solid ink line with "definition changed" and the text under the chart: the
  device page's storage object latency, the object pages (PowerMax, NetApp, PowerFlex: latency
  and space charts) and the Capacity page's pool chart (from the pool's `DefChange`).
- **API**: `GET /api/defchanges` (`?platform=&system=&status=marked|expected|real|waiting|dismissed&all=1`),
  `POST /api/defchanges/dismiss {"ID", "Note", "Undo"}`.
- **MCP / Ask SANset**: tool `definition_changes` (`platform`, `system`, `status`).

## "It was real"

An admin (the Settings rule, `api.settings.editors`) can dismiss a marker: the baselines stop
ignoring the step. Kept in the Settings overlay (section `defchange_dismissed`, at most 500, with
who, when and a note), with a line in Settings > History. "Mark again" undoes it.

## Demo

- One ONTAP cluster (the first OpenShift one, 4 nodes) upgraded 9.15.1P2 → 9.18.1 HA pair by HA pair:
  nodes 01 and 02 two nights ago (01:30, 02:10), nodes 03 and 04 last night (01:30, 02:10). Each
  node is an upgrade at its giveback. While node 01 is taken over, node 02's LUN latency is up 60%
  for 40 minutes: left out, not marked. When node 04 is done the cluster's aggregates' used space
  steps up 20% (the known, cluster-wide show-space change): marked at node 04's giveback with the
  mixed-version window from node 01; its pool's full date is fitted from then on.
- One PowerMax array upgraded PowerMaxOS 6079.125.0 → its version now, last night at 00:30: its
  storage groups' write response time steps up 50%, IOPS and MB/s unchanged. Marked.
- ESXi: the WEB-PROD rollout (8.0U3b → 8.0U3c, a third of the hosts at a time, from the Rollouts
  demo) shows one upgrade per host with the cluster's window still open. No definition step is
  planted there (its path flaps are real): nothing is marked.
- An unplanned takeover on another ONTAP cluster: its first node failed yesterday at 14:10 and was
  taken over by its partner for 50 minutes, same version. Listed as a takeover that is not an upgrade;
  no upgrade, no marker on that cluster.

All at night: in the demo's routine day the morning rise moves the workload, and a step then
would be (rightly) `real`. Tests: `TestDemoDefChanges`, `TestDemoDefChangesESXi`; table tests in
`internal/defchange`: the step test (noise, spike, ramp, early step, a real workload change that
must not be marked), rolling ONTAP with mixed versions and a cluster still mixed, the takeover window
ignored, takeovers that are not upgrades (`TestTakeoverNotUpgrade`: a failure with the same version,
a failure of a non-upgrading node inside another node's mixed window, an upgrade takeover, a node failing
right after its own upgrade; `TestQuietOnlyVersionChanges`; and in `internal/api`
`TestTakeoverFailureIsReal`, `TestTakeoverDuringUpgradeCounts`), an MDS reload's counter reset, ESXi per host, single systems and vCenter builds, scopes in
the baselines. sansim needs nothing new: a source that reports a new version is picked up as above.

## Sources (vendor documents read for the per-vendor rules)

- ONTAP upgrade methods (ANDU, rolling vs batch, takeover/giveback): https://docs.netapp.com/us-en/ontap/upgrade/concept_upgrade_methods.html
- ONTAP mixed version clusters (two releases at most, 90 days): https://docs.netapp.com/us-en/ontap/upgrade/concept_mixed_version_requirements.html
- ONTAP automated upgrade task: https://docs.netapp.com/us-en/ontap/upgrade/automated-upgrade-task.html
- Dell PowerMax reliability, availability and serviceability (PowerMaxOS upgrades: load per director, activate together): https://www.dell.com/en-us/infohub/articles/dell-powermax-reliability-availability-and-serviceability
- Dell PowerFlex maintenance modes (one node at a time, fault sets, IMM and PMM during upgrades): https://www.dell.com/en-us/infohub/articles/dell-powerflex-maintenance-modes
- Dell KB 000212445 (SDSs upgraded one at a time during NDU): https://www.dell.com/support/kbdoc/en-cv/000212445/during-ndu-the-sds-process-experiences-rolling-kernel-panic
- Cisco MDS 9000 ISSU technote (non-disruptive ISSU, disruptive reload cases): https://www.cisco.com/c/en/us/support/docs/storage-networking/mds-9000-nx-os-san-os-software/118952-technote-mds9k-00.html
- vSphere Lifecycle Manager cluster remediation (host by host, maintenance mode, vMotion): https://docs.vmware.com/en/VMware-vSphere/8.0/vsphere-lifecycle-manager/GUID-6A5198B5-6B90-4DB2-9F1B-D46D94228E16.html
- Harvest self-monitoring (`metadata_component_status{version}`): https://netapp.github.io/harvest/23.05/monitor-harvest

## Assumptions to check on site

- Harvest's `node_labels` carries `version` per node (the Advisories page assumes it too), and the
  LUN and aggregate series carry `node`. Without `node` the nodes are still listed as upgrades, but
  only the cluster's numbers are tested.
- A node's version flips when it boots on the new release, a few minutes before its giveback; the
  10-minute version steps cannot tell the two apart. The 30-minute takeover pad and the 1-hour join
  of neighbour nodes are first guesses for how long a takeover, reboot and giveback take.
- PowerFlex: no per-SDS version, so no per-pool or protection-domain marker; one per system.
- ESXi times are as good as the hourly topology build (the hour of maintenance mode is left out).
- vCenter and Aria versions are read at sign-in or the first release read of a collector: an upgrade
  shows at the next collector start or leader change, so its time is only that good. Rows for them
  mark `expected`, not a measured step.
- Harvest's version needs its metadata series in VictoriaMetrics; template changes have no version.
- Baselines key ONTAP numbers by cluster: a node marker restarts the cluster's baselines and leaves
  the old weeks out (it cannot scale a cluster's number by one node's step).
  Only a version change makes such a marker, never a takeover alone. The alert replay is per node.
- Harvest's own node template may not export `state` on `node_labels`; `node_new_status` covers it.
- The 2-hour window, 15% step and 25% workload tolerance are first guesses (`api.defchange.*`).
- An upgrade inside a busy morning can move the workload: the step is then `real`, not marked.
  A known-changes row still marks it `expected`.
- The step is measured per node or host for ONTAP and ESXi, else on the system's total: a
  definition change that hits only some volumes may be too small to see. Add a known-changes row for it.
- The baselines that live in the collector (normals, 4-week medians, runway, surge) see a marker
  within 10 minutes plus their own cycle (hourly).
