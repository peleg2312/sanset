# MDS collector

One source per switch (`type: mds`). Each 5-minute cycle is **one** NX-API call
(`POST /ins`, `cli_show`, JSON) with the counter commands joined by ` ;`.
Once an hour the same call also carries `show flogi database` and, when
`mds.zones` is on, `show zoneset active`. The n-th switch in the config runs
n × 25 s after the boundary.

Read-only: the client only sends `cli_show`, and every command must pass
`config.SafeShow` (starts with `show `, no `;`, `|`, `>` or newline). Use a
`network-operator` account anyway.

## What it produces

- Counters per FC / port-channel port, labelled `instance`, `fabric`, `port`:
  `sanset_mds_port_{rx,tx}_{bytes,frames}_total`, `_crc_errors_total`,
  `_{rx,tx}_errors_total`, `_{rx,tx}_discards_total`, `_{rx,tx}_bytes_per_second`,
  `_utilization_ratio`, `_up`, and when the release reports them
  `_txwait_total`, `_rxwait_total` (NX-OS 8.5+), `_credit_loss_total`, `_timeout_discards_total`.
  The congestion page reads TxWait and RxWait as culprit, victim or spreading (docs/congestion.md).
  NX-API has no sample time, so samples carry the collection time. Counters are
  cumulative, so a missed cycle is covered by the next delta (no-gap rule 3).
- Inventory (ports, FLOGI/FDISC logins, active zones) saved to
  `collector.inventory_dir/mds-<name>.json`. The topology job rebuilds
  `topology.db` when it changes. A failed zoneset read keeps the previous zones.
- Topology: `fabric_logins`, `zones`, `zone_members`, `switch_ports`, `switches`.
  The VM path gets the MDS port and VSAN of each HBA and the zoned array ports.
  Issues: `hba_not_logged_in`, `hba_not_zoned` (only on a fabric whose zones
  were read), `zone_member_unresolved`.
- SFP optics, hourly, in their own call: `show interface transceiver details`
  gives `sanset_mds_sfp_{rx,tx}_power_dbm`, `_temperature_celsius` and the
  optic's own `_{rx,tx}_power_{warn,alarm}_low_dbm` (state series). `mds.optics: false`
  turns it off; a release that refuses the command is asked again a day later.
  See docs/optics.md.
- SAN Analytics, where the switch has it: per-flow ECT and DAL counters
  (`sanset_mds_flow_*`), one `show analytics query` per side per cycle, plus
  per-LUN detail on demand. See docs/flows.md.

## Assumptions to check on site (`sanset probe -source mds-a1`)

| Assumption | Where it comes from | Probe shows |
| --- | --- | --- |
| `show interface` keys (`rx_invalid_crc`, `rx_bytes`, `rx_rate_bytes_ps`, `oper_speed`, ...) | Cisco MDS NX-API reference | `samples`, `ports` |
| TxWait / RxWait / credit loss keys contain `txwait` / `rxwait` / `credit_loss` / `timeout_discard` in `show interface counters detailed` | not documented per release | which keys matched, or "no matching key" |
| `show interface transceiver details` rows carry `interface`, and beneath it keys naming Rx/Tx power (`rx_pwr`, `tx_pwr`), `temperature` and their low warning / alarm levels (`*_warn_lo`, `*_alrm_lo`), values as numbers or strings with units | Nexus NX-API layout; MDS not documented | `optics`: ports read and the keys that matched |
| `show zoneset active` rows carry `zone_name` and members carry a `wwn` | not documented in the NX-API reference | zones, members without a pWWN |
| Server vHBAs appear in the MDS FLOGI database (UCS FIs in NPV / end-host mode) | standard UCS design | `flogi logins` count |

The site runs NX-OS 8.4 to 9.4. The parsers do not bind to one release: they
accept a single row sent as an object, numbers sent as strings, and pick rows
by the keys they carry. The hourly call also runs `show version` (last, so a
failure cannot shift the other outputs) and the Sources page shows each
switch's release (`nxos_ver_str`, or `sys_ver_str` / `kickstart_ver_str` on 8.x).

If a release names a key differently, only `fuzzyCounters` / `exactCounters`
in `internal/sources/mds/parse.go` need a new entry.
