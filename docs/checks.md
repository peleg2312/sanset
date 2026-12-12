# SAN health checks

Best-practice rules SANset runs on every topology build, like DII's global
policies, NDFC's host path redundancy check and SANnav's zone inventory. They
read only what SANset already has (vCenter exports, MDS logins and zones,
Unisphere front-end ports, UCS Central, PowerFlex, OpenShift), so they cost no call to any source.

Page: **Health checks** (`/checks`). API: `GET /api/checks?area=`,
`GET /api/checks/{id}?ignored=1&q=&ref=&offset=&limit=`. MCP tool: `health_checks`.
`area` keeps one area's checks (zoning, hosts, vmware, ucs, storage, multipath);
`ref` keeps the findings that name one object (`host:vc/name`, `array:<id>`,
`ontap:<cluster>`, `fabric:A`).

| Check | Severity | Finds |
| --- | --- | --- |
| host_one_fabric | critical | host whose logged-in HBAs are all on one fabric (needs both fabrics polled) |
| host_single_hba | critical | host with storage and fewer than two HBAs |
| hba_two_hosts | warning | one WWPN listed by two ESXi hosts (host left in an old vCenter, reused WWPN) |
| hba_not_logged_in | critical | HBA no polled switch sees |
| hba_login_unknown | info | HBA no read switch sees while a configured switch is unread (or one fabric polled) |
| hba_not_zoned | warning | HBA logged in but in no active zone |
| hba_one_target | warning | HBA zoned to a single array port |
| hba_one_director | warning | HBA zoned to several ports of one array that are all on one PowerMax director or one NetApp node |
| zoned_no_devices | note | host zoned to a PowerMax array it sees no device from (stale zones) |
| masked_not_zoned | critical | devices masked to a host (PowerMax masking view, NetApp igroup + LUN map) that no zone of its HBAs reaches: missing zone ([Zoned vs masked](#zoned-vs-masked)) |
| masked_one_fabric | warning | masked devices zoned on one fabric only: the other fabric's HBA is masked but has no zone to their ports |
| zoned_not_masked | note | host HBAs on a fabric zoned to an array whose masking holds none of them: leftover zone, or HBA missing from the initiator group |
| zone_multi_initiator | note | zone with more than one host HBA (not single-initiator) |
| zone_smart_no_role | warning | smart zoning on for the VSAN, roles used in it, but a member of the zone has no role: it acts as both (hosts zoned to each other). Not run until smart zoning per VSAN is read (show zone status or the running-config copy). zone_multi_initiator skips VSANs with smart zoning on |
| zone_smart_role_wrong | warning | smart-zoning role does not match the device: a host HBA tagged target, or an array port tagged init |
| zone_smart_off | warning | smart zoning off on a VSAN whose zones give roles (ignored) or hold several host HBAs |
| fcalias_unused | note | fcalias in the fcalias database that no active zone uses (only on fabrics whose zoneset names its fcalias members) |
| fcalias_dead_member | warning | fcalias pWWN with no FLOGI/FDISC on any polled switch (not run while a configured switch is unread) |
| fcalias_empty | note | fcalias with no member |
| zone_no_target | warning | zone with one member, or only initiators (ESXi HBAs, UCS vHBAs, PowerMax initiator group members) |
| zone_member_offline | warning | zone member logged in nowhere |
| array_port_fan_in | note | array port zoned with more than 64 host HBAs |
| wwpn_dup_flogi | critical | same WWPN logged in on two ports of one fabric and VSAN at the same sync (cloned vHBA WWPN pool, a moved vHBA still logged in, a copied WWPN) ([Duplicate FLOGI](#duplicate-flogi)) |
| wwpn_two_fabrics | warning | one WWPN logged in on both fabrics (shared UCS WWPN pool, array port cabled into both) |
| hba_speed_mismatch | warning | a host's HBAs on switch ports of different speeds |
| vm_one_fabric | critical | VM whose working paths are all on one fabric |
| vm_path_blind | critical | VM using a device its host does not see |
| cluster_datastore_partial | warning | datastore in use in a cluster but not seen by every host of it (vMotion/HA) |
| cluster_rdm_partial | warning | RDM not seen by every host of the VM's cluster |
| ucs_fi_fabric_mismatch | warning | vHBA on FI A logging in to fabric B (or the reverse) |
| vhba_vsan_not_trunked | critical | vHBA not logged in whose VSAN (UCS dcxVc/vnicFcIf vnet) no MDS port of its FI carries (trunk VSANs up, or the F port VSAN); not known on either side: no finding (docs/ucs.md) |
| volume_two_owners | critical | one PowerFlex volume, PowerMax device or NetApp LUN bound by PVs in two OpenShift clusters, or by a PV and an ESXi datastore or RDM (needs OpenShift) |
| mp_not_rr, mp_rr_iops, mp_satp, mp_paths_down, mp_paths_uneven, mp_queue_depth | crit to note | ESXi multipathing per host and LUN: not Round Robin, PowerMax IOPS limit not 1, wrong SATP, dead or standby paths, fewer paths than cluster peers, low queue depth ([multipath.md](multipath.md); "no data" when the kuparashit export lacks the field) |
| hba_mixed_ucs | note | UCS domain whose servers run more than one HBA driver or firmware for the same VIC model ([interop.md](interop.md); "no data" without HBA details) |
| hba_mixed_cluster | warning | compute cluster whose hosts run more than one HBA driver or firmware for the same HBA model ([multipath.md](multipath.md); "no data" when the kuparashit export has no HBA details) |
| pflex_unmapped_in_use | warning | PowerFlex volume ESXi uses (datastore, RDM, or hosts see it) that PowerFlex maps to no SDC (needs PowerFlex) |
| pmax_pg_one_director | warning | PowerMax port group whose ports all sit on one front-end director: a director reboot drops every path of its views (needs masking read; [powermax-alerts.md](powermax-alerts.md)) |
| pmax_pg_one_fabric | warning | PowerMax port group whose ports all log in to one fabric (needs masking read and the switches) |
| pmax_ig_clusters | warning | PowerMax initiator group holding WWPNs of hosts in different ESXi clusters |
| pmax_host_split_igs | warning | one ESXi host whose WWPNs sit in several initiator groups on one array |
| pmax_sg_several_pgs | note | storage group in several masking views with different port groups |
| pmax_sg_mixed_srdf | warning | storage group with SRDF groups in different modes (Synchronous and Asynchronous) |
| pflex_pd_no_fault_sets | note | PowerFlex protection domain with 3+ SDSs and no fault sets |
| pflex_spare_below_sds | critical | PowerFlex pool whose spare is below the raw capacity of its largest SDS: losing that SDS leaves data with one copy |
| pflex_mixed_versions | note | PowerFlex system whose SDCs or MDMs run more than one version |
| pflex_rebuild_disabled, pflex_rebalance_disabled | critical, warning | PowerFlex pool with rebuild (rebalance) turned off (`rebuildEnabled` / `rebalanceEnabled` false in the hourly pool list): a failed disk or SDS is never re-protected |
| pflex_rebuild_unlimited | warning | PowerFlex pool whose rebuild or rebalance I/O priority policy is `unlimited` (left so after an upgrade, Dell KB 000186547): the next rebuild takes the disks from the VMs (the slow cause is `pf-rebuild-unthrottled`) |
| pflex_pool_critical, pflex_pool_high | critical, warning | PowerFlex pool past its critical (high) capacity alert line: usable used (`netCapacityInUseInKb` over it plus `netUnusedCapacityInKb`, hourly health read) at or past `capacityAlertCriticalThreshold` (default 90) / `capacityAlertHighThreshold` (80), or `capacityUsageState` Critical / High; past critical PowerFlex stops rebalancing and thin volumes can fail writes (Dell KB 000025301) |
| pflex_sds_instant_maint | critical | PowerFlex SDS in instant maintenance (`maintenanceState` in maintenance, `maintenanceType` not protected or not sent): its data has one copy until it returns; the first-seen time shows how long it was left there |
| pflex_sds_maint | note | PowerFlex SDS in protected maintenance, or maintenance aborted by the system |
| pmax_metro_witness_lost, pmax_metro_bias | critical, warning | SRDF/Metro pairs on bias (ActiveBias, or the RDF group's `biasEffective`) with a witness set up but not protecting them (`witnessConfigured` or `witnessDegraded`, `witnessEffective` false) / with no witness at all: if the bias array fails, the other side goes Not Ready too. Fields of the hourly rdf_group detail, names assumed (internal/sources/unisphere/metro.go); ActiveBias stays healthy for replication state ([replication.md](replication.md)) |
| source_field_drift | critical | a source's answers dropped or retyped a field SANset reads (read from the collector's sampled answers, not the topology; docs/drift.md) |
| ontap_lif_not_home | warning | NetApp FC LIF not on its home node or port (from `fc_lif_labels`; not checked without the current node) |
| ontap_lunmap_not_owner | critical | NetApp LUN map whose reporting nodes leave out the node that holds the LUN's volume (ALUA has no optimized path after a move; needs `reporting_nodes`) |
| ontap_lun_volume_full | critical | NetApp volume holding LUNs 90% used with no autosize room, or full within 7 days (API-side, docs/netapp-health.md) |
| mds_port_monitor | warning | MDS switch and port type with a critical or warning port-monitor audit finding: no policy, a slow-drain counter missing or ×2 looser, portguard errordisable, slowport-monitor off (read from the config backups; [port-monitor.md](port-monitor.md)) |
| na_ha_no_takeover | critical | NetApp node its HA partner cannot take over (HA interconnect down, NVRAM log not synchronized, failover off): if it fails, its LUNs go offline. Read from Harvest's Health template (`health_ha_alerts{takeover_possible="false"}`, in the same VictoriaMetrics as the other Harvest series; SANset's own Harvest config does not poll Health, a site's stock Harvest does); nothing found without it (internal/api/hacheck.go) |
| ocp_path_lost | critical | OpenShift node that reaches a PV's LUN on fewer paths than its peers reach the same array ports, with the missing target ports or portals (node-exporter `node_disk_info` through the cluster's Thanos, hourly; [openshift.md](openshift.md) "Node paths and latency") |
| ocp_no_multipath | critical | OpenShift node that uses a PV's LUN through 2 or more sd devices with no dm-multipath device, on a cluster where other nodes have multipath (same hourly read) |
| ocp_attach_stale | warning | PV still in a node's `status.volumesAttached` for more than 30 minutes while no pod of its claim runs there (Multi-Attach on the next move) |
| ocp_node_fenced | critical | OpenShift node with PVs attached that carries `node.kubernetes.io/out-of-service` or a Dell CSM resiliency (podmon) taint |
| ds_full, ds_filling | critical, warning | datastore used (as vSphere sees it: capacity minus free) at or over 95% / 85% (`collector.vsphere.*`; "not read" without a vCenter source; [vsphere-facts.md](vsphere-facts.md)) |
| ds_overcommit | warning | thin overcommit: provisioned (capacity − free + uncommitted) over 150% of capacity |
| esx_config_max_over, esx_config_max_near | critical, warning | ESXi host over / at 85% of its LUN (1,024) or path (4,096) maximum; 8.0 U3 and 9.0 values check on site |
| ds_vmfs5, ds_unmap_off | warning | VMFS 5 datastore (no automatic UNMAP, gone in vSphere 9); automatic UNMAP priority none |

Two owners is data corruption: neither side knows the other. A Released PV
counts too (a Delete policy would remove the volume under the other owner).
One case is fine: CSI PowerMax in vSphere mode gives the OpenShift node VM the
PV as an RDM. Ignore that finding. The finding charges the array or system
(Data protection, critical), so Health and Home list it.

A check whose data is missing (no switches, no zoneset, no UCS) shows as not
checked, with what it needs.

## First seen

Each finding keeps the time it was first seen, carried from build to build,
so the page says how long a problem has been there.

## Ignoring a finding

Some findings are accepted (a lab host that is single-HBA on purpose, zones
kept during a migration). **Ignore…** on a finding asks for a reason and saves
a rule in the Settings overlay (section `checks`, same editors as Settings),
with who and when. Ignored findings move to the Ignored tab and leave the
counts; **Restore** removes the rule. The same rules can be written in
config.yaml:

```yaml
api:
  check_ignores:
    - {check: host_single_hba, object: "vcsa-lab-01/esx-lab-*", reason: "lab hosts, single HBA by design"}
    - {check: "*", object: "vcsa-prod-01/esx-r99-01", reason: "being retired"}
```

`object` is the finding's object exactly as listed; `*` matches any run of
characters. `check: "*"` matches every check.

## Acknowledge, assign, snooze, maintenance

Open findings can be acknowledged, assigned and snoozed, and maintenance windows mute every finding on an
object for a time (docs/triage.md). Findings tabs: **Open** (with "Unacknowledged only"), **Snoozed or in
maintenance**, **Ignored**.

## Zoned vs masked

Per host, array and fabric, the array ports the masking gives the host
against the array ports its zones reach. Read from the topology only
(Unisphere masking views, NetApp igroups and LUN maps from Harvest, MDS
zones), computed once per topology build (about 0.1 s for the full estate)
and kept in `zonemask_rows`.

- **Masked side, PowerMax:** each masking view whose initiator group holds an
  HBA of the host and whose storage group has devices: the FC ports of its port
  group. Cascaded initiator groups are flattened by the collector.
- **Masked side, NetApp:** each FC igroup holding an HBA, with its LUN maps
  grouped by reporting nodes: a LUN is served only on the SVM's LIFs on its
  reporting nodes (Selective LUN Map), so those LIFs are its ports. A LIF whose
  node is not known counts on every node.
- **Zoned side:** the array ports (PowerMax FE ports, ONTAP FC LIFs) in any
  active zone with the HBA. fcalias and device-alias members are resolved to
  WWPNs first; smart zones (HBA + several LIFs) count every LIF.

Findings, one line each, linked to the host (object) and the array (after the detail):

| Check | When |
| --- | --- |
| masked_not_zoned | no HBA of the host is zoned to any port of a masking view / LUN map that holds it: the host cannot reach those devices |
| masked_one_fabric | a fabric reaches them, the other fabric's HBA is masked but zoned to none of their ports (single fabric) |
| zoned_not_masked | the host's HBAs on a fabric are zoned to an array that masks none of them; when its other fabric HBA is masked, the detail says to add this HBA to the initiator group |

Left out: NVMe/TCP and iSCSI (port groups of Ethernet ports only, non-FC
igroups), PowerFlex (IP, no zoning), VAST (NVMe/TCP), arrays whose masking
was not read (no `pmax_masking_read` row, NetApp cluster with no LUN map
read), masking views with no device or no initiator read, port groups with a
port SANset has no WWPN for, HBAs in a zone with a member that could not be
resolved, HBAs logged in nowhere (`hba_not_logged_in`), and fabrics whose
zoneset was not read. `zoned_no_devices` stays: it judges by the devices the
host sees, `zoned_not_masked` by the masking.

Demo: one planted case per check (a second masking view through a port group
the host is not zoned to; a port group with fabric A ports only; a leftover
zone to an array that masks the host nothing), plus the estate's own: the
fabric A HBA left out of the zones (`masked_one_fabric`), the PowerFlex hosts
still zoned to their old array (`zoned_not_masked`).

Assumptions:
- NetApp portsets are not read: every LIF of the SVM on a reporting node
  counts as masked. A zone to a LIF outside the igroup's portset is not flagged.
- A PowerMax view's devices are the devices whose storage group list names the
  view's storage group (a parent storage group is counted when Unisphere lists
  it on the device).

## Duplicate FLOGI

`wwpn_dup_flogi` (critical): one WWPN in the FLOGI database of two ports (one or
two switches) of the same fabric (site + letter) and VSAN in one build. Read from the
FLOGI lists already collected and the stored port-channel membership: no new switch call.
Not reported (never a false alarm):

- NPIV through an F port-channel: the WWPN on a port-channel and on one of its
  members, or on two members of one channel (logins are folded by `port_channel_members`;
  port and channel spellings such as `fc01/01`, `san-port-channel5` are the same port).
- A switch that is stale (not read for 3 hours) or whose FLOGI read failed, was refused or is
  NPV: its last known list may still name where a vHBA was before it moved.
- Two switches read more than 15 minutes apart (the vHBA may have moved between the reads).
- Two different VSANs (a login with no VSAN joins either).
- Two fabrics: that is `wwpn_two_fabrics` (warning), a WWPN pool shared across fabrics.
