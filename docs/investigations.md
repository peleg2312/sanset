# Investigations

One run of the investigation agent answers one complaint ("payroll slow since Tuesday, worst at 02:00"),
one incident, or one object over a past window. The page shows the leading cause, its confidence, the
hypotheses tested (array, fabric, host, workload, change) with the evidence behind each, what SANset
cannot see, and next steps. Nothing is changed anywhere: next steps are advice.
Code: `internal/investigate` (types, window parser, guardrail check, store),
`internal/api/investigate*.go` (context pack, rules tree, model loop, API, MCP tool).

## Three steps

1. **Context pack** (SANset code, no model). Objects: the incident's element and a sample VM of its blast
   radius; the object asked about; or names in the text (each word that is not a common word is searched,
   at most 8 searches; a name typed in full wins, else up to 2 VMs that start with it). Window: given
   (`From`/`To`), the incident's span (30 min before its start to 15 min after its end), or read from the
   text (below). Then per object, as evidence P1, P2...:
   - VM: its path; the diagnosis (only when the window ends within 20 minutes: the diagnosis reads the last
     15 minutes); its latency and its storage groups' latency over the window against the same hours a
     week before (`query_range`, 2 calls each); who is hurting it (`/api/contention` with `end=` for a past
     window); what changed on its path in the window.
   - Host, LUN (plus ONTAP events for NetApp LUNs), storage group (latency, contention, changes), switch (changes).
   - Always: incidents overlapping the window that share a specific path part (host, port, group,
     director, cluster, pool); odd ones out among peers (now only); with no object, every change in the window.
   - Always last: likely causes from the graph walk (`rank_causes`, docs/graph-rca.md) over the incident's VMs, else
     the window's slow VMs: the verdict and the first three causes. Evidence only; the rules tree does not read it.
   SANset's **rules tree** then marks each area: a diagnosis hop that is the cause = supported, a hop off
   normal = unknown, a hop within limits = ruled out; contention self = workload supported, contention =
   array supported and workload ruled out; changes on the path = unknown (rules cannot prove a change
   caused it), none = ruled out; past window: a group's latency 2x its week-before level and over the slow
   threshold = array supported. Leading cause: the diagnosis verdict, else who is hurting it, else the
   incident. Confidence is at most medium.
2. **Model** (only with `api.ai`). The model gets the pack and the rules tree, forms hypotheses as a tree,
   and tests each with SANset's read-only tools and the brain's (`s.aiTools()`): at most 12 calls, 8 KB of
   each answer, 96 KB in all, 5 minutes. Each answer is prefixed with its id (`[T3]`). It hands in the
   report with `finish_investigation` (leading cause, confidence, hypotheses with status and evidence ids,
   unknowns, next steps).
3. **Guardrail** (code, `investigate.Check(report, evidence) []Unsupported`). Every sentence whose numbers
   or object names appear in no evidence (pack, tool answers, the complaint) is removed and listed under
   "Removed by the guardrail". A number counts when an evidence number rounds to it (11.93 supports 11.9
   and 12); small unit-less counts (1 to 10) are not checked. A cited id that does not exist is flagged; a
   supported or ruled-out hypothesis with no valid evidence becomes unknown. A leading cause that fails
   is replaced by SANset's own at low confidence. The rules tree stays on the page under the model's.
   `internal/aiguard` may replace `Check` later (same signature).

Without a model (and in the browser demo) steps 1 and 3's inputs still make a full evidence page with the
rules tree; there is no narrative.

## Time window from text

Site time zone (`TZ`). Read in this order: "between 01:00 and 03:00" / "from 23:00 to 01:00", a date
"2026-12-05 02:15", "last 6 hours" / "past 2 days" / "last hour", "since Tuesday", "on Monday", "since
14:00", "since yesterday", "last night" (20:00 to 08:00), "yesterday", "this morning" (06:00 to 12:00),
"this afternoon", "today", "this week". The worst moment: "at 02:00", "around 2am", or a bare 02:00
(alone it makes a 2-hour window around it). Nothing: the last 3 hours, marked as guessed. Never more than
30 days back, never past now, at least 30 minutes.

## Runs and limits

- From the Investigations page (paste a ticket), an incident's page, a VM or LUN page (**Investigate**),
  Ask SANset ("investigate ..."; an `INC-...` id in it is used), and the MCP tool `investigate`.
- One investigation at a time per api replica, a queue of 10; the model part also takes one of the
  assistant's 4 slots and waits for it (at most 5 minutes).
- Daily: `api.investigations.daily_at: "07:00"` investigates the top open incidents (critical first, then
  most VMs; `daily_top`, default 3) on the replica that computes incidents; incidents investigated in the
  last 12 hours are skipped. Off by default.
- The pack reads what the UI reads (snapshot, caches) plus about 10 metric queries; no source is called.

## Storage

The incidents ConfigMap `<release>-incidents`, key `investigations` (the api's Role already may update it),
or `api.investigations.file` (default `<snapshot_dir>/investigations.state`), memory in the demo. Gzipped
JSON, newest 30, each evidence answer cut to 1.5 KB, the document kept under 360 KB (oldest dropped
first). Versioned writes like incidents. The running replica serves live progress; others show the saved
state (written at start, after the pack and at the end).

```yaml
api:
  investigations:
    disabled: false
    daily_at: ""        # "07:00": investigate the top open incidents each morning
    daily_top: 3
```

## API, MCP

- `POST /api/investigations` `{Incident}` or `{Text}` or `{Kind, Name, VC, From, To}` -> 202 `{ID}`.
- `GET /api/investigations` (list; `?incident=`), `GET /api/investigations/{id}` (poll while running).
- `GET /api/contention?...&end=<RFC 3339>`: contention for a past window (also `who_is_hurting` `end`).
- MCP `investigate` (read-only): starts one (or reads `id`), waits up to the call's 45 s, returns Markdown.
  The model inside an investigation never gets `investigate` itself.

## Assumptions to check on site

- The site's `TZ` is the time zone tickets are written in. Times in the report and evidence name it (`Thu 10 Dec 14:05 IST`).
- The daily run belongs to the replica holding the incident lease; the others retry each minute of the hour (a failover at that hour still gets it).
- Ticket words that are app names ("payroll") match VM name prefixes; otherwise name a VM or host.
- A 1 MiB ConfigMap holds incidents (~100 KB) and investigations (under 360 KB) together.
