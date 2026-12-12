# Fabric map, switch hardware and inventory

NDFC SAN's Topology and Inventory screens, read-only. SANset never changes a switch.

## What is read

- **ISL peers**: `show topology`, in the hourly inventory call (no extra NX-API
  call). One row per E/TE port or port-channel: local interface, peer domain,
  peer interface, peer IP and switch name. A trunk is listed once per VSAN;
  SANset keeps one row per port. A release that refuses it is asked again a
  day later, and the last peers read are kept. Text answers
  (`FC Topology for VSAN 10 : ... 10.1.1.1(mds-b01)`) are read too.
- **Hostname**: `host_name` of `show version` (already in the hourly call), and
  the address SANset polls (`mgmt_ip`). They match a switch to the peer another
  switch names.
- **Hardware**: `show inventory`, `show environment`, `show license usage` and
  `show vsan`, in ONE call every `mds.health_every` (default 6 h), never in the
  same cycle as the health call (at most one extra call per cycle). SFP rows of
  `show inventory` are left out (optics have their own page). Off with
  `mds.health: false`. Temperatures are also written as
  `sanset_mds_temperature_celsius{module,sensor}` and fan/PSU state as
  `sanset_mds_env_ok{item}`. A temperature change alone does not rebuild the
  topology.

Load: +1 command in the hourly joined call (8 of NX-API's 10), +1 call per
switch every 6 hours.

## How ISL ends are joined

The topology build stores `isl_peers` and `switch_hw` (no schema bump; readers
check the tables exist). The far end is matched to a polled switch by switch
WWN, then by name (its own hostname, the hostname without domain, or the
source name), then by management IP when only one switch has it. A peer that
matches no polled switch is listed under "ISLs to switches SANset does not
poll"; an up E/TE port with no topology row under "No ISL peer listed".
An ISL port on a switch whose `show topology` was never read is listed with
"far end not read" (`Why: peers not read`), so the map never says "every ISL
fine" while the Switch inventory counts ISL ports (docs/counts.md).
A link is "one-sided" when only one end lists it.

## Pages and API

- `/fabric-map` (Fabric hub): one drawing per site and fabric, switches on a
  circle, ISLs as lines (width = speed). Level per ISL: down (an end or every
  member down), busy (over the port busy threshold), look at (over the warn
  threshold, a member down, TxWait 1% or more of the last hour, 10+ CRC errors
  in the last hour, one-sided), fine. Click a line for the ISL card (both
  ends, members, Rx/Tx, busy and peak, TxWait, CRC, links to impact and the
  traffic chart). Table of every ISL below, sortable. Switches with fan, power
  or temperature faults are red.
  `GET /api/fabric/map` (site= scopes): six VictoriaMetrics queries for every
  port at once, cached a minute. ~0.14 s at full scale.
- Switch page `?tab=isls`: the far switch and port of every ISL.
- Switch page `?tab=hardware`: model, serial, NX-OS, ports used/free by
  speed, modules, fans and power, temperatures, licences (with days left) and
  VSANs. `GET /api/fabric/{switch}/hardware`.
- `/switch-inventory` (Fabric hub): every switch's model, serial, release,
  modules, port usage, hardware faults and licences ending within 90 days.
  `GET /api/fabric/inventory`.
- `/fabric` headline and fabric cards now count switch health fails,
  hardware faults, ISLs, problem ports, optics and congestion, each a link.
- UCS FI uplinks (UX audit F137, WP2): under each site and fabric, every switch
  with the FIs whose uplinks land on it, one chip per FI port-channel (links up
  of all, busy now, coloured like an ISL). `FILinks` in `GET /api/fabric/map`:
  the FI uplinks' pWWNs joined to the MDS logins, load from the same instant
  queries (a port-channel's counters are its members' sum). The switch box
  counts UCS FIs and their uplink ports; the topology's FI uplink count is the
  ports an FI uplink logs in on, or that two or more vHBAs share (one vHBA on a
  port is a host's own login, which made "459 FI uplinks").

## Simulator

sansim: the switches of one site and fabric form a ring (port-channel1 to the
next switch, port-channel2 to the previous). Planted: switch 2 (mds-a03) a
failed fan, switch 3 (mds-a04) a power supply shut down, switch 4 (mds-a05)
its SAN Analytics licence ends in 20 days.

## Assumptions to check on site (`sanset probe`)

The JSON layouts of `show topology`, `show inventory`, `show environment`,
`show license usage` and `show vsan` are assumed from the CLI columns
(internal/sources/mds/testdata). The parsers pick rows by the keys they carry.
`sanset probe` prints "isl peers", "hostname" and "hardware" notes: check the
peer names match the switch names, and that fans, power supplies, sensors and
licences were found. Licence end dates are read as 2006-Jan-02, 2006-01-02,
02-Jan-2006 or Jan 02 2006.
