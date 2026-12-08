# Array pages

`/arrays` lists every PowerMax array, PowerFlex system and NetApp cluster in one
table, worst first; `/arrays/<name>` shows everything about one of them as tabs
(`?tab=`), like the switch page.

## API

- `GET /api/arrays?platform=&q=`: one row per array. Inventory from the topology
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
  `Hosts` (most LUNs first, at most 200) and the health score with its deductions.

Built once a minute for all arrays (`arrays.go`, one instant query per storage
family for latency and IOPS, three for the FE directors and ports; the rest are
cached answers other pages already keep). A system the metrics know but the
topology does not (a NetApp cluster without Harvest's labels) still gets a row,
with latency from the metrics only.

## UI

`pages/ArrayPage.tsx` (`ArrayList`, `ArrayPage`), types in `data/arrays.ts`,
styles `ar-` in `pages/storage.css`. Tabs: storage groups (volumes), capacity,
front end (storage servers for PowerFlex), replication (not PowerFlex), hosts,
changes (PowerMax: `array:<serial>` in the change history). `components/ArrayLink`
links an array name to its page; Replication, Capacity, Heatmap, Noisy neighbours
and Health scores use it.
