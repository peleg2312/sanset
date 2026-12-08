# Probe results

Fill this from `sanset probe -format markdown` run on the real sources (build step 1).
How to run it on site and what to bring back: [site-day.md](site-day.md).
The run's `probe.md` has a field check table (every assumption below, found / empty / MISSING)
and a Harvest metrics table; paste both here.
The estimates in docs/sources.md get replaced by these numbers.

## Versions found

| Source | Instance | Version |
|---|---|---|
| | | |

## Cycle timings

_Not run yet._

## Things to verify on the first run

- Aria: do the default stat keys exist on this version? Check `resources_without_data` and the per-key sample counts.
  The two `_peak` keys are the least certain.
- Aria: lag of the newest sample (expected 5 to 10 minutes).
- Unisphere: are arrays registered for real-time stats (needed for real Maximum values)?
- Unisphere: list key of `/volumes` and `/storage-groups` (the parser accepts any; record one sanitized answer as a fixture).
