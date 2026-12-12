# AI guardrails, audit and evaluation

The model may parse, search, plan and write; numbers and verdicts come from SANset. Three things keep it honest
on site: a guard on every text the model writes, an audit of every model call, and a test suite to run whenever
the gateway's model changes.

## 1. The guard (`internal/aiguard`)

`aiguard.CheckWith(answer, evidence, opts)` reads the model's text and checks every

- number with its unit: ms, µs, s, %, x (ratio), KB to PB and KiB to PiB, MB/s, IOPS, minutes, hours, days, plain counts;
- date and time: `2026-12-08`, `Dec 8`, `8 Dec`, `14:05` (a minute either way);
- object name: NAA ids, WWPNs, and any word with digits or `_` (VMs, hosts, groups, arrays, switches, ports)

against the evidence: the question, the conversation, and every tool result the model got. Allowed: rounding to
what is written (12.34 ms reads as 12.3 or 12 ms), unit changes (1536 GiB as 1.5 TiB, 0.87 as 87 %, ms as s),
array lengths as counts, and a ratio or percentage of two evidence numbers (20 ms against 5 ms is "4x"; used over
total is "75 % used"). "3 hours ago" is not checked (relative to now). A name not in the evidence is "not found in
the data"; with a topology matcher (the API passes search) one SANset does not know at all is "not a known object".

The API adds SANset's own definitions to the evidence (4-week normal, 15-minute average, the slow and busy limits
set on Settings), which a model may quote without a tool result.

`aiguard.Check(report, evidence) []Unsupported` is the plain form with the same signature as the investigation
agent's local check, so it can be swapped in as is. `Unsupported{Kind, Text, Sentence, Why}`.

Where it runs:

| Model text | What happens to an unsupported value |
| --- | --- |
| Ask SANset answers (`/api/ai/ask`) | marked in the answer (dotted, "not found in the data"), one warning line under it |
| Ask chart titles (`ask_tables`) | the title falls back to "Query result" |
| Alert draft summary (`/api/alerts/draft`, `draft_alert`) | marked under the draft |
| Incident titles | the title is dropped; SANset's own title stays |
| Change plan steps | nothing to guard: SANset resolves every name and gives every verdict |

The daily report and the morning brief are SANset's own text (no model). Every unsupported value counts in
`sanset_ai_unsupported_total{feature}`.

## 2. Audit: Settings > AI activity

Every model call is one run: feature, user (or `mcp:<client>`, `sanset` for background jobs), model, input,
output, model calls, tokens in and out (cache reads included), tool calls, duration, error or fallback, and the
guard's result. The tab lists the last 300 runs of the API replica it reaches (in memory, admins only), with totals
per feature; a run opens to show the text with the unsupported values marked and **Ask again on today's data**
(Ask and alert drafts). Each run is also one `ai run` log line. Metrics:

- `sanset_ai_runs_total{feature,outcome}`: outcome `ok`, `unsupported`, `error`
- `sanset_ai_tokens_total{feature,direction}`: direction `in`, `out`
- `sanset_ai_unsupported_total{feature}`
- `sanset_ai_tool_calls_total{via,tool,error}` (existing)

## 3. Switches

Settings > AI gateway: **AI on / off** (off: SANset's own answers everywhere, as with no gateway) and one tick per
feature: `ask`, `ask_tables`, `change_plan`, `alert_drafts`, `incident_titles`. In config.yaml: `api.ai.off` and
`api.ai.disabled_features`. A switch applies at once and keeps the gateway client. Daily token caps, background AI (auto investigations, watched lists), a background model and the
tools the model may not call are in docs/ai-duty.md.

## 4. Evaluation: `sanset ai-eval`

Runs a suite of questions with known answers through Ask SANset (the real handler) over the demo estate (18,090
VMs, built in about 8 s in a temp folder, with its fake metrics, in process) and scores each answer:

- **cause**: the diagnosis code the demo plants on the VM, or its words, appears in the answer;
- **table**: the question compiled to exactly the expected list and filters; **chart**: it became a chart;
- **tools**: required tools called, at most `max_tools` calls;
- **guard**: values not found in the data (default allowed: 0);
- tool calls, latency, tokens (from the audit).

It prints a scorecard and writes JSON (`-out`, default `ai-eval.json`). Nothing is read from any source; the only
outbound calls go to the gateway.

### After a gateway model change

From an API pod (it has config.yaml and the key Secret):

```sh
kubectl -n sanset exec deploy/sanset-api -- sanset ai-eval -model claude-opus-5-5,new-model-name -out /tmp/ai-eval.json
kubectl -n sanset cp sanset/<pod>:/tmp/ai-eval.json ai-eval.json
```

Two names run side by side (same gateway, `api.ai.model` replaced). Change `api.ai.model` on Settings only when the
new model passes at least as many scenarios with no more values not found in the data. Other flags:
`-model none` (SANset's own answers: the baseline), `-model selftest` (a scripted model: checks the harness and the
estate without the gateway), `-only id,id`, `-scenarios file.yaml`, `-base-url`, `-min-pass N` (exit 1 below N).

### Scenario file

The shipped suite is `internal/aieval/scenarios.yaml` (20 scenarios: 12 diagnosis causes, 5 list questions,
1 chart, what breaks, capacity). Format:

```yaml
version: 1
estate: {vcenters: 14, hosts: 1270, vms: 18090}   # half the site: without ISLs the ONTAP cases need
                                                  # enough hosts at the cluster's site (600 hosts gave none)
scenarios:
  - id: why-ora-prod-db71
    question: Why is ora-prod-db71 slow?
    expect: {vm: ora-prod-db71, cause: pmax-fe-director, tools: [diagnose_vm], max_tools: 6}
  - id: table-orphan-luns-1tb
    question: List orphan LUNs over 1 TB
    expect: {table: {list: luns, filters: {kind: orphan, mingb: "1024", sort: "-size"}}}
  - id: impact-fabric-b
    question: What breaks if I reboot fabric B?
    expect: {tools: [impact], answer_has: ["fabric B"], max_tools: 6}   # "a|b" = either
    selftest: {tools: [{name: impact, args: {kind: fabric, value: B}}], answer: ...}   # optional
```

Other `expect` keys: `chart`, `any_tool`, `max_unsupported`. A scenario whose VM no longer carries the cause in the
demo is marked `estate` (fix the scenario, not the model). CI runs the harness with the scripted model
(`internal/aieval`, TestHarness) and checks every expected cause is still planted (TestShippedSuite).

## Browser demo

There is no model in the demo. The Ask chip **Sample AI answer: why is ora-prod-db71 slow?** gives a canned
answer written from SANset's real diagnosis with one made-up number (2,317 MB/s), so the mark and the warning show,
and the run appears on Settings > AI activity.

## Assumptions to check on site

- The gateway returns `usage` (input, output, cache tokens) on every Messages answer; a gateway that strips it
  shows 0 tokens.
- AI activity is per API replica (3 replicas: each shows its own runs). The metrics add up across replicas.
