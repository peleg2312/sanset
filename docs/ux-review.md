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

## Round 3: page teams, second pass
- Home: even KPI strip (one line at 1440, clean grid below), array tiles in an even grid with ×normal and a share bar, balanced side panels.
- One h1 size on every page; visible focus in the dark header.
- Lists: short cause lines with ×normal, repeated storage-group numbers faded, selected-row style.
- LUN page: "Why" stacked instead of two cramped tables; host page tables get headers.
- SAN path names fit their boxes; chart legend shows the latest values.
- Flows: no sideways scroll at 1180. Impact and Check a change open with a useful starting screen.
- Reclaim risks link to what they name; Settings: small "Add source" button, readable threshold labels.

## Round 4: page teams plus a backend pass
- API wording: "LUN" instead of device in change history, checks and diagnosis; ratios written "×3.6" like the UI.
- VM "What changed" only lists changes on the VM's own path (no more zones of unrelated hosts); test added.
- Diagnosis names this VM's ports on the busy director.
- Ask opens with a live "Right now" card and recent questions; tab titles carry the problem count; skip-to-content link.
- Host page gets a stat strip; LUN page strip shows ×normal; healthy VM box no longer repeats the tiles.
- OpenShift draws at once with skeletons; slow-VM list filters by cause; LUN "slow now" groups filter the list.
- Fabric FI list scrolls in its card; Congestion page in the fabric style, red only for slow drain.
- Reclaim leads with the PV claim name; Capacity pool in the URL; Settings source filters in the URL, Sessions and Calls/s columns.

## Round 5
- Heatmap shows rows before a 4-week baseline exists (sorted after rows with a ratio) instead of an empty page.
- Grouped change rows count honestly ("4,651 HBAs on 2,330 hosts") and list each host once.
- One colour rule for write and read latency (red only when high and well above normal).
- Change pills neutral; red only for real removals. Compact change lists drop the repeated problem name.
- LUN page: same tiles as VM and host pages, "Used by" folded into "Can I remove it?", skeleton while loading.
- Host page: no blank column; SAN path fits at 1180.
- Home problem rows open the slow VMs of that group; no false "nothing off normal" while latency loads.
- What changed: filters on one row; Optics page in the fabric style; Flows 25 rows per page.
- Capacity forecast legend matches the latency chart; Reclaim explains "Check" once per type.
- Sidebar stays in view while the page scrolls; Ask "Right now" list left-aligned.

## Round 6 (new pages from other threads included)
- Sidebar fits a 760 px laptop with 24 items, no cut labels; stale-source badge matches the header.
- Duplicate CSS from merges cleaned up.
- SAN path folds the FI column into the HBA card below 1000 px, so text stays readable at 1180.
- VM disks show working paths ("1 of 2, A only"), matching the Paths tile.
- LUN masking: one row per initiator; filters in the URL.
- Switch health, Replication, Apps and Idle storage brought to the shared look (folded explanations, quiet pass cells, no sideways scroll).
- Capacity pools lead with the array; Reclaim headline honest ("181 TB in 422 candidates, 2 safe now").
- Impact start screen adds fabric interconnects; Flows scatter folded above the table.

## Round 7 (adds Health scores and Daily report)
- Home: Open problems leads (wider, firmer), space and risks share one panel, stale arrays faded.
- Stale notes are one short line; header badge "unis04 stale".
- Daily report reads as one calm document: tables fit, side-by-side short tables, no repeated sentences.
- Health scores: title matches nav, tinted score pills, keyboard rows.
- One array label ("PMAX …0412") on the VM page and SAN path; group cards open the group's LUNs.
- VM latency chart draws the 4-week normal.
- Lists: no jump when a filter turns on; only the clicked tile looks active.
- Fabrics and Congestion agree on "Busy link" vs "Slow drain"; heatmap filters by array.
- Capacity forecast labels the pool size at the edge; Sources ?status=stale opens the stale source.

## Round 8
- Lists compare against the 4-week normal (API sends WriteNormal/ReadNormal), matching the slow-VM causes.
- One "busy link" vs "slow drain" rule shared by Fabrics and Congestion (server side, tested).
- Heatmap filters by array on the server; Flows tiles filter the table (show=array|fabric).
- VM page: latency chart moved up under the diagnosis; RDMs of one storage group fold into one row.
- Home: off-normal rows on one line, white array tiles with a coloured edge, skeleton rows while loading.
- Daily report: PMAX …0412 names, thousands separators, proper product names, no mid-word breaks.
- Health scores: short tile titles, counts on filters, Clear button.
- OpenShift, Capacity owners and groups, Sources, Settings toggles: smaller cleanups.

## Round 9: finishing touches
- VM page: Disks is a tab beside the SAN path; the array-port card shows the busiest port of its group; diagnosis step and headline name the same director.
- Change details on one line with "+N".
- Health checks: severity tiles filter the list. Flows, Replication, switch and Impact tiles use the shared stat strip.
- Flows targets carry the array and front-end port; Health scores sort on the server and name the lowest object per kind.
- Home: every row opens its exact target (pool forecast, filtered risks, platform heatmap); array names ink, only the ratio red; tile skeletons.
- Cause rows end in "+N more" instead of a fade; OpenShift claim names cut in the middle.
- Daily report: "Critical NEW" on one line, print page breaks.
- Reclaim "Check" pill neutral so "Safe" stands out; Settings metrics shows how a plan applies.

## Round 10: final polish
- Home rows highlight on hover and open as one target; Ask uses the same severity marks.
- Error boxes and the failing-source banner are white cards with a red edge, not pink fills.
- VM page tabs (SAN path / Disks, HBAs / Shared datastore) share one look and full keyboard support; amber pill for a VM at risk but not slow.
- Congestion and Optics keep "Show all" in the URL; one word "Busy" across fabric pages; switch stats on one row at 1180.
- Daily report: "Open problems" wording matches the header; singular counts.
- Capacity forecast fills its panel; Settings intervals read "5 min", "1 h".
- About 60 lines of CSS nothing used any more removed.

## Calm pass (2026-12-12)

Gilad: someone new to SANset must not be hit by a wall of red and yellow words. Rules (keep them):
- Words stay ink. Severity is a marker: a 6 px red dot before a critical value (`td.crit`, `b.crit`), a left
  edge, a shape icon (Sev triangle/diamond, Answer marks), or a pill outline. A warning value is just bolder.
- No `color: var(--warning)` / `var(--critical)` on text in page CSS. Markers (icons, dots, badges, health pills,
  fabric B colour) keep their colour. The NOC wall (wall.css) keeps coloured words: it is read from across a room.
- Warning and critical boxes (`.callout.warn/.crit`, `.verdict.warn`, `.stale-note`) are white with a coloured edge, not tinted fills.
- Problem lists in a page header show the top 3 and "N more" (Fabric). Long pages show one screen first and
  "Show N more" (Path latency 50 rows, Noisy neighbours 3 detail cards, Interop 20 hosts per page).
Measured on the full-scale demo (66 pages, 1440x900): red or amber text 1,969 before, 156 after (43 pages with none); what
is left is health-score pills, Answer marks and fabric B labels. Path latency 16,028 px tall before, 2,136 after; Noisy neighbours 4,910 to 1,956; Interop 7,666 to 4,906.
