# Morning brief

"Since yesterday" on top of Home. One card for 8 AM. Folds to its headline once read (remembered per browser).
API `GET /api/brief?hours=12` (1 to 48), Markdown with `?format=md`, MCP tool `morning_brief`.
Ask "what happened overnight" gets the same text.

## What it shows

- **Headline**: one line. "2 problems open now, 1 fixed overnight. 1 pool full within 30 days."
- **To do today**: the top 3. Open root causes first, then stale sources, pools full within 30 days,
  new critical findings, then things that broke and recovered.
- **What broke**: root causes open now (as on Home), with their start. The headline counts every open root cause
  (`BrokeN`, before the cut); the card shows 6 lines and links to Home's open problems. Each line opens its cause
  (the slow VMs it explains, or the heatmap, congestion, LUN list). Then PowerMax storage groups
  slow in the window and fine now, with start and end. Three or more on one array are one line.
- **Stale sources**: stale now (since the last success), and gaps in the window that closed.
- **Full within 30 days**: pools from the Capacity forecast.
- **New findings**: setup check findings first seen in the window, one line per check, worst first
  (each opens `/checks?open=<check>`).
- **What changed**: the newest changes from What changed, with the count. Details are cut to about 90 characters.
- **Ending within 30 days** and **Stale sources** are cut to 6 lines with a count ("and 8 more"); a source with several gaps is one line ("was stale 4 times").
- Times in the Markdown and the to-do text carry the site's zone (`since 02:10 IST`).
- **ONTAP events** (only when there are some): EMS events raised in the window or still active, error or worse, or
  about a LUN, volume space, a port or ransomware ([ems.md](ems.md)). An active severe one on a LUN, volume, port,
  aggregate or disk goes to the to-do list ("Check ONTAP: ...").

## How it is built

Reuses the caches the pages fill: estate root causes, capacity (90-day trend), freshness, findings, change history.
Adds two light range reads (plus the shared cached ONTAP EMS read), 10-minute and 5-minute steps: storage group write latency over the floor,
and each source's last success. Cached 5 minutes, warmed with Home.

## Limits

- Start times come from PowerMax storage group history. PowerFlex, NetApp and fabric causes say "now" without a start.
- "Slow" uses today's stored normal for the whole window.
- A source gap is seen only when its collector kept writing the last-success series.
