# UCS collector

`type: ucs`, in one of two modes (`ucs.mode`):

- **central** (default). One source per UCS Central. Hourly it logs in to the
  Central XML API (`POST /xmlIM/central-mgr`), reads `computeSystem` (the
  registered UCS domains), `adaptorHostFcIf` (each blade or rack server vHBA:
  WWPN, FI side, the service profile vHBA it carries) and `fcPIo` (FI FC uplink
  ports), and logs out: 5 calls for every domain at once. Rows are split per
  domain by the `compute/sys-<id>` prefix of their dn; the domain is named as in
  Central (`sys-<id>` when Central has no name for it).
- **manager**. One source per UCS Manager domain (`POST /nuova`): `lsServer`,
  `vnicFc`, `fcPIo`. Kept for a site where a UCS Manager is reachable.

The client can only build `aaaLogin`, `configResolveClass` and `aaaLogout`,
because the same endpoint also takes writes. Use a user with the read-only role.

Each domain is saved to `collector.inventory_dir/ucs-<source>--<domain>.json`
(Central) or `ucs-<domain>.json` (manager). A domain that leaves Central has its
file removed on the next hourly read. The topology puts the FI on each HBA lane
of the SAN path, the host page shows it per HBA, and maintenance impact answers
"what breaks if FI-A of this domain reboots".

SAN port-channels: one more call reads `fabricFcSanPcEp` (FC uplink
port-channel members). The path graph's FI card then says how the vHBA leaves
the FI: "SAN port-channel 10 (1/25, 1/26 ...)", and the switch port card next
to it names the MDS port or port-channel it lands on, with the port-channel's
member ports. The uplinks of a lane are the FI uplinks whose own pWWN logged in
on the same MDS port as the vHBA (FI in NPV mode); when that does not match,
the FI's only port-channel. Best effort: a Central that refuses the class
leaves the card as before.

The VM diagnosis has an FI step and four causes (`fi-uplink-down`, `fi-uplink-busy`,
`fi-port-errors`, `fi-fault`, docs/diagnosis.md): the lane's uplinks down, their load
and errors from UCS counters or the MDS port they land on, and open UCS faults.

## Fabric interconnect data (FI page, FI step of each path)

What SANset reads about each FI, and from where:

| Data | Class | UCS Central | UCS Manager | How often |
|---|---|---|---|---|
| FC uplinks: state, speed, max speed, SFP type, pWWN | `fcPIo` (`operState`, `operSpeed`, `maxSpeed`, `xcvrType`, `wwn`) | yes | yes | hourly |
| SAN port-channels and members | `fabricFcSanPc`, `fabricFcSanPcEp` | yes | yes | hourly |
| vHBA pinning (which uplink or port-channel each vHBA leaves through) | `dcxVc` with `transport=fc` (`operBorderSlotId` 0 = port-channel `operBorderPortId`) | in Central's model without a parent: **probably not** | yes | hourly |
| Open faults on FI FC ports and port-channels | `faultInst` filtered by dn (`wcard` on `(switch-fc\|fabric/san)/`) | yes | yes | every 5 min |
| Port counters: bytes, frames, CRC, discards, link failures, signal and sync losses | `fcStats`, `fcErrStats` | **probably not**: Central 2.0 removed statistics management | yes | every 5 min, only when the hourly read got rows |
| Latency or response time per port or per vHBA | none | no | no | - |

Where UCS has no number, SANset reads the other end of the cable. Each FI
uplink is an NP port that logs in on one MDS F port (or a member of an MDS
port-channel), so the FI page and the FI step of Why-is-it-slow show, per
uplink, the MDS port's utilisation, CRC errors, TxWait (time the MDS waited
for credits from the FI: slow drain on the FI side) and credit loss. Without
`dcxVc`, a vHBA's uplink is the one that logged in on the same MDS port as the
vHBA, else the FI's only port-channel (`FIPinnedBy` on the path row says
which).

Metrics (labels `instance` = UCS domain, `fi`, `port` = `1/25` or `pc-10`):
`sanset_ucs_fc_uplink_up`, `sanset_ucs_fc_uplink_speed_gbps`, `sanset_ucs_san_pc_up`,
`sanset_ucs_san_pc_speed_gbps`, `sanset_ucs_vhbas_pinned{pinned}`,
`sanset_ucs_fault{code,severity,descr}`, `sanset_ucs_stats_available` (per
source) and the counters `sanset_ucs_fc_port_<rx_bytes|tx_bytes|rx_frames|tx_frames|crc_errors|rx_discards|tx_discards|link_failures|signal_losses|sync_losses|rx_errors|tx_errors>_total`
with UCS's `timeCollected` as the sample time (when within 15 minutes of
now; UCS writes FI local time without a zone).

Calls: one session per 5-minute cycle (log in, 1-3 reads, log out), 12 calls
in the hourly read. Numbers in docs/source-load.md. API: `GET
/api/fabric/fi/{domain}/{side}`; `HopHealth.FIs` on the VM page; topology
tables `ucs_uplink_info`, `ucs_pcs`, `ucs_pins` (absent in older snapshots).
sansim: `-fault ucs-fi` plants a down uplink with a fault, a busy FI and CRC
errors; `-fault ucs-no-stats` answers like Central 2.0+.

## Server ports, IOMs and VIC (the blade side of each path, 2026-12-12)

Between a blade's VIC adapter and the FI the FC traffic is FCoE on UCS's own
Ethernet: VIC -> IOM host (backplane) port -> IOM fabric port -> cable -> FI
server port. The MDS never sees this segment, so a "one HBA slow" with clean
switch ports (game day one-eye-shut) is read here. On by default per source
(`ucs: {server_ports: false}` turns it off; docs/config.md).

| Data | Class (ucsmsdk) | How often | UCS Central | UCS Manager |
|---|---|---|---|---|
| IOM (or FEX) fabric ports: chassis, IOM slot, port, state, speed, and the FI server port at the other end of the cable (`peerDn`, else `peerSlotId`/`peerPortId`) | `etherSwitchIntFIo` | hourly, with the inventory | yes (inventory class) | yes |
| IOM host ports: which blade adaptor port (`peerDn` `.../chassis-1/blade-3/adaptor-1/ext-eth-1`) is on which IOM port | `etherServerIntFIo` | hourly | yes | yes |
| vHBA to VIC interface (`.../adaptor-1/host-fc-1`), so VIC counters name their WWPN | Central: the `adaptorHostFcIf` dn it reads anyway; Manager: `adaptorHostFcIf` (1 more hourly call) | hourly | yes | yes |
| Errors: FCS (CRC), rcv, xmit, outDiscard of FI server ports, IOM fabric and host ports | `etherErrStats`, `inFilter` wcard dn `(switch-ether\|/fabric\|/host)/` | every 5 min | **no**: Central 2.0 removed statistics (as `fcStats`) | yes |
| Load: totalBytes sent by the FI server port (toward the IOM) and by the IOM fabric port (toward the FI): both directions of each link | `etherTxStats`, wcard dn `(switch-ether\|/fabric)/` | every 5 min | **no** | yes |
| VIC per vHBA: bytes, errors and drops in and out | `adaptorVnicStats`, wcard dn `/host-fc-` | every 5 min | **no** | yes |

The counters are asked every 5 minutes only when the hourly read got them
(as `fcStats`): on a Central that has no statistics `etherErrStats` is asked
at its 5 data managers once an hour (then remembered absent for the hour;
classes.go) and the other two are not asked: 5 calls an hour, never a
5-minute call. **On UCS Central the server
ports, IOM host ports and their up/down state are read; the counters need a
UCS Manager**: add one source per domain with `ucs: {mode: manager}` (url the
domain's UCS Manager VIP, the same read-only user) next to the Central
source. Both can run: the manager source names its domain by the source name,
so name it as Central names the domain to see its counters on the same pages.
The probe says "server-port, IOM and VIC counters ... NOT available from this
source" on a Central without them.

FI server ports that no IOM fabric port names (uplinks, appliance ports) and
IOM host ports with no blade (empty slots) are left out. Rack servers behind
a FEX are read the same way (`fex-<n>` as the chassis); a rack server cabled
straight to an FI has no IOM and shows its VIC counters only.

Metrics (labels `instance` = UCS domain, `source`; samples carry UCS's
`timeCollected`; the states are re-sent every 5 minutes):

- `sanset_ucs_server_port_up`, `sanset_ucs_server_port_speed_gbps` {`fi`, `port`
  (FI server port `1/17`), `chassis`, `iom`, `iom_port`};
- `sanset_ucs_server_port_<crc_errors|rx_errors|tx_errors|out_discards|tx_bytes>_total`
  {`fi`, `port`, `chassis`, `iom`} (the FI end of the link);
- `sanset_ucs_iom_port_up` {`fi`, `chassis`, `iom`, `port`, `kind="host"`, `server`};
  `sanset_ucs_iom_port_<crc_errors|rx_errors|tx_errors|out_discards|tx_bytes>_total`
  {`fi`, `chassis`, `iom`, `port`, `kind` = `fabric` (the IOM end of a
  link) or `host` (with `server`)};
- `sanset_ucs_vhba_<rx_bytes|tx_bytes|rx_errors|tx_errors|rx_dropped|tx_dropped>_total`
  {`fi`, `server`, `vhba`, `wwpn`};
- `sanset_ucs_server_stats_available` {`instance` = source}: 1 when the
  hourly read got counters.

Series at site scale (about 320 chassis, 2,540 blades, 10,000 vHBAs, UCS
Manager sources): about 2,600 links x 7 + 5,100 host ports x 5 + 10,000 vHBAs
x 6, about 103k; with UCS Central only, the states: about 8k.

Where it shows:

- **FI page**: "Server ports" (FI port, chassis, IOM port, state, speed;
  with counters load and errors in the last hour at both ends), worst first.
- **UCS domain page** (`/fabric/fi/<domain>`): per FI "n of m server ports
  up (k chassis), errors 1h", linking to that table.
- **Host page**, tab Paths: "Blade side of each HBA": VIC errors and drops
  (1 h) and traffic, the IOM host port and its errors, the chassis' links to
  the FI (up, busiest, errors). `GET /api/hosts/{vc}/{name}/ucs-links`.
- **Why-is-it-slow, FI step**: four checks per FI of the VM's paths:
  "Blade link errors, last hour (VIC and IOM host port)", "Chassis links to
  this FI down", "Errors on the chassis' FI server ports, last hour",
  "Utilisation of the chassis' FI server ports"; cause `fi-server-link`
  (docs/diagnosis.md). A blade is found by `ucs_vhbas.server` (no new
  topology table: `PathRow.UCSServer`, `HBAHop.Server`).

Calls (docs/source-load.md), in the same session as the rest: UCS Manager
+6 hourly (3 state classes, 3 counter classes) and +3 per 5 minutes; UCS
Central without statistics +7 hourly (2 state classes, `etherErrStats` at 5
data managers) and none per 5 minutes; a Central that does answer counters
(as sansim's) +5 hourly and +3 per 5 minutes. sansim serves all of
them on its Central (`-fault ucs-no-stats` answers no counters, as Central
2.0+; `-fault ucs-server-link` plants CRC errors on the first host's IOM 1
host port and receive errors on its VIC host-fc-1).

Assumptions to check with the probe (field check table: `etherSwitchIntFIo.peerDn`,
`etherServerIntFIo.peerDn`, `etherErrStats.fcs`, `etherTxStats.totalBytes`,
`adaptorVnicStats.errorsRx`): class and attribute names are from the UCS
Manager object model; the dn layouts `chassis-<n>/slot-<n>/(fabric|host)/port-<n>`
and `switch-<A|B>/slot-<n>/switch-ether/port-<n>` (under `compute/sys-<id>/`
on Central); that Central answers `etherSwitchIntFIo` and `etherServerIntFIo`
from its inventory; and that a wcard `inFilter` works on the stats classes
(if not, every port is answered and the unknown ones are dropped here).

## Assumptions to check

`sanset probe` checks each of these keys in its field check table (found / empty / MISSING). See docs/site-day.md.

- Class and attribute names come from Cisco's UCS Central Python SDK (ucscsdk
  0.9): `adaptorHostFcIf.wwn`, `switchId`, `vnicDn`; `computeSystem.id`, `name`;
  `fcPIo` under `compute/sys-<id>/switch-<A|B>/slot-<n>/switch-fc/port-<n>`.
  Not yet run against a real Central. `sanset probe -source <name>` prints
  vHBAs and FC uplinks per domain; if a domain shows 0 vHBAs, Central may not
  have finished its inventory sync for it.
- FC uplinks: an `fcPIo` that is admin disabled, has a role other than
  `network` (FC storage port, direct attach) or has no SFP (`sfp-not-present`:
  an uncabled port of a converted unified-port block) is not an uplink and is
  left out, so the fabric page's "uplinks up" is not amber for ports nobody
  uses. Breakout FC ports (`.../switch-fc/aggr-port-<n>/port-<m>`, 6536) are
  kept as `slot/n/m`. Check with the probe that `adminState` and `ifRole` are
  filled on Central's `fcPIo`.
- `fabricFcSanPcEp` dn `.../san/<A|B>/pc-<id>/ep-slot-<n>-port-<m>` (UCS
  Manager `fabric/san/...`, under `compute/sys-<id>/` on Central) is from the
  UCS Manager object model; check it on Central with the probe.
- `fcStats`, `fcErrStats` and `dcxVc` on Central: the probe prints whether
  they answered ("port counters ... NOT available" is the expected answer on
  Central 2.0+). `faultInst` with an `inFilter` `wcard`: if Central refuses
  the filter, faults are left out (the probe says so).
- UCS speeds: `fcPIo.operSpeed` like `32gbps`; `fabricFcSanPc.operSpeed` is
  taken as the member speed and the channel speed is the sum of members up.
- Hosts and blades are joined by WWPN only (vHBA = ESXi HBA), never by host,
  service profile or blade name, so FQDN vs short names and profile names that
  differ from the host name do not matter.
- Domains in Intersight Managed Mode are not in UCS Central: their vHBAs have
  no FI and count as "unknown" in FI impact.
- Only vHBAs of servers with an associated service profile show up (the adaptor
  reports a WWPN only then). That is all the SAN path needs.
- One `configResolveClass` per class returns every domain. At this site's size
  (about 2,540 hosts, so about 10,000 vHBAs) that is a few MB of XML per hour.
- vHBA WWPNs in UCS are the same values kuparashit reports as ESXi `pwwns`.
  The Fabrics page shows how many are known ESXi HBAs.
- Several Central versions are in use on site; the classes used here exist
  since Central 1.1.

## Real-site tolerance (sansim `ucs-*` modes, docs/simulation.md)

- Cookie expired mid-read (`552`, "Authorization required"): one new login per
  session, the call is repeated, and the new session is logged out at the end.
  "Maximum sessions" is never answered with a new login.
- Error answers (`errorCode` in a 200) for `fcPIo`, `fabricFcSanPc`,
  `fabricFcSanPcEp` or `dcxVc` no longer fail the hourly read: those parts are
  kept from the last good read of each domain. Only `computeSystem` and the
  vHBAs (below) are required.
- `adaptorHostFcIf` refused or empty for every domain: the vHBAs are read from
  the service profiles (`lsServer` `pnDn` names the domain, `vnicFc` the WWPN
  and FI): two more calls, only in that case.
- A WWPN that is not 16 hex digits after normalising (`N/A`,
  `not-applicable`) is left out and counted; all zeros, `0` and `derived` mean
  "not assigned". `switchId` other than A/B (`NONE`), and vHBAs of profiles
  with no server, are left out and counted. FI letters are read in either case.
- Each of these is a plain line in `sanset probe` ("ucs data") and a
  `sanset_source_problems_total{source="ucs"}` count. The probe also warns when
  the same WWPN is in more than one domain (default pools reused): the path
  then uses the first domain by name.
- Times with a zone (`...Z`, `+02:00`) are read as written; without a zone the
  15-minute sanity window still applies.
- Answers are read leniently (sansim `ucs-bad-xml`): a Latin-1 or Windows-1252
  byte in a description, a control character, an HTML entity (`&nbsp;`) or an
  ISO-8859-1 declaration no longer fails the whole class (with `computeSystem`
  or `lsServer`, the whole hourly read). Such characters are read as Latin-1 or
  spaces and counted (problem `xml_cleaned`).
- Domain names (sansim `ucs-domain-states`): a name that another domain already
  has in any case, or that maps to the same file name (`ucs dc1`, `ucs_dc1`),
  gets ` sys-<id>`. A domain keeps the name it had while Central still names
  it the same or not at all, so a blank name for one read or a namesake that
  left Central does not rename it (or hand its file and history to another
  domain). Sys ids are ordered as numbers.
- A domain Central is not in touch with (`operState`, `connState`,
  `connStatus` or `suspendState` saying lost, suspended, unreachable,
  unregistered or disconnected) keeps its last good inventory whenever it
  answers fewer vHBAs, for as long as that lasts (problem
  `domain_stale_kept`); the probe prints the state per domain. Attribute
  names to confirm on site with the probe.
- The same WWPN twice in one domain (a profile moving between blades, or a
  global profile and its domain copy in the `lsServer` fallback) is one vHBA,
  the one with a profile and server; counted (sansim `ucs-dup-vhbas`).

## Sessions, error answers and domain state (hunt c1, 2026-12)

- **Logout always.** The session is logged out by a deferred call: on error,
  on a cancelled cycle (leader lost, shutdown, deadline), and while a panic
  unwinds; it has its own 10 s budget. A failed logout is a problem
  `logout_failed` ("the session stays open on UCS until its session
  timeout"). sansim counts sessions (`Estate.UCSOpenSessions`); the tests run
  40+ cycles with every UCS fault and expect 0 open.
- **No second aaaLogin after a timeout.** UCS calls wait up to 2 minutes for
  the answer to start (`ucs.AnswerWait`; Central builds the whole class answer
  first) and a call that timed out is not sent again in that cycle. A repeated
  login whose first try did reach Central would leave a session SANset has no
  cookie for; with 12 tries an hour the 32-session cap is hit in under 3 hours.
- **Refresh.** The login answer's `outRefreshPeriod` (600 s) is kept; a call
  made less than a minute before it ends first sends `aaaRefresh` (as
  ucscsdk does). A refused refresh is a problem `refresh_failed`; the next
  552 then logs in once more.
- **Errors in a 200.** The answer's root element must be the method sent or
  `<error>`. Any other root (an HTML sign-in page of a proxy, another
  service), an empty body, text or an answer cut mid-way is an error that
  names what came back ("an HTML page: a proxy ... answered"), never "0
  objects". The answer is decoded as it arrives, object by object.
- **Plain reasons.** Error 551 says "wrong user name or password ...", the
  session cap (572 or "maximum session limit") says "the UCS user has all its
  sessions open (32 per user by default) ...", 552 says the cookie is no
  longer valid. Same text on the Sources page, the log and the probe.
- **No domains.** `computeSystem` with no object is an error
  (`ErrNoDomains`): every domain keeps its last good file, instead of all of
  them being counted as gone and removed after 3 reads.
- **Lost visibility.** One more hourly call, `extpolClient` (Central's
  registration record of each domain: `operState` registered / lost-visibility
  / unregistered / registering / synchronizing / version-mismatch,
  `suspendState`, `connectionState`; ucscsdk `ExtpolClient`). A domain that is
  not registered and connected is **stale**: its last good inventory is kept
  as it was, for as long as that lasts (not only 3 reads), with `stale`,
  `stale_reason` and `stale_since` in its file, metric
  `sanset_ucs_domain_stale{instance=<domain>}` = 1, a problem
  `domain_stale_kept`, and a warning line in the probe. Assumption to check
  with the probe: `extpolClient.id` is the same number as `computeSystem.id`
  (else the name is matched).
- **Shrink guard per domain.** The "0 or less than half of the vHBAs" guard
  counted all domains under one key: a healthy domain reset the count of a
  shrunk one (kept forever), and two shrunk domains were accepted after two
  reads. It now counts each domain on its own.
- **Renamed domain.** A domain whose `computeSystem` id comes back under a new
  name drops its old name at once (problem `domain_renamed`) instead of
  carrying its vHBAs in two domains for three hours.
- **Duplicate names** go to the lowest numeric id ("999" before "1010").

## Uplink load and "one uplink down"

The FI page's **Uplink load and one uplink down** table (and the switch page's
FI rows, `GET /api/fabric/fi-load?switch=`) gives, per FI uplink or SAN
port-channel: the vHBAs and hosts on it, their combined nominal speed against
the uplink's (UCS reports no vHBA speed: each counts 10 Gb/s, said on the page),
last week's peak at the MDS end (5-minute, the busier direction), and the same
with one down. A port-channel with two or more members up loses its biggest
member; a single uplink (or a one-member channel) is lost and its vHBAs repin to
the FI's other uplinks on that fabric, judged against the FI's coincident peak
(the lanes added at each moment, not peaks summed). Past 80% at that peak is an
issue on the FI page; `GET /api/fabric/fi-load` (no switch) lists every FI with one.
vHBAs are counted by the FI's pinning (dcxVc) when UCS gives it, else by the MDS
logins behind each uplink's port (said as "by logins"), else, with one uplink,
all of them. Load not read for a lane: "not known", never an issue. No new call.

## vHBA VSAN vs the uplink trunk (check `vhba_vsan_not_trunked`)

A vHBA that is not logged in, whose VSAN no MDS port its FI lands on carries,
is a critical finding. The vHBA's VSAN comes from answers already read: the
circuit's `dcxVc` `vnet`, or `vnicFcIf` `vnet` when that class was read for
WWPNs. The MDS side comes from the `show interface` every cycle already reads
(`trunk_vsans_up` in JSON, `Trunk vsans (up) (...)` in text, NX-OS 8.4 to 9.4;
an F port that does not trunk carries its port VSAN). Either side missing, a
port down, or a landing port not known: stored as `unknown`
(`vhba_vsan_trunk`), never a finding. No new call to UCS or the MDS.
