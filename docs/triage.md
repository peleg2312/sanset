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

The state is SANset's own (it never reaches a source) and lives in its own store, the **team store**:

- **Kubernetes**: 8 ConfigMaps `<release>-team-0` ... `<release>-team-7`, key `team.json` (gzipped JSON). The api
  makes them on first use, so they are not Helm resources: `helm upgrade` and `helm rollback` never write an old
  copy over them (labels `sanset.io/state=team`; `helm uninstall` leaves them). The api's Role may get and update
  those 8 names and create ConfigMaps.
- **One node, dev, the local demo**: files `team-0.json` ... `team-7.json` in `api.team_store.dir` (default
  `team/` next to the Settings overlay file). The browser demo keeps them in the tab's memory.

A mark lives in the shard its key hashes to; maintenance windows (and the record of the move below) live in shard
0. A change reads its one shard and writes it back at the version just read (the ConfigMap's resourceVersion),
so when two of the 3 api replicas save at once the later one reads again and retries: nothing is lost. The
replica that saved shows the change at once; the others read every shard every 30 s.

**Compaction** (on every save and hourly on each replica): windows that ended over `api.team_store.keep_days`
(30) ago go; snoozes over a week past are cleared; a mark on a setup-check finding that is no longer found is
dropped `keep_days` after it went (kept, and open again, if the finding comes back); marks on root causes and
source answer changes nobody touched for `api.team_store.idle_days` (90) go unless still snoozed; marks with
nothing left go; audit lines older than `keep_days` go (at most 1,000 per shard; pages show the newest 400).
A shard holds up to 900 KB: 20,000 marks take about 400 KB of the 7 MB in all.

**Usage**: Settings > System, "Team state": marks, windows, size, the fullest shard, the last compaction and the
move. `GET /api/triage/store`; the MCP tool `triage_state` carries the same summary.

**Move from the overlay (once, automatic)**: before 2026-12 the state lived in the Settings overlay (section
`triage`, ConfigMap `<release>-settings`, at most 3,000 marks). On first start the api takes that section (or
`api.triage` from config.yaml when the overlay has none) into the shards, shards 1-7 first and shard 0 last with
the record of the move; until then the overlay stays in charge and nothing is lost if the move stops half way (it
is repeated, and taking the same marks twice changes nothing; replicas may race). After checking every mark is
there it clears the overlay's `triage` section. From then on the overlay's and config.yaml's `triage` are not read
as state; if one shows up again (an old pod saving during the roll, or a restored overlay) it is merged in (newer
change wins) and cleared within 5 minutes.

Anyone signed in may acknowledge, assign, snooze and set windows (it changes no config and is audited). Without
sign-in the Settings editors rule applies (`api.settings.editors`).

A key names the finding's object as listed: when an object is renamed, its old mark stays (harmless) until pruned
by hand.

## Demo

A single-HBA host acknowledged and assigned, a one-target HBA assigned, a multi-initiator zone snoozed two weeks,
a partial datastore acknowledged, the rebuilding PowerFlex pool acknowledged with a Dell SR number, one MDS
switch in maintenance now (NX-OS upgrade) and one array planned tomorrow night.

## Assumptions

- 8 shards are enough (20,000 marks fill about 6%); the number is fixed because the chart's Role names each
  ConfigMap.
- The api may create ConfigMaps in its namespace (Kubernetes cannot limit create to names). If a site's policy
  forbids it, create the 8 ConfigMaps by hand once (empty, label `sanset.io/state=team`) and drop the create rule.
- 30 days of history (`keep_days`) and 90 days for idle root cause marks (`idle_days`) are guesses; change them in
  config.yaml.
