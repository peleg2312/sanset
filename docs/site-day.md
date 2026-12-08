# Site day

First run on the real estate. One command answers the open assumptions in every docs page.
Everything is read-only. Nothing leaves the site until you have looked at it.

## Before

- A machine inside the site that reaches every source (the collector node is fine).
- `sanset` binary (from the air-gap bundle) and a config with every source, read-only accounts,
  `collector.kuparashit_dir` and `api.vmauth_url` (the VictoriaMetrics with Harvest's metrics).
- Passwords in files the config points at.
- About 1 GB free memory and 200 MB disk.

## Run, in order

```sh
# 1. One source first, to check the account and the URL.
sanset probe -config site.yaml -source <one aria name>

# 2. Everything, with the capture. Use a new folder each time.
sanset probe -config site.yaml -format markdown -capture /tmp/sanset-site-day > /tmp/probe-onsite.md

# 3. Look through the capture before it leaves.
less /tmp/sanset-site-day/probe.md
grep -rniE '<domain>|<site name>|<a known host>|<a known VM>' /tmp/sanset-site-day

# 4. Topology from the real exports (also no writes to any source).
sanset topology -kuparashit <kuparashit dir> -out /tmp/topology.db
```

Options: `-kuparashit DIR` and `-vm URL` override the config. `-capture-kb 256` caps each file.
`-capture-per-call 3` caps files per kind of call. `-source kuparashit` or `-source harvest` runs one part.

## What it does

- Every source: one normal cycle, plus a few hourly calls on one array or system (volume fields,
  SRP capacity, Aria vCenter adapters, PowerFlex net capacity and VTrees).
- kuparashit: every export. Counts, HBA WWNs per host, any per-path state, parse errors.
- Harvest: per metric SANset reads, the series count and the label names (GET only).
- Field check: each field a parser relies on is `found`, `empty`, `MISSING` or `not asked`.

## How long, how much load

- 3 to 5 minutes. Sources run in parallel; each stays inside its own budget and deadline.
- The same load as one collector cycle. Extra: about 5 calls per Unisphere server and PowerFlex
  system, 2 per Aria, about 90 small GETs to VictoriaMetrics (10 per second at most).

## Bring back

- The folder `/tmp/sanset-site-day` (it holds `probe.md`, the sanitized report).
- Nothing else. `/tmp/probe-onsite.md` has real names: it stays on site.

What the capture holds and how it is sanitized: `README.txt` in the folder. Names, addresses,
serials and WWN tails are hashed with a key that is never written; secrets say REDACTED.
When in doubt about a file, delete it. The field check in `probe.md` does not need the files.

## After

Paste the tables of `probe.md` into docs/probe-results.md. Every `MISSING` and `empty` row is a fix.
