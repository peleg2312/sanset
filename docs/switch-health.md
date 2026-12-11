# Switch health

`/switch-health` (API `GET /api/fabric/switch-health`, `?switch=<name>` for one; MCP tool `fabric_switch_health`)
runs the first checks Cisco TAC runs on an MDS, for every switch, as pass / warn / fail with one plain line each.
(`/api/fabric/health` was already taken by the fabric issues list.)

## Reading

Every `mds.health_every` (default `6h`, at least `1h`; `mds.health: false` turns it off) each switch answers ONE
NX-API call with ten plain `show` commands, all through `config.SafeShow`. Never `tac-pac` or `show tech`.

Switch-printed times (credit-loss events, core dates, last reset) are the switch's local time. The ten-command limit is full, so `show clock` is asked alone, at most every 6 h; its wall time minus the real time gives the zone offset (not the abbreviation: IST is Israel, India and Ireland). If the process zone (`TZ`, Helm `global.timeZone`) has that offset it is used (DST-correct for past dates), else a fixed offset. If `show clock` fails, times are read in `TZ` and a WARN line says so.

| Command | Feeds |
| --- | --- |
| `show system resources` | CPU busy (100 - idle), memory used, memory status |
| `show system internal flash` | bootflash free % and MB (the `/bootflash` row) |
| `show cores` | core files, and how many are from the last 7 days |
| `show cfs lock` | CFS locks held (application, user) |
| `show zone status` | VSANs with a zone change session open |
| `show fcns database local` + `show flogi database` | name-server entries vs FLOGI/FDISC logins, per VSAN |
| `show module` | software per module (mismatch), module status |
| `show process creditmon credit-loss-events` | credit-loss recoveries in the last 7 days, per port |
| `show version` | uptime, last reset reason and time (`show system uptime` not needed) |

A command the release refuses leaves only its own checks "unknown" (shown as "–"). If a release breaks the whole
joined call instead (fewer outputs than commands), the commands are asked one by one that once and the refused ones
are left out for a week. A failed read is retried after 30 minutes.

State series (re-emitted every 5 minutes like all state), labelled `instance`, `fabric`:

Between reads the collector writes the last read again every cycle, stamped
with the cycle's time (`read_at` keeps the read time), for up to twice
`mds.health_every`: generic re-emit keeps a state series only 15 minutes, and
the page looks back one hour. The hardware series (temperatures, fans, power)
are written the same way.


| Series | What |
| --- | --- |
| `sanset_mds_health_value{key}` | `cpu_used_pct`, `mem_used_pct`, `mem_status` (0 ok, 1 low, 2 critical), `bootflash_free_pct`, `bootflash_free_mb`, `cores`, `cores_7d`, `cfs_locks`, `zone_locks`, `fcns_local`, `flogi`, `fcns_mismatch`, `module_versions`, `modules_bad`, `credit_loss_7d`, `uptime_seconds`, `read_at` |
| `sanset_mds_health_check{check}` | 0 pass, 1 warn, 2 fail, -1 unknown |
| `sanset_mds_health_detail{check,detail}` | one line (core files, lock holder, versions, reset reason); value = read time, so the newest wins |

## Rules (`mds.Judge`, used by both collector and API)

| Check | Warn | Fail |
| --- | --- | --- |
| CPU | 70% busy | 90% |
| Memory | 80% used or status low | 90% or status critical |
| Bootflash | under 25% free | under 10% |
| Core files | any old core file | one from the last 7 days |
| CFS and zone locks | a CFS lock held | a zone change session open |
| FCNS vs FLOGI | counts differ (any VSAN) | - |
| Modules | - | modules on different software, or a failed module |
| Credit loss | 1-9 in 7 days, or any credit loss on the port counters in 24 h (the /congestion number) | 10 or more |
| Uptime | reloaded in the last 7 days | - |

A lock seen at a read 6 hours apart is almost always stale: commit or `clear` it on the switch (SANset never does).

Grafana: alert rule SansetSwitchHealthFail (any check at fail).

## Check on site

Key names are guesses (see the table in docs/mds.md). `sanset probe -source <switch>` prints, per command, whether
it was refused and which keys were read, then every check's state and reason.

## Demo and sansim

Demo: mds-a-01 has a recent fcdomain core file, mds-b-01 a zone session open in VSAN 20, plus low bootflash,
a recent reload and credit loss on three more switches. sansim: switch 0 has a core file, switch 1 a stale zone lock.
