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

## Demo

Port 211 of the demo fabric is weak (-12.4 dBm, 1,284 CRC errors an hour), port 260's fibre has lost 4.6 dB
over the week and has its first CRC errors, port 410 is falling with no errors yet, and the `app-fab-crc` case
VM's host port is under its warning level.

Down ports: a shut port turns its laser off, so its Tx (and often its Rx) reads
at the -40 dBm floor with nothing broken. A down port that never had a login is
a spare with an optic in it and is not judged ("Port down and unused"); a down
port that had a login keeps the Rx checks (a dead fibre takes the link down) but
not the Tx ones. Readings: "-inf" means no light (-40 dBm); values in mW or µW
are turned into dBm; a printed current of "N/A" leaves Rx unknown instead of
reading the high-alarm column as the current power.
