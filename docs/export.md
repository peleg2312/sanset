# Exports

SANset has three kinds of export. All are read-only and all open in Excel on the site's Windows desktops.

| What | Where | File |
| --- | --- | --- |
| Estate workbook | Daily report > Estate export | `sanset-estate-<date>.xlsx` (docs/report.md, "Estate export") |
| One estate sheet | `GET /api/export/estate/<sheet>.csv` | `sanset-<sheet>-<date>.csv` |
| A main list, as filtered | **Export CSV** on the list page | `sanset-<list>[-<site>]-<date>.csv` (below) |

Some pages also build a CSV in the browser from what they show (What changed, Reclaim, No I/O, Interop: `web/src/csv.ts`).

## List CSV

Each main list has an **Export CSV** button. The file has the page's filters and sort, and **every** matching
row, not only the rows on screen.

| Page | API (`?format=csv`) | File name part |
| --- | --- | --- |
| Hosts and VMs, VMs tab | `/api/vms` | `vms` |
| Hosts and VMs, ESXi hosts tab | `/api/hosts` | `hosts` |
| LUNs | `/api/luns` | `luns` |
| Arrays | `/api/arrays` | `arrays` |
| Capacity > Pools | `/api/capacity` | `pools` |
| Capacity > Find | `/api/capacity/find` | `capacity` |
| Fabric > Zones | `/api/fabric/zones` | `zones` |
| Fabric > End devices | `/api/fabric/devices` | `end-devices` |

Not on Hosts and VMs > Slow now: that view lists the slow VMs from the estate, not the VM list.

How it works (`internal/api/listcsv.go`):

- One path for every list. `?format=csv` on a list's own URL reads that list's JSON answer through the same
  handler, 500 rows at a time, and writes each page out before it asks for the next. So the filters and the
  sort are exactly the page's, and a filter added to a list later is in its CSV too. Memory is one page.
- Arrays and Capacity > Pools filter and sort in the browser. The CSV does the same on the server: Arrays
  `platform`, `q` (name, label, site, model, source) and the column sorts of the page (`sort=-iops` and so on;
  empty values last both ways); Pools `platform`, in the API's order (soonest full first).
- Cells are written for Excel: UTF-8 BOM (Hebrew names stay readable), CRLF, quotes where needed, a cell that
  starts like a formula (`=`, `+`, `-`, `@`) gets a `'`, and a digit-only id with a leading zero or 11+ digits
  (a PowerMax serial) is written `="..."` so Excel keeps it as text. Same rules as the estate CSV.
- Sizes are GB or TB, binary (GiB, TiB). Numbers the page loads per row on the side (latency, IOPS, the 24 h
  line on the VM and LUN lists) are not in the file; the estate workbook has 7-day VM latency and IOPS.
- `X-SANset-Rows` says how many rows the file has.
- At most 2 exports run at once per api pod (shared with the estate export); a third gets 429.

Cap: **250,000 rows** per file (`csvMaxRows`). The largest list at full scale is the LUN list (83k). A file
that hits the cap ends with a line `(cut at 250000 of N rows: narrow the filters)`. If the topology snapshot
is swapped during a long export, the file ends with a line saying so (rows may repeat or be missing).

Measured on the full demo estate (4 shared cores, 2026-12-11, `SANSET_SCALE=1 go test ./internal/api -run ListCSVScale -v`):
LUNs 36,885 rows in 1.3 s (4 MB), VMs 36,181 rows in 0.6 s (by latency 0.9 s), hosts 2,540 in 0.3 s,
end devices 5,807 in 0.2 s.

No MCP tool: the AI reads the lists' JSON; a CSV is for people.

## Assumptions

- 250,000 rows is enough for every list at the site's scale; narrower files come from the page's filters.
