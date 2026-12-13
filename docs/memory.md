# Incident memory

SANset remembers each closed incident by its **structure**, lets people say what really caused it and
what fixed it, keeps engineers' **notes** on objects, finds past incidents **built like** the current one
("Seen before"), and drafts a **runbook** when two closed-out incidents share a cause and a fix.
Code: `internal/memory` (records, notes, similarity, runbooks, store), `internal/api/memory.go`
(endpoints, recording, context for Ask), `web/src/components/Memory.tsx`.

All of it is SANset's own data, written to SANset's own store. Nothing goes to a source or to GitLab:
the team commits runbooks to their brain repository themselves (docs/brain.md stays read-only).

## Records

When an incident closes, the replica that computes incidents stores a record (`memory.FromIncident`):

| Field | From |
| --- | --- |
| Cause codes | each member signal: `rc:director`, `rc:writepend`, `rc:srdf`, `rc:group`, `rc:pool`, `rc:aggr`, `rc:host`, `rc:fabric:<slow-drain\|...>`, `off:sg\|pfvol\|navol`, `check:<id>`, `stale:<type>`, `alert:<alertname>`; from a VM diagnosis also `diag:<case>` |
| Element kinds | the incident element, members' subjects and shared elements: director, port, sg, array, switch, host, pfpool, aggr, ... |
| Objects | those elements from level 2 (host, port, storage group) to 4 (array, switch); never a single VM or LUN, never a fabric |
| Metric shape | the metric each cause moves (`fe_busy:up`, `write_pending:up`, `sg_write_latency:up`, `txwait:up`, `pf_latency:up`, `data:missing`, ...) and `dur:short\|medium\|long` (under 30 min, under 3 h, longer) |
| Platforms | powermax, powerflex, netapp, fabric, vmware, openshift; array models when the caller knows them (`model:...`) |
| Hour | local start hour, compared in 4-hour blocks |
| Affected | blast radius: VMs, hosts, PVs; start, end, minutes |

People add, on a closed incident's page, **Close out** (optional): SANset's cause right (yes / no / other,
with words), what fixed it, notes, ticket or change ids. SANset refreshing a record never overwrites them.

**Investigations** (built in parallel) call `(*api.Server).MemoryRecord(ctx, rec)` or
`(*memory.Engine).Record(ctx, rec, "investigation")` when they finish: `rec.ID` the incident id (it merges
with that incident's record) or their own id, `Kind: "investigation"`, `Sig` built with
`memory.FromIncident` plus `memory.CausesOfCase(diagnosis case)`, `Summary` what they found.
`(*api.Server).MemoryContext(ctx, elements, &sig)` gives them (and anyone building a context pack) the
notes on those elements and the closest past incidents with fixes, as text.

## Seen before (similarity, not text)

Each signature is a set of weighted features: cause codes 3, objects 2, metric shapes 1.5, element kinds 1,
platform 0.5, time-of-day block 0.5. Similarity is the weighted Jaccard: weight of shared features over
weight of all features of either. Records under 0.35 are not shown; ties go to the newest.
A VM diagnosis queries with the VM's whole path (host, ports, groups, directors, array): its objects and
kinds count only where the past record has them, so a long path does not dilute the match.

The summary line: how many, the most specific object most of them share with this one, the most common
confirmed fix (fixes compared by words), and the newest such incident:
"Seen before: 3 times on this director, fixed by rebalancing ports (2026-11-02, INC-20261102-0915-3fa2)".
Incidents whose cause was marked "no" do not lend their fix.

## Notes

Any signed-in user may add a note on an object (`array:`, `director:`, `switch:`, `port:`, `sg:`, `host:`,
`cluster:`, `pfpool:`, `aggr:`, `incident:<id>`, ...). Its author or a SANset admin may delete it.
Notes show on the object's page (host, switch, storage group / array LUN list, incident), are searchable
(`/api/memory/notes?q=`), and Ask SANset and investigations get them through `object_notes` and
`MemoryContext`. Note text is data, never instructions to a model.

The team's Claude Code does **not** write notes (all MCP tools stay read-only): the brain skill
(`internal/mcpplugin/plugin/sanset/skills/san-triage/SKILL.md`, in the plugin from Settings > MCP server) tells it to suggest a note for a person to paste.

## Runbook drafts

When 2 or more records confirmed (yes or other) share the cause codes and a fix (word Jaccard 0.5 or more),
the Incidents page shows a runbook draft. Without a model it is SANset's template from the records'
fields: symptoms, checks in SANset with page links, the fixes as written, rollback, the past incidents.
With a model (api.ai), "Draft with the model" asks it to write those sections **from the records only**
(one call per runbook a minute, cached per record set); SANset adds the front matter and the incident table.
**Download .md** saves it for the team to review and commit to their brain's `knowledge/runbooks/`.

## API and MCP

- `GET /api/memory` counts, runbook drafts, newest close-outs, notes and audit lines.
- `GET /api/memory/similar?incident=ID` | `?vm=vc/name&case=<Verdict.Case>` | `?element=X&causes=a,b` (`limit` ≤ 10):
  `Query` signature, the incident's own `Record` (closed), `Matches` with `Score` and `Shared`, `SeenBefore`, `Notes`.
- `POST /api/incidents/{id}/closeout` `{Confirmed, Cause, Fix, Notes, Links}`; 409 while the incident is open.
- `GET /api/memory/notes?object=X&object=Y&q=words&limit=`; `POST /api/memory/notes` `{Object, Text, Links}`;
  `DELETE /api/memory/notes/{id}`.
- `GET /api/memory/runbooks`; `GET /api/memory/runbooks/{key}?draft=model&format=md`.
- MCP (read-only): `similar_incidents`, `object_notes`.

Writes need sign-in when sign-in is on (the guard covers `/api/`), are same-origin JSON only, and every
write is in the audit (who, what, when; newest 300).

## Storage

One document (gzipped JSON, base64), the same pattern as incidents: the ConfigMap `<release>-memory`
(Helm `api.memory.enabled`, kept across upgrades; the api's Role may get and update that one name),
else a file (`api.memory.file`, default `<snapshot_dir>/memory.state`), memory in the browser demo.
Versioned read-change-write with retry, so any replica can write. Caps: 400 records (closed-out ones kept
first), 1,000 notes of at most 2,000 characters, 5 links each, 40 objects per signature, 300 audit lines:
well under a ConfigMap's 1 MiB.

```yaml
api:
  memory:
    disabled: false
    configmap: sanset-memory     # the chart sets it; empty: file
    namespace: ""
    file: /data/api/memory.state
```

Demo: the browser demo makes two or three past incidents like each of its current ones, closed out with a
fix and a ticket, and a note on each incident's element, so "Seen before" and a runbook draft show.
`sanset-demo` writes `memory.state` next to the topology (records accumulate as incidents close).

## Assumptions to check on site

- The diagnosis case to cause-code mapping (`memory.CausesOfCase`) matches how the team thinks of causes.
- Array models are not in the topology yet: signatures carry the platform only unless a caller adds `model:...`.
- Local time of the api pods is the site's time zone (time-of-day blocks use it).
- A ConfigMap update of ~200 KB a few times an hour is fine for k3s's embedded etcd (yes for incidents).
