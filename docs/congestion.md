# Fabric congestion

`/congestion` (API `GET /api/fabric/congestion`, `?switch=` for one switch with its own counts, MCP tool `fabric_congestion`) sorts Cisco MDS ports in
congestion over the last 15 minutes into culprits, links spreading it and victims, the way Cisco's MDS
congestion guide reads the counters
([RxWait white paper](https://www.cisco.com/c/en/us/td/docs/dcn/whitepapers/identifying-san-congestion-victims-with-cisco-mds-rxwait-counter.html)).

## Counters

From `show interface counters detailed`, every 5 minutes (docs/mds.md):

- **TxWait** (`sanset_mds_port_txwait_total`, 2.5 µs ticks): the port had frames to send and no transmit
  credits.
- **RxWait** (`sanset_mds_port_rxwait_total`, 2.5 µs ticks, NX-OS 9.3(2) and later, 64G ports only per Cisco; absent on 8.x and 9.2): the switch held receive
  credits back from the device. New in this release; switches that do not report it simply have no victims
  by RxWait, and the page says so.
- Utilization, credit loss recoveries and timeout discards, as before.

Counters are read as plausible 15-minute steps. A step larger than the port can count (TxWait over the
window, more than one credit loss a second, more discards than its buffers hold) is a reset or a counter's
first sample, not traffic: it counts as 0. 24-hour totals add the steps. Percentages stop at 100%.

## Rules

Waiting counts from the TxWait warning level in Settings (1% of the time).

| Port | Reading | Role |
| --- | --- | --- |
| Host or array port, TxWait (or a credit loss), link under 70% | Slow drain: the device is slow to return credits | culprit |
| Host or array port, TxWait on a link over 70%, or any link over 90% | Over-utilization: the device asks for more than its link carries | culprit |
| Link between switches (E/TE, port channel), TxWait | The switch at the other end is not taking frames | spreading |
| Link between switches, RxWait | This switch holds credits back on the link: a slow device on this switch | spreading |
| Host or array port, RxWait | Held back by congestion it did not cause | victim |

Array ports are PowerMax front-end ports (from Unisphere, or the EMC OUI) and NetApp LIFs (OUI 00:a0:98). A
port with several logins is a UCS fabric interconnect uplink. Each row also shows the worst 15 minutes of
TxWait in the last 24 hours.

## Behind an FI (NPV): the likely slow drainer

With the FIs in NPV mode every server vHBA logs in on the FI's F port-channel, so slow drain there names
no host. For a slow-drain culprit that is an FI uplink, the Congestion page, Congestion > Protection, the
port's "Who drives the load" panel and the FI page rank the vHBAs behind it (logins on the port-channel,
plus vHBAs UCS pins to it) by the SAN Analytics numbers already stored per path (`sanset_mds_path_*`, last
30 minutes, summed per initiator FCID on that switch): exchange completion time against the median of the
vHBAs behind the port, outstanding I/Os for the MB/s moved, and aborts/failures. The likely slow drainer is
the one well above the others (ECT at least 2x the median and 2 ms more, or 3x the outstanding I/Os per MB/s,
or an abort a minute) and clearly ahead of the next; the heaviest talker with normal ECT is not it. Without
analytics on the switch: "SAN Analytics not enabled on this switch"; analytics on but no rows for those
vHBAs: "analytics not enabled on this port?". No new call to any switch (`internal/api/fidrain.go`).

## Not covered yet (needs `sanset probe` on site first)

- OBFL history (`show logging onboard txwait`): congestion before SANset started polling.
- FPIN / DIRL (NX-OS 8.5+ with FPM): which hosts the switch already notified or rate-limited.
  What is configured to protect each port (DIRL, FPIN, portguard) and the repeat offenders it leaves uncovered: Congestion > Protection (docs/slow-drain-protection.md).
  The arrays' side is read already: Unisphere 10.5 lists the FPIN notices each PowerMax received, and
  the slow-drain diagnosis and host page use them as evidence (docs/powermax-105.md).
- Port-monitor trips (`show port-monitor`): the switch's own alarms.

Their output format differs by release and none is in the recorded fixtures, so they wait for real output.
