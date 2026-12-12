# AI on duty: background AI, watches and the AI controls

The AI in SANset no longer waits to be asked. Three things work in the background, and one set of controls
governs every model call. Nothing here reads a source or writes anywhere but SANset's own stores.

## 1. Investigations ready before anyone opens the incident

Every minute, the API replica that computes incidents looks for new open incidents (at least 4 minutes old,
so a blip is skipped, and at most 6 hours old). Each one at the chosen severity gets the investigation agent
(docs/investigations.md) with `By: AI on duty`: SANset's context pack and hypothesis tree, then the model tests
hypotheses with the read-only tools, then the guard keeps only sentences whose numbers and names are in the
evidence. When the engineer opens the incident, the investigation is on the Investigations page and on Home
(**AI on duty** panel). At most `per_hour` an hour (default 3), worst first. An incident that already has an
investigation (by a person, the daily run or the AI) is not done again.

Without a model the investigation still runs SANset's rules (context pack and hypothesis tree), as before.

## 2. Watched lists (no model)

A team view of a list page (VMs, LUNs, OpenShift volumes, reclaim) can be **watched**: from the Team views menu
(watch / unwatch) or with **Watch** on an Ask answer that became a table ("orphan LUNs over 1 TB on array
000197900123"). The model, if any, only turned the sentence into filters once; from then on SANset counts the list
itself every 15 minutes (the same list API the page uses), and keeps on the view:

- the count now, and the count before the last change;
- when it last changed, the names that joined (up to 10) and how many left. Names are compared for lists of up
  to 500 rows; a longer list ("VMs over 5 ms" on a bad day) reports its count only, since its first rows shift
  with the sort.

Only the list's own filters can be watched (the VM page's "slow" tile reads another API, so it is refused).

Home shows the watched lists, changed ones first ("3 joined: vc01/web-17, ..."). Each count is also
`sanset_watch_rows{view="<name>"}` on the API's /metrics, so Grafana alerting can fire on it. Lists read the
topology snapshot and VictoriaMetrics: no call to any source.

## 3. Incident titles

Unchanged, but now counted as background work: they use the background model and budget, and stop when the
background AI is off.

## 4. The controls (Settings > AI gateway > AI on duty)

| Setting | config.yaml (`api.ai.`) | Default |
| --- | --- | --- |
| Background AI on/off | `background.off` | on |
| Investigate new incidents | `background.investigate`: `crit`, `warn`, `off` | `crit` |
| At most an hour | `background.per_hour` | 3 |
| Background model (same gateway) | `background.model` | the main model |
| Background tokens a day | `background.tokens_per_day` (-1 = no cap) | 400,000 |
| Background hours (site time) | `background.hours`, e.g. `07:00-19:00` or `22:00-06:00` | always |
| All AI tokens a day, per API pod | `tokens_per_day` (0 = no cap) | no cap |
| What the AI may look at | `denied_tools`: groups `configs`, `brain`, `live`, `metrics`, `people`, `logs`, or tool names | nothing denied |

How they hold: the gateway client is wrapped once (`internal/api/aiduty.go`, the governor), so every feature
obeys them, Ask, Ask tables, change plans, alert drafts, investigations, titles, notes and drafts alike. A denied
tool is never offered to the model, and if the model names it anyway it gets "the site does not let the AI read
it". When a cap is reached mid-answer, the next tool call tells the model to answer with what it has; after that,
features fall back to SANset's own answers until the next site day. The day's tokens show at the top of the section
and as `sanset_ai_tokens_today{tier="asked|background"}`.

Token counts are per API pod (in memory; each pod has its own day). Background work runs on one pod only (the
incident owner), so the background cap is exact. The all-features cap applies on each pod.

`GET /api/ai/duty` returns the state: models, today's tokens and caps, why background calls are paused, the tool
groups, the last 10 investigations SANset started, and the watched views.

## Calls to sources

None added. Auto investigations use the same read-only tools as Ask (SANset's own API, plus the brain's MCP
servers when `brain_call` is allowed; the per-server budget of 30 calls a minute still applies). Watches read
SANset's own lists.

## Browser demo

Two sample team views are watched ("Slow VMs, slowest first", "Unused LUNs"), so Home shows the AI on duty panel.
There is no model in the demo, so no investigation starts by itself.
