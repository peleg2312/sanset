# Array pages

`/arrays` lists every PowerMax array, PowerFlex system and NetApp cluster in one
table, worst first; `/arrays/<name>` shows everything about one of them as tabs
(`?tab=`), like the switch page.

## API

- `GET /api/arrays?platform=&q=&site=`: one row per array (with `site=`, only that
  site's arrays; Total and Counts too). Each row carries its `Site`, and for
  PowerMax its `Model` and `Code` (from `sanset_powermax_array_info`). Inventory from the topology
  (storage groups, PowerFlex pools or NetApp volumes; devices and LUNs; ESXi hosts
  and clusters that see them; FE ports, FC LIFs or SDSs), capacity summed over its
  pools with the soonest pool to fill (the Capacity page's 90-day answer), latency
  and IOPS now of every group or volume against its 4-week normal (the slow rule
  of Home), the busiest FE director and its queue use (PowerMax), Home's root
  cause on it, the health score (when already computed) and its replication rows.
  Order: health score, then slow groups, replication problems, worst ratio, days to full.
- `GET /api/arrays/{name}[?platform=]`: the row plus `Units` (groups or volumes,
  slow first, at most 500), `PoolList`, `Directors`, `FEPorts` (each with the MDS
  switch and port its WWPN logs in to, from `fabric_logins`), `Repl`, `Clusters`,
  `Hosts` (most LUNs first, at most 200), the health score with its deductions and
  `ReplSince` (each SRDF group in trouble: its first sample in a suspended, failed or
  partitioned state in the last 7 days, so the UI says "suspended since 21:35").

Built once a minute for all arrays (`arrays.go`, one instant query per storage
family for latency and IOPS, three for the FE directors and ports; the rest are
cached answers other pages already keep). A system the metrics know but the
topology does not (a NetApp cluster without Harvest's labels) still gets a row,
with latency from the metrics only.

## UI

`pages/ArrayPage.tsx` (`ArrayList`, `ArrayPage`), types in `data/arrays.ts`,
styles `ar-` in `pages/storage.css`.

The list sorts by any column (worst first by default), and the name's grey line
shows model, site and source. The page fits its summary in one screen at
1280x720: the full name with model, code, source and site; the health's top
three reasons as one linked line (each opens the tab that shows it); five tiles
in a fixed order: Capacity (used, free, days to full), Performance (worst
latency against normal, slow groups, IOPS), Front end (busiest director and
queue; FC LIFs; PowerFlex: storage servers), Replication (in trouble of all,
red when suspended) and Hosts. Then the same tabs in the same order on every
platform: storage groups (volumes), capacity, front end (storage servers),
replication, hosts, changes (PowerMax `array:<serial>`, NetApp `ontap:<cluster>`
EMS events). A tab that does not apply (PowerFlex replication, PowerFlex
changes, which are kept per volume) stays and says why in one line. The groups
tab has a filter box and sortable columns; a group's name opens its LUNs, its
host count opens the Hosts tab, and a NetApp `trident_pvc_<uuid>` volume links
to its OpenShift PV. Days to full use `fmtDays` (format.ts): "over 10 years"
past 3650 days, "not growing" without a date. `components/ArrayLink`
links an array name to its page; Replication, Capacity, Heatmap, Noisy neighbours
and Health scores use it.

Every array page has a **Decommission check** button (docs/decommission.md); the Arrays list links to
**Migrations** (docs/migration.md).
