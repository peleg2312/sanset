# Fabric and maintenance pages

- `/fabric`: every polled MDS switch with ports up, logins, how many are ESXi
  HBAs, whether its zoneset is read, and when the inventory was taken.
- `/fabric/{switch}`: the one place for an MDS switch. Header KPIs (ports up,
  logins, ESXi HBAs, ports to look at, optics to look at, congestion ports,
  health checks, SAN flows); a problem KPI opens its tab. Tabs (`?tab=`, default
  ports): Ports (port map and every port with who is logged in: ESXi host, array
  port or WWPN, flagged when in no zone), ISLs (E/TE ports and port-channels;
  the far switch only when the fabric has one other switch, as SANset reads no
  ISL peers; plus this switch's "spreading" congestion rows), Optics (every optic,
  problems first), Congestion, SAN flows, Health (the switch health checks) and
  Changes. `?port=` (map click) shows a port card above the tabs: state, speed,
  VSAN, logins, its optic, its congestion, live check and impact.
  The `/fabric` Switches table counts optics, congestion ports and health per
  switch (one fetch each), each linking to that switch's tab.
- `/fabric` problem ports: flapping (over 2 up/down changes in the last hour,
  "down N of last 12 polls"), down, errors, slow drain, busy, not zoned. Busy
  and slow drain use the congestion page's rule, so their counts match its
  culprits. A port with nothing logged in now names its last login from the
  change history, marked "(last seen)". A VM's diagnosis names a flapping port
  on its paths, or where its logged-out HBA was last seen.
- `/impact?kind=...&value=...`: "what breaks if I take this down". Kinds:
  `switch`, `port` (`switch/fc1/5`), `fabric`, `fi` (`domain/A`), `host`
  (`vc/name`), `arrayport` (`array/FA-2D:4` or a target WWPN, also NetApp
  LIFs), `director` (`array/1D`), `node` (an ONTAP node, `ntap-01/ntap-01-02`
  or just `ntap-01-02`: its FC LIFs go) and `array` (a PowerMax serial, or an
  ONTAP cluster name: every FC LIF). An unknown name is a 404.
  Several targets per HBA: a zone often holds 2-4 PowerMax FE ports or 4 FC
  LIFs (2 per node). Each HBA x zoned target is one path (`PathCounts` on the VM
  page: total, live, optimised/non-optimised, per fabric). A target logged in
  nowhere or a LIF that is down is one path fewer, "no path" only when none is
  left; an HBA zoned to nothing, or only to ports of another array, has no lane
  to the device. `PathsCut` is how many HBA x port paths the window removes.
  NetApp LIFs carry `ALUA` (`optimized` on the LUN's own node, else
  `non-optimized`) when Harvest gives both the LUN's node and the LIF's home node.
  An HBA whose every zoned array port is down is not a working lane for the VM's
  fabric count nor for the host's path health (`hba_targets_down`); check
  `hba_one_director` flags several ports on one director or node.
  For every VM, each device it uses is reached over one lane per HBA
  (`vm_paths`). A lane is cut when its HBA, host or FI goes, when the switch
  port it logs in on goes, or when every array port zoned with the HBA that
  serves the device goes (the same targets the VM page shows). So a switch
  reboot also cuts hosts on other switches whose array ports sit on it.
  PowerMax port groups: only the array ports of the device's masking view
  port group count (the views of the device's storage groups whose
  initiator group holds the HBA; every view of those groups when none does
  or initiators were not read). A host zoned to four FA ports whose port
  group has two loses access when those two go. Zoned ports outside the
  port group carry none of the device's I/O; an HBA with none left in it has
  no lane. Without masking data for the device (array not read, older
  saved inventory, device in no known view) the lane is judged by zoning
  alone as before, counted in `ByZoning`, and `ByZoningNote` says so on the
  Impact page and in the change plan check.
  A VM **loses access** when some device loses every lane, and **loses
  redundancy** when it keeps one. PowerFlex lanes go over IP (one row, WWPN
  ""): only a host reboot takes them down. At full scale a whole-fabric
  answer takes about 0.3 s.
- PowerFlex kinds: `sds` (`system/sds`), `pfpd` (`system/PD`) and `pfpool`
  (`system/pool`) take down one SDS (for a domain or pool: the one holding
  most). `pfgateway` (`system`) is the gateway or MDM. Rules in docs/powerflex.md.

Fabric map, Hardware tab and Switch inventory: docs/fabric-map.md.

Transit: a path is placed by where its two ends log in. When a switch (or ISL
port) taken down has E/TE ports, and some host HBA on that fabric reaches its
array ports on another switch with neither end on it, the path may cross it.
- With the ISL map (`show topology` read on every switch of the fabric,
  docs/fabric-map.md) the answer follows the routes: the ISLs left up form a
  graph, and a host HBA is cut when its switch can no longer reach a zoned
  array port's switch (`Transit.Checked`, `Transit.Cut`). Cut 0: the page shows
  no "?" and the change plan no "check". Cut > 0: "Check first: N host HBAs
  lose their route through it".
- Without it (older snapshot, a switch that refuses show topology) the answer
  says "Check first: transit paths are not counted" with that HBA count and
  the change plan says "check".
If every path has an end on the switch, nothing can pass through unseen and no
warning shows. The graph treats every ISL up as usable (no FSPF cost or VSAN
per link); a VSAN not trunked on the surviving ISL is not seen.

Impact page (round 2): 8 type buttons plus a "PowerFlex…" picker; "Array"
takes a whole PowerMax down (`kind=array`, value = serial). The caveats fold
into one "Not counted: …" line. An ESXi host answer is amber "Move N VMs off
first" (not red) and leaves out the zoning-only caveat.

Not covered: per-flow I/O (needs MDS SAN analytics).

## Port traffic and top ports (NDFC "Performance")

Aggregates (UX audit WP2, 2026-12-11):

- Port-channels: Rx and Tx are the sum of their members (NX-OS reports them so;
  the demo now does too; sansim not changed), the speed is the members that are up times
  their speed, busy % is the busier direction against that. The port card's
  "links side by side" table has each member's Rx and Tx MB/s and a port-channel
  row with the sum ("8 × 32G = 256G"); the switch ISL table shows "(n × 32G)".
- Totals charts (F131): the switch page ("Switch traffic"), the FI page ("FI
  traffic") and the Fabric page (fabric A and B, of the chosen site) draw the
  WP3 Totals row: `GET /api/obj/mds-switch?name=`, `/api/obj/fi?domain=&side=`,
  `/api/obj/fabric?fabric=A[&fsite=]` (`internal/api/obj_fabrictotals.go`).
  Rx and Tx are the sum of the physical ports (`port!~"(san-)?port-channel.*"`,
  `port_kind!="portchannel"`: a channel counted once, through its members), busy
  is max(Rx, Tx) over the line rate of the ports that are up, plus the busiest
  port, the worst TxWait and CRC errors an hour, each with its usual range. An
  FI's lines are its MDS member ports (its uplinks' far end), with the line rate
  drawn; a switch's or fabric's sum of every port is not drawn as a limit.
- "Who drives the load" (F130): each VM's share on the link, its MB/s and IOPS
  times its host's HBA on the link over all the host's HBAs, scaled so a host's
  VMs never add up to more than that HBA; the VM's total over all paths stays as
  a muted column. Totals rows: the listed VMs on the link, every host's HBA on
  the link (`HostsMBps`, `HostsIOPS`), and the link's own Rx + Tx from the switch
  (`PortMBps`).
- Top ports (F132): a port-channel member carries `Member` and its channel's
  link, FI and hosts: "member of port-channel102 → UCS FI ucs-dc2/A", both links.
- Fabric page cards (F129): a site's card counts only its own switches (health,
  hardware, ISLs, problem ports, optics, congestion); a fabric's problem ports are
  the sum of its sites; the Zones link carries the site (`fabric=dr/A`).
- Switch page Connected tab (F127): the FI list holds every FI a host row says it
  comes through ("Via"), also one whose uplinks are not on this switch.

Both read the MDS counters already in VictoriaMetrics (docs/mds.md); no new
switch command.

- Port card (`/fabric/{switch}?port=`): a traffic chart, last 24 hours, 7 or
  30 days. Rx and Tx in bytes/s (average of each step), Busy (the busier
  direction against line rate) and TxWait in % on the right axis, CRC errors
  counted over the range. `GET /api/fabric/port-history?switch=&port=&range=24h|7d|30d`:
  five range queries for the one port, step a whole number of 5-minute polls
  with at most 300 points (24h: 5 min, 7d: 35 min, 30d: 2 h 25 min). Works for
  fc ports and port-channels. An unknown switch or port is a 404. Cached a minute.
- Port card, problem ports: "What it means / What usually causes it / How to fix"
  for busy link, slow drain, credit loss, CRC errors, flapping and down
  (web/src/components/PortLoad.tsx `causeHelp`). Credit loss wins over the
  congestion cause it comes with.
- Port card, "Who drives the load": `GET /api/fabric/port-load?switch=&port=`
  (internal/api/portload.go). Behind a UCS FI many hosts share one MDS port:
  a port-channel member answers for its whole port-channel. Hosts = vHBAs
  logged in on the port, the channel or its members, plus the FI's ESXi
  vHBAs pinned to (or not pinned away from) the uplinks that land there
  (FIDetail). Each host's HBA MB/s and IOPS in this fabric
  (sanset_esx_hba_*, by host and wwpn, any WWPN case); the busiest 10 VMs
  of the busiest 30 hosts (Impact on the port, port-channel or FI, at most
  600 VMs asked); members side by side with busy % and TxWait %, the busiest
  marked when over 80%.
- Port card, "What changed, last 6 hours": the port's busy % and TxWait and
  the busiest VMs' MB/s, each with "since HH:MM" and its normal (the median
  before it rose, `riseOf` in portload.go), and a chart with a "began" marker.
- VM page, "What changed, last 6 hours" (`GET /api/vms/{vc}/{name}/rises`,
  internal/api/vmrises.go, components/VmRises.tsx): when the VM's latency
  rose and what rose with it: its own load, VMs on its host or datastore
  (top 3 by MB/s and IOPS), its HBAs' latency, CPU ready and ESXi queue, the
  array's latency for its devices (device, else storage group), the
  host-side switch ports (busy, TxWait, CRC) and the host's storage log
  lines. A rise = the last run of 5-minute points above 1.5x the first
  half's median and a floor per kind.
- "What changed" also lists settings someone changed in the window, first,
  as before -> after with the time SANset first saw it (vmconfig.go): NetApp
  QoS policy group put on, taken off or swapped on the VM's LUN or volume
  (qos_workload_labels, with the policy's limit) plus ONTAP's QoS throttle
  delay; PowerMax host I/O limit on its storage groups; ESXi device queue
  depth of its LUNs on its host (a step over 20%); inventory changes on its
  path (/api/changes).
- "Slow drain" is TxWait on a link that is not full. A full link with TxWait
  is a "busy link" (congestion API `txWaitCause`; host page and path view
  say the same).
- `/top-ports` (Fabric hub): the busiest or most troubled ports over the last
  hour or 24 hours. Rank by Busiest (utilization, then bytes), CRC errors or
  TxWait; a port with nothing to show for the ranking is left out. Kinds: Hosts
  (an ESXi HBA logs in on it, UCS FI uplinks included), Storage ports (array
  front end), ISLs (E/TE ports and port-channels without logins). Each row
  links to the port's card and its host or array page.
  `GET /api/fabric/top?by=load|errors|txwait&kind=all|host|storage|isl&window=1h|24h&fabric=&q=&limit=50`
  (site= narrows to the site's switches). Eight queries per window, each over
  every port at once (`max by (instance, port)`), cached a minute; kind,
  fabric, site, search and ranking are applied on the cached set, so a chip
  click does not query VictoriaMetrics again. CRC and TxWait use the
  congestion page's plausible-step rule, so a counter reset is not counted.

## Zones and End devices (NDFC Zoning / End devices, read-only)

- `/zones`: every active zone, one row each: fabric, VSAN, zoneset, members
  (host HBAs and targets), how many are logged in, and best-practice flags:
  **Member offline** (a member logs in nowhere), **No array port** (only
  initiators), **No host** (no known initiator), **One member**, **Several
  hosts** (more than one initiator: Cisco advises single-initiator zones or
  smart zoning), **Not resolved** (a device-alias, FCID or interface member
  that matches no login and no alias). Problems first. Search matches the zone,
  zoneset, a member's WWPN, device-alias or host. Fabric, VSAN and flag chips
  show counts over the other filters. `?zone=&zf=&zv=` opens the zone panel:
  each member with how it was zoned (pWWN, device-alias, FCID, interface,
  switch port WWN), its device-alias, what it is (ESXi host and HBA, UCS
  vHBA, PowerMax FE port, NetApp LIF, FI uplink, unknown) with links, where it
  is logged in (switch, port, speed), and the 10 zones of the same fabric
  sharing the most members. SANset never changes zoning.
- `/devices`: every FLOGI/FDISC login: WWPN, device-alias, what it is, switch
  port (links to `/fabric/<switch>?port=`), VSAN, FCID, speed, and how many
  zones it is in ("no zone" when none). Chips per kind (hosts, array ports,
  FI uplinks, unknown) and "In no zone".
- API: `GET /api/fabric/zones?fabric=&vsan=&switch=&q=&flag=a,b&sort=&offset=&limit=`
  (or `page=&size=`; `flag` takes every listed flag; `switch` keeps zones with
  a member logged in on it), `GET /api/fabric/zones/detail?fabric=&vsan=&zone=`,
  `GET /api/fabric/devices?fabric=&switch=&kind=host|storage|fi|unknown&q=&notzoned=1&sort=&offset=&limit=`.
  `fabric` is the letter or `site/letter`; `site=` scopes as everywhere. Each
  answer has a `Summary` (counts per flag or kind and fabric, zonesets and when
  they were read); `limit=0` returns only that.
- Smart zoning and fcalias (2026-12-12): each zone row says "smart zoning" when it is on for its VSAN and the
  fcalias names its members were given by; the zone panel and the zone page (`/o/mds-zone`) show smart zoning
  on/off/not read, each member's role (init, target, both; "no role: acts as both" in a smart VSAN, "wrong for
  this device" for a host HBA tagged target or an array port tagged init) and its fcalias. New flags: **Member
  with no role**, **Wrong role**, **Roles ignored** (roles given, smart zoning off). **Several hosts** is not
  flagged in a VSAN with smart zoning on. End devices show the fcalias when there is no device-alias; search
  finds zones and devices by fcalias name. Sources, no new call: roles from the active zoneset (text: the
  word after the member, `init|initiator|target|both`; an fcalias line's role is its members'; JSON: a
  `dev_type`/`devtype`/`role` key on the member or its fcalias row, **check on site**); smart zoning per VSAN
  from `show zone status` in the health read (`smart-zoning: enabled`, JSON key containing `smart_zoning`,
  **check on site**), else the newest running-config copy (`zone smart-zoning enable vsan N`); the fcalias
  database from `show fcalias` (read only when the zoneset leaves an fcalias unexpanded), else the running-config
  copy. Tables `zone_smart`, `zone_roles`, `zone_fcalias`, `fcaliases`, `fcalias_db_read`, `zonesmart_rows`
  (no schema bump). Checks: docs/checks.md (`zone_smart_*`, `fcalias_*`).
- Data: the topology build now also keeps the device-alias database
  (`device_aliases`) and how each member not given by pWWN was given
  (`zone_refs`, with `''` for unresolved), without a schema bump; an older
  snapshot shows every member as a pWWN. The index is read once per snapshot
  and warmed (`/api/fabric/zones?limit=0`). Full scale (11,184 zones, 5,530
  logins): first read about 0.5 s, then a 50-row page 3 to 80 ms (search is the
  slowest), a zone's members about 3 ms.
