# Findings lifecycle: acknowledge, assign, snooze, maintenance

Setup-check findings (docs/checks.md), Home root causes and source answer changes (docs/drift.md) can be:

- **acknowledged**: someone is on it (who, when, an optional note). It still counts; it shows "ack dana".
- **assigned** to a person or team (free text).
- **snoozed** until a date: it does not count on Home, Health, the brief or the report until then.
- in a **maintenance window**: an object (array, switch, host or any name; `*` matches any run of characters,
  case ignored) and a time range. While the window is on, every finding and root cause on that object is shown as
  "in maintenance" and does not count. A finding matches on its object, each `/` part of it and its refs
  (`switch:`, `host:`, `lun:` ...); a root cause on its array, group, host, busy directors and member ports.

Ignore (with a reason, docs/checks.md) is still the way to accept a finding for good.

## Where

- **Setup checks**: State column with chips and Ack… / Assign… / Snooze… per finding; tabs Open (with
  "Unacknowledged only"), Snoozed or in maintenance, Ignored; the **Maintenance windows** panel (add, remove, the
  last changes).
- **Home**: open problems show their chips and a Triage button; "Unacknowledged only" toggle; snoozed and
  in-maintenance problems are counted apart ("N more in maintenance or snoozed, not counted").
- **Health**: snoozed and in-maintenance findings do not deduct; acknowledged ones show who.
- **Brief and report**: leave muted items out and say how many; root causes say "(acknowledged by …, assigned
  to …)".
- API: `GET /api/triage` (marks, windows with state active/planned/ended, audit newest first), `POST /api/triage`
  with `{action, key, note, assignee, until, id, object, from, to, reason}`; actions `ack`, `unack`, `assign`,
  `snooze`, `unsnooze`, `note`, `window`, `unwindow`. Findings carry `Key` and `Triage`; `GET /api/checks/{id}`
  takes `?muted=1` and `?unacked=1`; checks count `Muted` and `Acked`; `/api/estate` causes carry `Triage`.
- MCP: `triage_state` (read only). Nothing changes triage through MCP.

Keys: `check:<check id>|<object>`, `cause:<root cause key>` (for example `cause:pool:pflex-dc1/pool-a`).

## Storage and who may change it

The state is SANset's own and lives in the Settings overlay (section `triage`: ConfigMap `sanset-settings`, or the
file in dev), next to check ignores, so every api replica sees the same state within a minute (the replica that
saved it at once). It can also be seeded in config.yaml under `api.triage`. Every change appends a line to the
audit trail (who, when, what; the newest 400 are kept). Windows that ended over 30 days ago and snoozes over a week
past are dropped on the next save. Limits: 3,000 marks, 200 windows (the overlay must stay under 900 KB).

Anyone signed in may acknowledge, assign, snooze and set windows (it changes no config and is audited). Without
sign-in the Settings editors rule applies (`api.settings.editors`).

A key names the finding's object as listed: when an object is renamed, its old mark stays (harmless) until pruned
by hand.

## Demo

A single-HBA host acknowledged and assigned, a one-target HBA assigned, a multi-initiator zone snoozed two weeks,
a partial datastore acknowledged, the rebuilding PowerFlex pool acknowledged with a Dell SR number, one MDS
switch in maintenance now (NX-OS upgrade) and one array planned tomorrow night.
