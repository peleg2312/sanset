# SAN health checks

Best-practice rules SANset runs on every topology build, like DII's global
policies, NDFC's host path redundancy check and SANnav's zone inventory. They
read only what SANset already has (vCenter exports, MDS logins and zones,
Unisphere front-end ports, UCS Central, PowerFlex, OpenShift), so they cost no call to any source.

Page: **Health checks** (`/checks`). API: `GET /api/checks`,
`GET /api/checks/{id}?ignored=1&q=&offset=&limit=`. MCP tool: `health_checks`.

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
| zone_multi_initiator | note | zone with more than one host HBA (not single-initiator) |
| zone_no_target | warning | zone with one member, or only initiators (ESXi HBAs, UCS vHBAs, PowerMax initiator group members) |
| zone_member_offline | warning | zone member logged in nowhere |
| array_port_fan_in | note | array port zoned with more than 64 host HBAs |
| wwpn_two_fabrics | warning | one WWPN logged in on both fabrics (shared UCS WWPN pool, array port cabled into both) |
| hba_speed_mismatch | warning | a host's HBAs on switch ports of different speeds |
| vm_one_fabric | critical | VM whose working paths are all on one fabric |
| vm_path_blind | critical | VM using a device its host does not see |
| cluster_datastore_partial | warning | datastore in use in a cluster but not seen by every host of it (vMotion/HA) |
| cluster_rdm_partial | warning | RDM not seen by every host of the VM's cluster |
| ucs_fi_fabric_mismatch | warning | vHBA on FI A logging in to fabric B (or the reverse) |
| volume_two_owners | critical | one PowerFlex volume, PowerMax device or NetApp LUN bound by PVs in two OpenShift clusters, or by a PV and an ESXi datastore or RDM (needs OpenShift) |
| mp_not_rr, mp_rr_iops, mp_satp, mp_paths_down, mp_paths_uneven, mp_queue_depth | crit to note | ESXi multipathing per host and LUN: not Round Robin, PowerMax IOPS limit not 1, wrong SATP, dead or standby paths, fewer paths than cluster peers, low queue depth ([multipath.md](multipath.md); "no data" when the kuparashit export lacks the field) |
| hba_mixed_ucs | note | UCS domain whose servers run more than one HBA driver or firmware for the same VIC model ([interop.md](interop.md); "no data" without HBA details) |
| hba_mixed_cluster | warning | compute cluster whose hosts run more than one HBA driver or firmware for the same HBA model ([multipath.md](multipath.md); "no data" when the kuparashit export has no HBA details) |
| pflex_unmapped_in_use | warning | PowerFlex volume ESXi uses (datastore, RDM, or hosts see it) that PowerFlex maps to no SDC (needs PowerFlex) |
| source_field_drift | critical | a source's answers dropped or retyped a field SANset reads (read from the collector's sampled answers, not the topology; docs/drift.md) |
| mds_port_monitor | warning | MDS switch and port type with a critical or warning port-monitor audit finding: no policy, a slow-drain counter missing or ×2 looser, portguard errordisable, slowport-monitor off (read from the config backups; [port-monitor.md](port-monitor.md)) |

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

Not covered yet: "masked but not zoned" needs Unisphere masking views
(initiator groups), which SANset does not read today.
