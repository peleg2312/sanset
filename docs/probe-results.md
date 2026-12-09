# Probe results

Fill this from `sanset probe -format markdown` run on the real sources (build step 1).
How to run it on site and what to bring back: [site-day.md](site-day.md).
The run's `probe.md` has a field check table (every assumption below, found / empty / MISSING)
and a Harvest metrics table; paste both here.
The estimates in docs/sources.md get replaced by these numbers.

## Versions found

From the summary table and the version rows of "Site checks". Supported: [versions.md](versions.md).

| Source | Instance | Version | Detail (model, generation, ucode) |
|---|---|---|---|
| | | | |

## Site checks

Paste the "Site checks" table of `probe.md`. For each WARN, write what was done.

| Source | Instance | Check | Level | Detail | Done |
|---|---|---|---|---|---|
| | | | | | |

## FAILED sources and what fixed them

For each FAILED line of the first run: the line, what it was (use the table "A FAILED line" in
[site-day.md](site-day.md)), what was changed. A hint that did not fit goes here as text, so the table can grow.

| Source | Instance | The FAILED line | Cause | Fix |
|---|---|---|---|---|
| | | | | |

## Run facts

Probe command and options used (`-source`, `-no-extra`, `-vm`), run time of the whole probe, machine it ran on
(it must reach every source and VictoriaMetrics itself, not only vmauth: the flags check needs `/flags`).

## Cycle timings

_Not run yet._

## Things to verify on the first run

- Aria: do the default stat keys exist on this version? Check `resources_without_data` and `samples_per_key`
  (a key with 0 is not collected or named otherwise on this version). The two `_peak` keys are the least certain.
- Aria: lag of the newest sample (expected 5 to 10 minutes), and `lag_per_vcenter`: a vCenter far behind the
  others is on a slow remote collector or its adapter stopped.
- Aria: `timestamps_on_5min_boundary` should be "N of N" (rolled-up 5-minute samples). If not, tell us: the
  gap checker and the charts expect one sample per 5-minute bucket.
- Unisphere: are arrays registered for real-time stats (needed for real Maximum values)?
- Unisphere: list key of `/volumes` and `/storage-groups` (the parser accepts any; record one sanitized answer as a fixture).
