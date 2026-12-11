# ONTAP events (EMS through Harvest)

ONTAP logs storage events in its EMS log: a LUN or volume going offline, a full volume, a failed disk, an FC
port or LIF down, ransomware protection (ARP) alerts, SnapMirror out of sync. Harvest's EMS collector reads that
log and exports one `ems_events` series per event. SANset reads those series from the same database it reads
Harvest's other metrics from. It never talks to ONTAP itself.

## Where it shows

- **What changed** (`/history`, kind "ONTAP events"): each event at its own time, `raised` and, for bookend events
  (`LUN.offline` cleared by `LUN.online`), `cleared`. Events that touch a LUN carry its device, so they also show
  on the VM, host and LUN pages' "What changed" and as markers on the VM latency chart. They reach the history at
  the next topology build (builds happen whenever any inventory changes; at most an hour late).
- **NetApp LUN page**: "ONTAP events" on this LUN, its volume, its aggregate and its node, last 7 days, live.
- **Why is it slow** (ONTAP side): step "ONTAP events (EMS)". An event of severity error or worse on the LUN, its
  volume, aggregate or node that is still active, or cleared within the hour, is the verdict when the LUN is slow:
  `na-ems-space` (volume full), `na-ems-port` (FC port or LIF down), `na-ems-lun` (LUN state changed),
  `na-ems-aggregate`, `na-ems-disk`. Older or milder events are listed, not blamed.
- **Morning brief**: "ONTAP events" raised overnight or still active; an active severe one goes to the to-do list.
- **Ask SANset / MCP**: tool `ontap_events` (filters: `naa`, cluster, SVM, volume, node, category, severity,
  active, since up to 7d). `recent_changes` takes kind `ems`.

- **HA takeovers that are not upgrades** (category `ha`, not EMS): a node taken over with its version unchanged
  (a failure or a halt), from the node state SANset already stores; see docs/definition-changes.md, "A takeover
  is not an upgrade".

API: `GET /api/ontap/events?since=24h|7d&naa=&cluster=&svm=&volume=&node=&category=&severity=&active=1&q=`.

## What SANset reads

One query per window, cached a minute and shared by every page:
`max_over_time(ems_events{message=~"<storage prefixes>"}[step])` over the last 24 hours (5-minute steps) or
7 days (15-minute steps). The collector runs the same read every 15 minutes (24 hours back; the first run 7 days)
and saves the events to `ontap-ems.json` in the inventory dir for the change history. Saving never forces a
topology build. At most 2,000 events are kept, 7 days.

Only storage events are kept (category by name prefix): `LUN.*` (lun), `wafl.vol.full`, `wafl.vol.autoSize*`,
`monitor.volume.*full` (space), `wafl.vol.*`, `monitor.volume*` (volume), `wafl.aggr.*`, `aggr.*`, `raid.*`
(aggregate), `disk.*`, `raid.disk*`, `shelf.*` (disk), `fcp.*`, `scsitarget.fct*`, `vifmgr.*`, `lif.*` (port),
`arw.*`, `callhome.arw*` (ransomware), `snapmirror*`, `sms.*` (replication), `nvmf.*` (nvme). Everything else
(antivirus, batteries, fans) is dropped.

A series at 1 is raised; turning 0 means its bookend cleared it. An event already at 1 when the window starts is
marked "raised before" and keeps the time first seen.

## Turn on Harvest's EMS collector

Bundled pollers (the chart): set `harvest.ems: true`. External Harvest: add `Ems` to each poller's collectors:

```yaml
Tools:
  autosupport_disabled: true     # stays off
Pollers:
  ntap-01:
    datacenter: site
    addr: ntap-01.corp.local
    collectors:
      - Rest
      - RestPerf
      - Ems                      # Harvest's default ems.yaml, default schedule
    exporters: [prom]
```

- Keep Harvest's default EMS template and interval. **Every EMS poll reads ONTAP's event log: a short interval
  loads the cluster** (Harvest's own warning). SANset needs nothing faster: events are minutes apart at worst.
- The Harvest user needs read-only access to the EMS API (`/api/support/ems/events`), as in Harvest's read-only
  REST role.
- No SANset config change: `ems_events` is read where Harvest's other metrics are (Settings > Metrics).

## Assumptions to check on site

- Label names on `ems_events`: the event name in `message` (also tried: `ems_name`, `name`); SVM in `svm`
  (`vserver`); volume in `volume` (`volume_name`); LUN in `lun_path` (`lun`, `path`, `object_path`); aggregate in
  `aggr` (`aggr_name`); port in `port` (`lif`, `adapter`); `node`, `severity`, `cluster`. Check one series per
  event kind in Harvest's database: `count by (message) (last_over_time(ems_events[7d]))`.
- Resolved bookend events read 0 (not vanish). If they vanish instead, an event ends when its series stops
  (no "cleared" time).
- The ONTAP version supports Harvest's EMS collector (REST).
- Severity words: emergency, alert, error, notice, informational.
