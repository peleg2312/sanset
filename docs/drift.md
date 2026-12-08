# Source answer drift

After an upgrade a source may drop, rename or retype a field SANset reads; the parser then quietly shows zero or
nothing. The collector watches for it.

How: once an hour per source (`collector.drift_every`), one ordinary cycle runs with a sentinel on its context.
It sees the answers the cycle reads anyway (no extra call), at most 1 MiB of each, and records each kind of call's
shape: key paths three named levels deep with their value type (`metric_instances.metrics.PercentBusy: number`).
It compares with the last known shape (kept in `inventory_dir/drift/`):

- a key gone in two samples in a row: **missing** (not from cut answers, failed cycles or empty lists);
- a key whose type changed: **type** (`number -> string`);
- a key never seen before: **new**.

A change is **used** when the key is one the probe's field check lists for that source (internal/probe/fields.go).
Used and missing or retyped: critical; other type changes: warning; the rest notes. Changes stay open 7 days
(notes 3) or until the key comes back. Each open change is exported as
`sanset_source_field_drift{source,instance,call,field,change,used,detail}` = first seen (unix).

Where: Setup checks, check `source_field_drift` (critical and warning ones, with the source version: "Unisphere
10.2 answer for FEPort dropped field metric_instances.metrics.PercentBusy used by SANset"; acknowledge or snooze
like any finding), the Sources page (**Answer changes**, and a tag on the source), Grafana rule
`SansetSourceFieldDrift`.

What to do: read the release notes, run `sanset probe` and compare its field check, fix the parser or the field
list.

## Assumptions to check on site

- The first sample after an install or a collector move is the baseline: a change already there is not seen.
- Optional keys that come and go between answers (absent on some objects) can show as notes; two misses in a row
  are needed before "missing".

## Demo and simulator

Demo: `unis03` dropped `PercentBusy` from FEPort answers 7 hours ago (critical) and gained `PercentBusyPct` (note).
sansim: `-fault field-drift` (docs/simulation.md).
