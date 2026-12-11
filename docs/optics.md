# SFP optics

`/optics` (API `GET /api/fabric/optics`, `?all=1` for healthy optics too, `?switch=` for one switch with its own counts; MCP tool `fabric_optics`) shows
the Cisco MDS optics whose light level is a problem, before the CRC errors and link resets they cause.

## Reading

Once an hour each switch answers `show interface transceiver details` in its own NX-API call (so a large or
refused answer cannot spoil the 5-minute counters). Per port with a monitored optic the collector stores, as
state series labelled `instance`, `fabric`, `port`:

| Series | What |
| --- | --- |
| `sanset_mds_sfp_rx_power_dbm` | light arriving from the far end |
| `sanset_mds_sfp_tx_power_dbm` | light the switch's own optic sends |
| `sanset_mds_sfp_temperature_celsius` | optic temperature |
| `sanset_mds_sfp_{rx,tx}_power_warn_low_dbm`, `..._alarm_low_dbm` | the optic's own low levels, as it reports them |
| `sanset_mds_sfp_temperature_warn_high_celsius` | the optic's own high temperature warning, when it reports one |

On a multi-lane optic the weakest lane counts. `mds.optics: false` on a source turns the read off. A release
that refuses the command (an error, not a failure) is asked again a day later. The JSON keys are matched
loosely (`opticField` in `internal/sources/mds/optics.go`); `sanset probe` lists the ports read and the keys
that matched, so check it on site.

## Rules

| State | When | Meaning |
| --- | --- | --- |
| bad | Rx or Tx at or below the optic's alarm level | the link is down or about to drop |
| weak | Rx or Tx at or below the optic's warning level | bits get lost; CRC errors follow |
| dropping | Rx 1.5 dB (`config.OpticDropDB`) or more below its own 7-day median | a fibre or optic is starting to fail |

An optic that reports no levels is never called weak or bad on a guess; it can still be "dropping". Each row
also shows the distance to the warning level, temperature and CRC errors in the last 24 hours, so a weak Rx
with CRC errors reads as the cause of those errors.

Grafana: the fabric dashboard has "Optic Rx power, weakest 15", and the rules SansetOpticRxWeak and
SansetOpticRxDropping (docs/grafana.md).

## Forecast

The rules above say what is wrong now. **Getting worse** on the Optics page (API
`GET /api/fabric/optics/forecast`, `?switch=` for one switch, `?site=`; MCP tool `optics_forecast`) says
what will be wrong soon, from the same stored readings: no switch call.

Per port SANset takes the last 30 days of Rx power, Tx power and temperature as 12-hour medians (a whole
day for temperature, so the room's day and night cancel out). It draws a Theil-Sen line through them: the
median of the slopes between every pair of points, so a single bad reading, a gap or a day the port was
down (-40 dBm, left out) does not bend it. An optic is flagged only when all of these hold:

- at least 14 days of history, and on average a point a day (gaps are fine);
- the Mann-Kendall test says the fall is not noise (z of 3 or more);
- the line falls at least 0.5 dB over the history (temperature: rises 3 °C);
- it reaches the optic's own warning or alarm level within 60 days.

Each row shows where the line is now, the change a day, the days left to the warning and to the alarm
level ("passed" when it is already under it), a one-point-a-day sparkline and what is attached. An optic
that reports no levels is not forecast (nothing to aim at); a failing (bad) optic needs replacing now, not a date.
A sudden step (a fibre knocked last Tuesday) is not a trend: that is "dropping" above.

**Errors growing** lists ports whose CRC errors, link resets (credit loss recoveries) or timeout discards
this week are at least twice last week's and 100 or more, with the host or array port behind them. It
reads the stored 5-minute counters as errors per day over 14 days, one query per counter.

Cost: one range query per reading (three) and per counter (three) across all ports; at 6.3k ports about
60 points per port per reading. The answer is cached for an hour (the readings are hourly).

Settings (`api.optics_forecast`, docs/config.md): `days` (30), `min_days` (14), `min_drop_db` (0.5),
`horizon_days` (60), `error_growth` (2), `min_errors` (100).

Assumptions: a slow fall of the light is wear or dirt and goes on at the same rate; optics that print no
high temperature warning get no temperature forecast (SANset does not guess 70 °C for them).

## Demo

The demo's background optics faults sit on the members of one UCS domain's FI port-channels that no
diagnosis case uses (NPV: a host has no switch port of its own; internal/demo/permanent.go): one member is
weak (-12.4 dBm, 1,284 CRC errors an hour), one fibre has lost 4.6 dB over the week and has its first CRC
errors, one is falling with no errors yet. The `fab-crc` case's switch port (facing a NetApp LIF of its
own) and the `fi-port-errors#mds` case's FI port-channel member are under their warning level.

Forecast: two members' Rx light falls slowly (warning in about 32 and 14 days, the second reaches its
alarm level in about 48), one port's Tx wears out, one optic warms 0.25 °C a day toward its 70 °C warning,
and one member's CRC errors grow week over week (`Estate.WearingPorts`). In sansim about one port in
300 wears and one in 400 has growing CRC errors (docs/simulation.md).

Down ports: a shut port turns its laser off, so its Tx (and often its Rx) reads
at the -40 dBm floor with nothing broken. A down port that never had a login is
a spare with an optic in it and is not judged ("Port down and unused"); a down
port that had a login keeps the Rx checks (a dead fibre takes the link down) but
not the Tx ones. Readings: "-inf" means no light (-40 dBm); values in mW or µW
are turned into dBm; a printed current of "N/A" leaves Rx unknown instead of
reading the high-alarm column as the current power.
