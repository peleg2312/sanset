# UX review log

Ten rounds of independent review and fixes over every page (Dec 2026). Each round
screenshots every page at 1440 (full page) and 1180x760 (laptop first screen) from
the site-scale demo estate, then reviewers critique and the top findings are fixed.

## Round 1: six lenses over all pages
Reviewers: on-call engineer, visual design, consistency, copy and density,
accessibility, speed feel. Fixed:
- Red is a signal, not a fill: tinted treemap tiles, callouts and status pills; ghost "open problems" button.
- Lighter tables (thin head rule, no underlined links, tabular numbers); calmer sidebar and panels; no rainbow bar.
- Two-tone focus ring visible on red; contrast fixes (diagnosis discs, fabric B text, sort marks).
- Header: one "Read-only · 21:23" line, warns when data is old or the API stops answering.
- Skeleton loading, Retry on errors, VM page "Checking…" instead of a false "Healthy".
- Lists fill the screen (no inner 640 px box), sticky heads, "Clear filters" on empty, slowest first by default.
- VM page: chart keeps its size when the range changes, custom legend, "ms" axis, 24 h times; whole step rows clickable.
- Titles match the nav; repeated "SANset changes nothing" lines removed; method text folded into "How it's measured".
- Home: problems above the fold, one KPI strip. Fabrics: problem ports above the port map.

## Round 2: five page-group teams (review and fix)
- One time format (24 h) and one ratio format (×16) everywhere; "LUN" instead of device/disk (VM page keeps Disks).
- Header problem count matches Home's list.
- Home: no second search box; title and quick questions on one row.
- Lists: no sideways scroll at 1180, one-line rows, "×normal" next to slow latency, OpenShift sorts largest first.
- Fabric: FI list sorted naturally, port map fits at 1180; Flows table narrower, normal folded under Total.
- Capacity, Reclaim, Settings: no red on neutral numbers, text links instead of 26 Edit buttons, real poll intervals.
