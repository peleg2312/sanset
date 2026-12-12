# MDS collector

One source per switch (`type: mds`). Each 5-minute cycle is **one** NX-API call
(`POST /ins`, `cli_show`, JSON) with the counter commands joined by ` ;`.
Once an hour the same call also carries `show flogi database` and, when
`mds.zones` is on, `show zoneset active` and `show device-alias database`, and
`show port-channel database` (members of each port-channel, docs/portchannel.md).
The n-th switch in the config runs n × 25 s after the boundary; adding or
removing a switch moves the switches after it to their new slot. With more
switches than 25 s slots in the interval (13 or more at 5 minutes) the gap
shrinks to interval / switches, so each switch keeps a slot of its own.

NX-API answers XML above 1 MB and refuses one reply above 10 MB (413). When
the joined call is refused as too large, each command is asked alone, and a
command still too large alone (on a big fabric, `show zoneset active`) is read
in NX-API chunk mode (XML, piece by piece with the `sid` of the previous
answer until `eoc`). `sanset probe` says when it had to (`chunk mode`).

Zone members given other than by pWWN are resolved in the topology build:
by fcid (FLOGI database), fwwn (the logins on that switch port), interface
(`interface fc1/5 swwn ...`: NX-API puts the switch WWN in the member's
`wwn`; the logins on that port of the switch with that WWN, read once with
`show wwn switch` as text; given as `interface fc1/5 domain-id 10` instead,
the logins on that port whose FCID carries domain 10) and device-alias (the device-alias database, also
for members that are offline). A release that refuses `show device-alias
database` is asked again a day later.

IVR: `show ivr zoneset active` rides in the same hourly call. A switch without `feature ivr` refuses it
(not an error) and is asked again a day later; JSON in an unknown layout is read as text (layout: Cisco
TechNote 200087). IVR zones are stored with no VSAN and zoneset `IVR <name>`; each member is zoned in its
own VSAN. A zone member (regular or IVR) logged in on this fabric only on other VSANs than the one it is
zoned in is not zoned by it: the zone page lists it as "other VSAN" and the build issues `zone_vsan_mismatch`.
Port names are joined in one spelling: the switch's `show interface` name (`portNameKey`: case, spaces,
`san-` prefix and leading zeros ignored). An FI SAN port-channel to an MDS F-port-channel logs in with the
port-channel's WWN: the FI uplinks are found by port-channel membership (`FIPinnedBy` `portchannel`).
While a configured switch is unread, an array port logged in nowhere is unknown, not down, in impact
(`UnknownWhy` `login`). A fabric letter whose switches sit at two sites stores the zoneset per site; letter
totals and per-WWPN zone counts count each zone once, and FCID, domain-id and alias members the zone's site
does not know resolve at the one other site that has them.

WWNs are read in any form (colons or none, upper case, `0x`, dashes);
san-port-channel and vfc interface members keep their names; members SANset
cannot resolve (symbolic-nodename, ip-address) are counted as unresolved, not
dropped. NX-OS copies port descriptions into JSON unescaped (a tab, a
backslash): such an answer is repaired and read (problem `json_repaired`,
probe line `json repaired`) instead of failing every port's counters. A saved
`mds-<switch>.json` that cannot be read is left out of the topology build
(problem `inventory_unreadable`) until the next hourly read rewrites it; it
no longer stops the build.

A cycle whose port counters came back is a success (last success, fresh
numbers) even when a side read failed (zoneset refused, optics, health,
hardware, flows): that error is logged once as "cycle partly failed", and the
Sources page shows it under the switch ("last cycle ...", from
`sanset_source_last_error_timestamp{reason}`, which every source exports) with the data
problems of the last hour. `sanset probe` says CHECK for it, not FAILED.
A switch whose release reports no TxWait (8.2) is named on the Congestion
page and the FI page says slow drain "not measured" for uplinks landing on it.

Read-only: the client only sends `cli_show`, and every command must pass
`config.SafeShow` (starts with `show `, no `;`, `|`, `>` or newline). Use a
`network-operator` account anyway.

## What it produces

- Counters per FC / port-channel port, labelled `instance`, `fabric`, `port`, `port_kind`:
  `sanset_mds_port_{rx,tx}_{bytes,frames}_total`, `_crc_errors_total`,
  `_{rx,tx}_errors_total`, `_{rx,tx}_discards_total`, `_{rx,tx}_bytes_per_second`,
  `_utilization_ratio`, `_up`, and when the release reports them
  `_txwait_total`, `_rxwait_total` (NX-OS 9.3(2)+, 64G ports, per Cisco), `_credit_loss_total`, `_timeout_discards_total`.
  Link causes (round 2, `linkcounters.go`), from the same `show interface counters detailed` answer, no new call:
  `_link_resets_total` (OLS + NOS + LRR, each direction once), `_link_failures_total` (link failure +
  loss of sync + loss of signal), `_fec_corrected_total`, `_fec_uncorrected_total`; a key the release does not print gives no series.
- DIRL (`dirl.go`): `sanset_mds_port_dirl_rate_percent{instance,fabric,port}` (ingress rate a port is
  held to, only ports below 100 %) and `sanset_mds_dirl_limited_ports{instance,fabric}`, from
  `show fpm ingress-rate-limit status`. Asked inside the joined 5-minute counter call (no extra call;
  one more call on a switch that is read command by command) and only on a switch at NX-OS 8.5(1) or
  later whose config backup shows `feature fpm` and a port-monitor counter with portguard `DIRL`. A switch
  that refuses the command is not asked again for 24 h; without a config copy it is never asked. On
  an NPV site the limited port is usually the port-channel to a UCS FI: every host behind that FI is slowed.
  `port_kind` is `portchannel` (the logical `port-channel N` / `san-port-channel N`, known by
  name) or `port` (every physical port, members included: a member label would flip after each
  restart until `show port-channel database` is read). The switch counts a channel's traffic on
  the logical interface AND on each member, so any sum, count or average over ports must use
  `{port_kind!="portchannel"}`. Per-port `max by (instance, port)` is safe. A reset of the switch counters (`clear counters`, reload) is a
  plain counter reset for `rate`/`increase`; negative values are dropped at the source.
  Counters are read as the switch prints them (NX-API gives 64-bit values; no 32-bit form is handled).
  The congestion page reads TxWait and RxWait as culprit, victim or spreading (docs/congestion.md).
  Utilisation is the busier direction's bytes/s against the FC data rate of
  the operating speed: N Gbps carries N*100 MB/s (32GFC 3200 MB/s), not N/8 GB/s,
  so a full link reads 100%, not 80%; capped at 1; vfc uses bits/8. No speed
  (auto, none) means no utilisation; a port-channel without a speed gets the sum
  of its up members'. A bare speed number under 1000 is Gbps, else Mbps.
  TxWait/RxWait are only the 2.5 µs tick counts: keys naming a percentage or a
  1s/1m/1h/72h window are never added in. NaN, Inf and negative counters are
  dropped. When a counter repeats in nested groups, the row's own (or the
  "total" group's) value wins.
  NX-API has no sample time, so samples carry the time the switch answered
  (not the cycle's tick: a retry or slow-down pause would skew a rate). Counters are
  cumulative, so a missed cycle is covered by the next delta (no-gap rule 3).
- Inventory (ports, FLOGI/FDISC logins, active zones) saved to
  `collector.inventory_dir/mds-<name>.json`. The topology job rebuilds
  `topology.db` when it changes. A failed zoneset read keeps the previous zones.
- Topology: `fabric_logins`, `zones`, `zone_members`, `switch_ports`, `switches`.
  The VM path gets the MDS port and VSAN of each HBA and the zoned array ports.
  Issues: `hba_not_logged_in`, `hba_not_zoned` (only on a fabric whose zones
  were read), `zone_member_unresolved`.
  Partial data (docs/mds.md, topology): a switch's saved inventory is kept while it
  does not answer; after `MDSMaxAge` (3 h) it is stale, and a WWPN it lists that a
  fresh switch also lists (an HBA moved) follows the fresh switch. The zoneset is
  fabric-wide: each zone comes from the freshest switch copy (`zones_at`), and a zone
  only a copy 3 h older still lists is dropped. While a configured switch has no
  inventory, or only one fabric is polled, an HBA logged in nowhere is
  `hba_login_unknown` (info), not `hba_not_logged_in`, and its host is not called
  one-fabric; switch impact counts its lanes as not judged. A FLOGI answer with no
  login while F ports are up keeps the last logins (cycle error says so). A new
  collector (restart, failover, reload) starts from the saved inventory.
- SFP optics, hourly, in their own call: `show interface transceiver details`
  gives `sanset_mds_sfp_{rx,tx}_power_dbm`, `_temperature_celsius` and the
  optic's own `_{rx,tx}_power_{warn,alarm}_low_dbm` (state series). `mds.optics: false`
  turns it off; a release that refuses the command is asked again a day later.
  See docs/optics.md.
- Switch health, every `mds.health_every` (default 6h), in its own call: ten
  plain show commands (resources, flash, cores, CFS and zone locks, FCNS vs
  FLOGI, modules, creditmon, version) give `sanset_mds_health_{value,check,detail}`.
  See docs/switch-health.md.
- ISL peers (`show topology`, hourly in the inventory call) and switch
  hardware, licences and VSANs (one call every `mds.health_every`): see
  docs/fabric-map.md.
- SAN Analytics, where the switch has it: per-flow ECT and DAL counters
  (`sanset_mds_flow_*`), one `show analytics query` per side per cycle, plus
  per-LUN detail on demand. See docs/flows.md.
- SAN Analytics ITL rows every `mds.itl.every` (15m), the cycle's one extra read:
  per-path latency, I/O size, outstanding I/Os and errors (`sanset_mds_path_*`),
  the slowest ITLs per switch (`sanset_mds_itl_*`). See docs/path-latency.md.

## Assumptions to check on site (`sanset probe -source mds-a1`)

`sanset probe` checks each of these keys in its field check table (found / empty / MISSING). See docs/site-day.md.

| Assumption | Where it comes from | Probe shows |
| --- | --- | --- |
| `show interface` keys (`rx_invalid_crc`, `rx_bytes`, `rx_rate_bytes_ps`, `oper_speed`, ...) | Cisco MDS NX-API reference | `samples`, `ports` |
| TxWait / RxWait / credit loss keys contain `txwait` / `rxwait` / `credit_loss` / `timeout_discard` in `show interface counters detailed` | not documented per release | which keys matched, or "no matching key" |
| Link reset / link failure / FEC keys in `show interface counters detailed` contain `ols`, `nos`, `lrr`, `link_fail`, `sync_loss`, `signal_loss`, `fec_corrected`, `fec_uncorrected` (any prefix `rx_`/`tx_`/`input_`/`output_`, Cisco spellings like `rx_link_faliures`) | guessed from CLI names; JSON keys not documented | per metric: which keys matched, or "no matching key" |
| `show fpm ingress-rate-limit status` rows carry `interface` and `ingress_rate_perc` (TABLE_interface_ingress_rate) | Cisco NX-API reference (fpm), 8.5(1)+ | `dirl`: asked or why not, ports limited |
| `show interface transceiver details` rows carry `interface`, and beneath it keys naming Rx/Tx power (`rx_pwr`, `tx_pwr`), `temperature` and their low warning / alarm levels (`*_warn_lo`, `*_alrm_lo`), values as numbers or strings with units | Nexus NX-API layout; MDS not documented | `optics`: ports read and the keys that matched |
| `show system resources`: `cpu_state_idle` (or `_user` + `_kernel`), `memory_usage_total` / `_used` / `_free`, `current_memory_status` | Nexus NX-API layout | `health: show system resources` keys |
| `show system internal flash` has a row whose value names `/bootflash` with df columns (`1K-blocks`, `Used`, `Available`, `Use%`) in KB | NX-OS CLI columns; JSON not documented | `health: show system internal flash` keys |
| `show cores` rows carry `process_name` / `pid` and a `date`; an empty body means no cores | CLI columns | `health: show cores` keys |
| `show cfs lock` rows carry an application key (`application_name`) and `user_name` | CLI columns | `health: show cfs lock` keys |
| `show zone status` rows carry `vsan_id` and `session` ("none" when free) | CLI columns | `health: show zone status` keys |
| `show fcns database local` rows carry `fcid` under a row with `vsan_id` | CLI columns | `health: show fcns database local` keys |
| `show module` rows carry `modinf` + `status`, and `modwwn` + `sw` (software version) | Nexus NX-API layout | `health: show module` keys |
| `show process creditmon credit-loss-events` answers JSON at all; rows carry `interface` and a `timestamp` like `Thu Dec  3 10:11:12 2026` | not documented; may be text-only on some releases | refused, or the keys read |
| `show version` carries `kern_uptm_{days,hrs,mins,secs}`, `rr_reason`, `rr_ctime` | Nexus NX-API layout | `health: show version` keys |
| `show zoneset active` rows carry `zone_name` (or `name`) and members carry `type`, `wwn`, `fcid`/`online_fcid`, `dev_alias`, `intf_fc`/`intf_port_ch` | NX-API reference, `show zone active` (same member rows); zoneset layout not shown there | zones, members without a pWWN |
| `show device-alias database` rows carry `dev_alias_name` and `pwwn` | NX-API reference (device-alias) | `device-alias database` count |
| `show wwn switch` prints `Switch WWN is xx:xx:...` (read as text) | CLI; the swwn Cisco says to use in interface zone members | `switch wwn` |
| Server vHBAs appear in the MDS FLOGI database (UCS FIs in NPV / end-host mode) | standard UCS design | `flogi logins` count |

The site runs NX-OS 8.4 to 9.4. The parsers do not bind to one release: they
accept a single row sent as an object, numbers sent as strings, and pick rows
by the keys they carry. The hourly call also runs `show version` (last, so a
failure cannot shift the other outputs) and the Sources page shows each
switch's release (`nxos_ver_str`, or `sys_ver_str` / `kickstart_ver_str` on 8.x).

### Site probe, MDS 9710 NX-OS 9.4(2a) (2026-12-09)

- `show zoneset active`, `show interface transceiver details` and `show cfs lock`
  answered JSON with keys the parsers did not know (zones read 0, optics none).
  `show zone status` has `session` and `single-session` ("unsupported"); the old
  parser read any key containing "session" and failed the locks check on every VSAN.
- Now: when a command's JSON is refused ("Structured output unsupported", code
  501, kept apart from "too large") or parses to nothing, it is asked once more as
  printed text (`cli_show_ascii`) and read with `ParseZonesText`,
  `ParseOpticsText`, or the text lock parsers. The probe's `text mode` line names them.
- Lock check: only keys that name the session or lock itself count, and only
  values that name a holder (`cli [admin]`), not sizes or "unsupported".
- NX-API waits up to 150 s for an answer (was 30 s); a failed joined hourly call
  is asked one command at a time so the counters still arrive; the optics read
  runs in a cycle without the inventory and a failure waits 30 minutes.
- Round 2 (same day): every health command (system resources, internal flash,
  cores, cfs lock, zone status, module, creditmon, version) has a text parser
  too (healthtext.go). A command whose JSON is refused, left out because it broke
  the joined call, or answered with no known key is asked as text in one call
  (one by one if that call breaks too).

| Command | 8.4 (8.2 too, plus no JSON for flogi and counters detailed) | 9.2 | 9.4 (site probe) | SANset reads |
| --- | --- | --- | --- | --- |
| show zoneset active | JSON | JSON | JSON, other keys | JSON, else text |
| show interface transceiver details | no JSON (501) | JSON | JSON, other keys | JSON, else text |
| show cfs lock / show zone status | no JSON (501) | JSON | other keys; `single-session` | JSON, else text |
| show cores / show module | no JSON (501) | JSON | JSON (cores, module keys partly differ) | JSON, else text |
| show process creditmon credit-loss-events | no JSON, breaks joined call | JSON | no JSON, breaks joined call | text |
| show interface counters detailed | JSON | JSON | JSON, RxWait/credit-zero keys differ | JSON only (per cycle; keys need a capture) |

  The 8.4 and 9.2 columns are what the simulator assumes (`sansim -mds-releases`),
  not yet seen on site; text works whichever way a release answers.
- Site, same evening: on some switches `show flogi database` was too large for
  one reply and its chunk mode failed at piece 50; slow switches failed with
  "timeout awaiting response headers". Now an answer too large for one reply is
  first asked as printed text (several times smaller; FLOGI, name server,
  zoneset, optics, health), and only then in chunk mode, where a lost piece is
  asked once more. A joined call that times out is not sent again: the client
  splits it, one command per call, and keeps that switch split
  (`mds.answer_timeout`, default 150s; probe line `slow switch`).
  sansim: `-mds-releases 9.4` makes FLOGI / FCNS too large with chunk mode
  failing, `-mds-slow some|all` delays joined calls.
- NX-OS 8.2(1) is on site too (below the 8.4 we assumed): "no JSON output for
  this command on this release". Now a FLOGI, zoneset or health command without
  JSON is read as text; an extra counter command without JSON
  (`show interface counters detailed`: TxWait, credit loss) is left out for a
  day instead of failing the cycle. The analytics answer may print a line before
  its JSON ("invalid character 'T'"): the JSON is read wherever it is, and an
  answer with none counts as no rows. sansim `-mds-releases 8.2`.
- Site, 2026-12-10: one switch failed with "counters answered but no port read",
  then "no inventory yet: no ports in the counters". Now the `show interface` row
  name is read from any interface key (`interface`, `interface_name`, `intf`,
  `if_name`, `ifName`..., case ignored, or rows keyed by the port name), names are
  normalised (`FC01/01` -> `fc1/1`, `port-channel 5` -> `port-channel5`), and when
  the JSON still gives no port (or is refused) the printed `show interface` is read
  (`ParseInterfacesText`: state, WWN, mode, FCID, VSAN, speed, rates, frames,
  bytes, discards, errors, CRC, OLS/LRR/NOS, B2B credits, TxWait). That switch then
  reads text for a day (one call, first), JSON is tried again daily; probe line
  `text mode`. With neither readable the error lists the first 15 keys seen.
  sansim faults `mds-iface-keys`, `mds-iface-text`.
- Same day: slow switches hit "cycle deadline reached before the switch answered
  everything". Now counters come first and are always kept; on a split (slow)
  switch an inventory or health command is started only when the time left before
  the cycle deadline covers the answer time seen for it (at least 10 s, plus a
  quarter; capped at `mds.answer_timeout`). Commands not reached are carried over
  and asked first in the next cycles (after the counters), the answers collected,
  and the inventory / health judged when complete (last good kept meanwhile). Such
  a cycle is not failed: its reason says "inventory continues next cycle: N of M
  commands read". After 6 cycles the commands still unread count as failed. The
  Switch health page shows why a switch has no health read yet (problem
  `health_unread`). Same per-switch load: each command is asked once per round.
- Still to map from a capture (`sanset probe -capture DIR`): the JSON keys of
  these commands, RxWait / TxWait / credit-zero in `show interface counters
  detailed`, `show cores`, `show module` (`modinf`), `show version` (`rr_ctime`),
  and `show process creditmon credit-loss-events` (breaks the joined call).

## NX-API transport: sessions, failures, what the error says

- **Session.** The first call logs in (basic auth); the switch answers with an
  `nxapi_auth` cookie, sent instead of the password until it is 7 minutes old
  (NX-OS ends it at 600 s, not configurable:
  https://developer.cisco.com/docs/nx-os/nx-api-cli-security). So a switch sees
  one login per ~7 minutes per poller, not one per call and not a 401 every
  other cycle. A 401 to a cookie: one re-login, the call is sent again. A
  chunked read starts on a fresh session. `sanset_mds_nxapi_logins_total{instance}`
  counts logins; a switch that sets no cookie is a problem `nxapi_no_session`
  (every call a full AAA login); probe line `nxapi session`.
- **Refused login (401 without a cookie).** That password is not sent to that
  switch again for 15 minutes, and not to any switch once two switches refused
  it: a wrong or expired password must not lock the AD/TACACS account. A changed
  password Secret is tried at once. The error names the switch, user and time.
- **A refused command** may come back as HTTP 400/500 with every command's
  output in the body: the good outputs are read, the refused one is that
  command's error (`code msg clierror`), nothing is retried; a command "not ran
  due to previous failures" is asked alone.
- **Cut answers** (connection reset, EOF mid-body, JSON or XML that ends early,
  no byte for 60 s once the answer started) are asked once more after 1 s.
- **Every other failure** gives one `NX-API call failed` log line (switch,
  host, reason, hint) and an error on the Sources page / probe that says what
  to do. Reasons: `auth`, `login_held`, `forbidden`, `no_nxapi` (404: wrong
  port), `backend` (502/504), `refused` (`feature nxapi` off or wrong port),
  `connect_timeout` (firewall / `nxapi use-vrf`), `dns`, `unreachable`,
  `tls_untrusted` (set `ca_file`), `tls_name` (cert without SAN, NX-OS's default
  CN=nxos: Go refuses it; or set `tls_server_name`), `tls_cert`, `tls_not_tls` /
  `http_on_tls` (http vs https on the port), `tls_handshake` (switch offers
  only TLS < 1.2: `nxapi ssl protocols`), `not_nxapi` (an HTML page answers),
  `request_refused`, `cut`, `stalled`, `answer_timeout`, `deadline`. For these
  login / network / TLS failures the hourly joined call is not split into one
  call per command (that would only repeat the failure).

If a release names a key differently, only `fuzzyCounters` / `exactCounters`
in `internal/sources/mds/parse.go` need a new entry.

## JSON keys per release (checked against Cisco and real 9.4 answers, 2026-12-09)

Sources: Cisco MDS NX-API reference 8.5(1) and 9.4(x) (zoning, topology,
port-channel, device-alias, flogi, interface pages), Cisco's mdssdk
(`nxapikeys/*.py`), and real MDS 9132T 9.4(3) / 9148V 9.4(5) answers in
NetApp Harvest's Cisco collector test data. Full matrix with URLs:
docs/mds-version-matrix.md (hunt notes).

| Command | Real keys SANset now reads | Was |
| --- | --- | --- |
| show interface transceiver details (9.4) | port named `interface_sfp`; values `"0.85 dBm"`, `"42.19 C"` under TABLE_calib/…/ROW_detail | port looked for under `interface`: 0 optics from JSON, a text call every hour |
| show environment (9.4) | TABLE_temp_info/ROW_temp_info `cur_temp`, `major_thres`, `minor_thres`; `--` = no reading | thresholds unread; `--` read as 0 °C |
| show topology | VSAN as `id` on ROW_topology_vsan | VSAN 0 on every ISL |
| show zoneset active / show zone active | zoneset and zone named `name`, VSAN `vsan`; fcalias members (`fcalias_member_type`, `fcalias_wwn`, `fcalias_intf_fc`, `fcalias_dev_alias`); `intf_port_ch` an integer | zoneset name empty; an fcalias interface member's switch WWN taken as a pWWN |
| show zoneset active (smart zoning) | role per member: text `init`/`initiator`/`target`/`both` after the member (an fcalias line's role is its members'); JSON `dev_type`/`devtype`/`device_type`/`role` on the member or its fcalias row: **check on site** (no real smart-zoned JSON seen) | roles dropped, fcalias names dropped |
| show zone status (smart zoning) | text `smart-zoning: enabled` under each `VSAN:` block; JSON any key containing `smart_zoning`: **check on site** | not read (running-config `zone smart-zoning enable vsan N` stands in) |
| show port-channel database | TABLE_port_channel_database, member `{port, state}`, members may be `fcip1` | fcip members dropped |
| show interface (9.4) | `txwait`, `rxwait` (9.4(5)), `tx_credit_loss`, `tx_timeout_discards`, `tx_b2b_credit_to_zero` in plain show interface; `rx_invalid_crc` as a string | credit-to-zero unread |
| show flogi database | `total_no_of_flogi` (text: `Total number of flogi = N.`) | not checked |

Every cycle with the hourly inventory now compares the FLOGI rows read with
the switch's own count: a short JSON answer is read again as text (log
`flogi JSON incomplete, read as text`), else the last good table is kept
(problem `flogi_incomplete`). A zoneset read whose zones carry no member at
all is read again as text (problem `zone_members_unread`) instead of making
every HBA look unzoned. sansim: `-fault mds-cisco-json`.
## Status, reasons and schedule (hunt round, 2026-12-09)

- Each cycle reports one line of why (`PullResult.Reason`, recorded as `sanset_source_last_error_timestamp{reason}`, shown on
  the Sources page and as `note why` in `sanset probe`): login refused (401), NX-API
  not listening (connection refused), no NX-API at this URL (404), TLS not trusted,
  timeout, command refused, "3 of 200 ports missing", "inventory 2h05m old (last read
  failed: ...)". A switch whose counters arrive counts as a success (last success moves);
  what it missed makes it **partial**, not failing and not silently healthy. A counter
  answer with no port SANset can read is an error, never "ok, 0 ports".
- The collector logs a switch's problem once when it starts or changes
  (`mds: switch not read` / `mds: switch read in part`) and once when it clears.
- A failed hourly inventory read is tried again 15 minutes later, not in every cycle;
  the last good inventory is kept and its age shown.
- A login refused (401/403), 404, busy answer or unreachable switch is not asked again
  command by command (each Basic-auth try is one more AAA failure towards a lockout).
- On a switch already in one-command-per-call mode, the hourly cycle reads counters in
  their own call first, so a deadline hit during a slow inventory command keeps them.
- One slow extra read per cycle, never in the inventory cycle: optics, then health,
  then hardware, then the config copy (after a restart: +5, +10, +15, +20 min).
- Optics, health and hardware are state: sent every cycle while their last read is
  recent (optics 3 h, health and hardware 2 x `mds.health_every` + 1 h), stamped with the
  cycle time; their values keep the read time. Before, they were re-emitted for only
  15 minutes after each read, so the Switch health page was empty most of the time and
  the health alert resolved and fired again every 6 hours.
- `sanset_pull_lag_seconds` for MDS: now minus the time the switch answered the counters.

## Client limits and self-checks (wave 2)
- Slow switch: after a joined call times out, every command goes alone. After 24 h with no single-command
  timeout, one joined call is tried again (logged); a good one ends slow mode, a timeout keeps it another day.
- One NX-API answer (single reply or the sum of chunk-mode pieces) is held in memory up to 64 MB. Past that the
  read stops, the chunk session is cleared and the Sources page says "answer over SANset's 64 MB memory cap".
- The same switch configured under two names (same switch WWN, management address, or hostname when no WWN)
  is reported after the inventory: log line "MDS switch configured twice", problem `duplicate_switch`, the
  Sources page reason and a probe `duplicate` line. Both stay polled until one is removed from config.
- Adding or removing a switch moves the stagger slots of the later ones; their jobs and state are kept
  (no re-read of inventory, optics, health).
