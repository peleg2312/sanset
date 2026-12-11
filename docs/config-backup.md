# Switch config backup and diff

Like Oxidized or RANCID, but read-only and light. Once a day SANset reads each MDS switch's running
config, masks the secrets, keeps 30 days of copies and shows what changed from one day to the next.

## Reading

- One NX-API call per switch per day: `show running-config` as text (`cli_show_ascii`), through
  `config.SafeShow` like every MDS command. The slot is between 01:00 and 03:00 UTC, spread by switch
  name, so the 12 switches never read together. A switch with no copy from yesterday either (new
  install, missed day) is read at the next cycle. A failed read is retried after an hour.
- Off per switch with `mds.config_backup: false`. Not read by `sanset probe` (no place to keep it).
- Secrets are masked **before** the copy is written: passwords and their hashes, SNMP communities
  (also in `snmp-server host ... version 2c <community>`), SNMPv3 auth/priv keys, TACACS+/RADIUS keys,
  DHCHAP and IKE secrets become `<masked>`. A changed secret still shows as a changed line, never its value.
- Lines that change on every read (`!Time:`, `!Command:`, `!Running configuration last done at:`)
  are dropped, so an untouched switch diffs empty.
- Copies: `<inventory_dir>/mds-config/<switch>/<YYYY-MM-DD>.cfg.gz` (gzip, read time and fabric in
  the gzip header), kept 30 days. Series `sanset_mds_config_backup_timestamp{instance,fabric}`.

## Diff

Every topology build diffs each kept day against the day before (Myers line diff, unified with 3
lines of context; past 20,000 edits it lists added and removed lines by kind instead). Each changed
line is classified by its section (zoning, interfaces, port-monitor, features, vsan, device-alias,
users and aaa, snmp, ntp, logging, fabric services, system, management) into one-line items, e.g.
`zone z_x added`, `zone z_y members changed`, `interface fc1/5 shut`, `port-monitor policy changed`,
`feature analytics disabled`. The first three items are the day's summary.

Every change becomes a **What changed** row of kind `config` with the two copies' read times
(Since/At), refs to the switch, fabric, changed ports, and the WWPNs and ESXi hosts logged in on those
ports, so it also shows on those hosts' and their VMs' pages.

Snapshot tables (no schema bump; an API reading an older snapshot shows "no copies yet"):
`switch_config_copies`, `switch_config_diffs`, `switch_config_latest` (the newest masked copy).

## Where it shows

- **Switch page > Config changes**: the days with a change, one day's diff, what it touches (logins on the
  changed ports, ESXi hosts in the changed zones, computed by SANset), golden rules and the twin compare.
- **Switch configs** page (`/switch-config`): golden rules over every switch, fabric twins, last 7 days.
- **What changed**: kind "Switch config"; a row opens that day's diff.
- **Settings > Golden rules**: the rules (below).
- **Switch configs > Port monitor**: the port-monitor policy audit from the same copies ([port-monitor.md](port-monitor.md)).
- API: `GET /api/fabric/{switch}/config?day=YYYY-MM-DD`, `GET /api/config-compare`,
  `POST /api/fabric/{switch}/config/explain?day=` (model only). MCP tool `switch_config_diff`.

## Golden rules and fabric twins

A golden rule names a text: every switch in scope (one fabric, or both) must have the same lines under
the top-level config lines that start with it, sub-lines included. The reference is the most common set
(ties: the first switch by name), so no golden config has to be written by hand. Built-in, when Settings
has none: same features (`feature `), same port-monitor policy (`port-monitor`), same NTP servers
(`ntp server`), same logging servers (`logging server`). Config key `api.golden_rules`
(`name`, `match`, `fabric`).

Fabric twin: the fabric A switch and the fabric B switch at the same position by name (mds-a-01 with
mds-b-01). Compared after leaving out zoning, device-aliases, descriptions, the switch name and boot
lines, and replacing WWNs, IP addresses and VSAN ids with placeholders. What remains differs for a reason
(a port shut on one side, a different port-monitor threshold).

## Model (optional)

"Explain this change" shows only when a model is configured. The model gets SANset's facts (items,
sections, ports with their logins and hosts, zones with their hosts) and the masked diff, no tools, and
writes at most 5 bullets. Without a model the page shows the same facts; nothing else depends on it.

## Demo and sansim

Demo: a week of copies for every switch; mds-a-01 and mds-b-02 change daily (a port shut, zone members,
a port-monitor threshold, a feature off for a day); mds-b-03 strays from the port-monitor policy (golden
rule and twin show it). sansim: every switch answers `show running-config` with its zones (at most 500);
the config changes slightly each UTC day; switch 3 strays from the port-monitor policy.

## Assumptions to check on site

- The `network-operator` role (or the read-only role SANset uses) may run `show running-config` over
  NX-API. Cisco documents network-operator as able to run every show command; some sites restrict it with
  a custom role. If refused, the switch page says so and the collector logs "config backup: refused".
- `cli_show_ascii` returns the whole config as one string; above 1 MB NX-API answers XML (handled).
- NX-OS 8.4-9.4 print secrets in the forms masked above. A site-specific secret form (e.g. a custom
  `key-chain` layout) should be checked once in a stored copy: `zcat mds-config/<switch>/<day>.cfg.gz | grep -i -E 'key|pass|secret|community'`.
- Twin pairing by name order assumes the fabrics are named alike (mds-a-NN / mds-b-NN).
