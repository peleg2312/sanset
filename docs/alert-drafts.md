# Alert drafts and noise review

Page **Alert drafts** (`/alerts`), API `/api/alerts*`, MCP `draft_alert`. Code: `internal/api/alerts.go`.

1. Write the alert in words ("storage group write latency over 5 ms for 15 minutes on 000197900123"),
   or pick a metric, threshold, for-duration and one label filter in the form.
2. With a model, it drafts MetricsQL + op + value + for (forced tool `draft_alert`). Without one, or when the
   model's draft fails the checks, SANset's keyword parser drafts it from 14 templates (`alertTemplates`).
   Every query goes through the metric whitelist (docs/ask-tables.md).
3. SANset replays `(query) op value` over the last 30 days with `query_range`, 5-minute steps. The comparison is
   in the query, so the store sends back only breaching samples. A firing starts once the condition held for the
   for-duration and ends when it stops. The page lists firings (object, start, end, worst value, link to the
   object) and a verdict: never, quiet (< 0.1 a day), ok, noisy (1 a day or more).
4. The rule is written as Grafana provisioning YAML and Prometheus/vmalert YAML, the same shape as
   `deploy/grafana/alerts` (`grafana.RuleFiles`). Copy it by hand: SANset writes nothing to Grafana.

**Noise review**: one button replays every rule of SANset's own pack (`grafana.Rules()`) over 30 days at
15-minute steps, one rule at a time, in the background (kept 6 hours), noisiest and never-firing first.

Limits: 30 days at most, steps 1 to 15 minutes, 2 ad-hoc metric queries at a time, 100 firings listed.

## Assumptions to check on site
- The replay is an approximation of Grafana's evaluation (1-minute interval, `last` reducer): at 5-minute
  steps a breach shorter than one step can be missed, and `for` is counted from the first breaching step.
- Heavy pack rules (7-day quantiles over 6,260 ports) may hit the 2-minute timeout per rule at full scale; they
  show "Could not run".
