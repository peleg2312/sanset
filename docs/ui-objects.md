# Object pages: one idea, one page shape, every vendor

Gilad (2026-12-10): every object SANset knows gets a clickable page with its numbers,
what it sits in, what sits in it and its problems; vendor objects are shown as one idea
where they truly match, and kept apart where merging would confuse ("a volume and a LUN
are not the same").

## How it is built

- API: `GET /api/obj/{kind}?<the kind's keys>&range=6h` (internal/api/obj.go). One
  answer shape for every kind: `Up` (breadcrumb), `Verdict` (plain words with links),
  `Facts`, `Metrics` (now, average, peak with its time, normal = median of the 7 days
  before, limit and % of limit), `Problems`, `Tables` (objects below it, busiest first),
  `Actions`, `Notes`. Each kind is one builder in `internal/api/obj_<area>.go` that
  registers itself with `regObj`.
- UI: one component, `web/src/pages/ObjectPage.tsx`, at `/o/<kind>?...`. Same order on
  every page: breadcrumb, concept and vendor name, verdict, numbers with charts, problems,
  facts, tables (folded when long), what SANset cannot see.
- Every table that lists objects using storage ends with "VMs on it, busiest first"
  (`objTopVMs`): each VM's IOPS now against its own 7-day normal, so the VM behind a
  noisy volume, storage group, pool or datastore is one click away.

## The concept map

| Idea | What it means | NetApp | PowerMax | PowerFlex | VAST | Page |
|---|---|---|---|---|---|---|
| Array | one storage system | cluster | array | system | cluster | /arrays/<name> (+ pflex-system, vast-cluster) |
| Tenant | a slice of an array | SVM | none | protection domain (nearest) | tenant | netapp-svm, pflex-pd |
| Pool | where capacity and disk work come from | aggregate | SRP | storage pool | (cluster) | netapp-aggr, pmax-srp, pflex-pool |
| Controller | the box that runs the I/O | node | director | SDS | (cnode) | netapp-node, pmax-director, pflex-sds |
| Array port | where hosts reach the array | FC LIF | FE port | none (IP to SDS) | none | netapp-lif, pmax-port |
| Container | holds LUNs, carries QoS / I/O limit | volume (FlexVol) | storage group | none | view | netapp-volume, pmax-sg, vast-view |
| LUN | the disk a host sees | LUN | device | volume | block volume | /luns/<naa> (host side) + pflex-volume, vast-volume (array side) |
| Host connection | how one host reaches the array | igroup + LUN map + zones | initiator group, masking view + zones | SDC | host | netapp-igroup, pmax-ig, pmax-mview, pflex-sdc |

Why these merges and not others:

- **Pool** pages match well: all three answer "is the back end full or busy, and who
  uses it most". The PowerFlex pool also has rebuild traffic, the aggregate CPs and
  headroom; those show only where the vendor has them.
- **Container** and **LUN** stay separate (Gilad's correction). A NetApp volume holds
  several LUNs and datastores and can carry the QoS policy; a storage group holds devices
  and the host I/O limit. PowerFlex has no container: a PowerFlex volume IS the LUN, so
  its page is a LUN page (linked both ways with /luns/<naa>).
- **Controller** pages match: CPU or % busy, their ports, the pools or groups they serve.
- **Tenant** is a loose fit (SVM vs protection domain): the tag says "nearest", and each
  keeps its own sections.
- The PowerMax SRP and the NetApp aggregate are not merged with "array" even though a
  PowerMax usually has one SRP: an SRP has its own capacity and response time.

Every page names its idea first (black tag), then the vendor's word (outlined tag), and
one line says what the idea is called on the other vendors, so a NetApp person reading a
PowerMax SRP page knows it is "the aggregate".

## VMware, fabric, OpenShift

datastore, vcenter, vm-cluster (vSphere cluster), mds-zone, ocp-pvc are object pages too.
ESXi hosts, VMs, switches, switch ports and UCS FIs keep their own richer pages
(/hosts, /vms, /fabric/<switch>?port=, /fabric/fi/...), linked from every object page.

## Flow between pages

VM → (Why it is slow "Where" and "The problem") → container or pool or controller →
up the breadcrumb to the array, down the tables to LUNs, datastores and VMs. Every object
name on these pages is a link; nothing sends you to an unrelated list. Old links
(`/luns?group=...`) still work.

## One link helper (WP6, 2026-12-11)

Every object name is built by one helper, `objectHref(kind, keys)` in `web/src/links.ts`
(with `poolHref`, `unitHref`, `resourceHref`, `fiHrefIn` and `elemHref` for incident and
failure elements); the server's matching helpers are `objHref`, `causePage` (report root
causes) and `elemHref` (`internal/api/obj_links.go`, used by the root-cause walk).

- A name opens its object page: storage group `pmax-sg`, SRP `pmax-srp`, director
  `pmax-director`, FE port `pmax-port`, IG `pmax-ig`, masking view `pmax-mview`, aggregate
  `netapp-aggr`, node `netapp-node`, volume `netapp-volume`, PowerFlex pool / PD / SDC /
  volume `pflex-*`, ESXi cluster `vm-cluster`, vCenter `vcenter`, datastore `datastore`,
  zone `mds-zone`, FI `/fabric/fi/<domain>/<side>`. A filtered list (`/luns?group=`,
  `/capacity?pool=`, `/vms?cluster=`) is only a second, smaller link next to the name
  (the LUN list's `≡`, "Its LUNs", "forecast").
- No link when a name the page needs is empty: `objectHref` returns "" and the API's
  `cLink` drops the Href ("–", hover "not reported"). Those pages answered 400.
- An array port named with its array ("PowerMax 000197900745 FA-3D:4") opens the port's
  page (`ArrayPortLink`); on platforms without a port page, the array's Front end tab
  with `?port=` marks and scrolls to that row.
- Report root causes link their object (an FI cause: `/fabric/fi/ucs-dc19/B`, not
  `/arrays/ucs-dc19`). A NetApp node known only from its FC ports or LIFs has a page.
- Search also finds SRPs (from the SRP capacity series, read in the background),
  directors, FE ports (their page first, the MDS port second), PowerFlex protection
  domains and SDCs, MDS zones and PowerMax port groups (a masking view that uses it).
  Array hits open the array page, not the LUN list.
- Navigation: a "Fabric interconnects" tab in the Fabric hub (`/fabric/fi`, by UCS
  domain), FI names linked on the switch Connected tab, Top ports and the fabric FI table;
  VM, host and LUN pages have a breadcrumb back to their list (and vCenter, cluster or
  array); `/o/lun-vms?naa=` redirects to `/luns/<naa>`, `/o/array-load` to `/array-ports`
  (under the Performance tabs); "Wall screen" under System; ONTAP arrays have a "Nodes and
  aggregates" tab; the PowerMax Hosts tab lists initiator groups and masking views.
- `TestLinkCheck` (internal/api/linkcheck_test.go) crawls the Link/Href fields of the
  report, estate, problems, Array ports and every object page reached from them on a demo
  estate and fails on any 404 or 400; it also searches SRP_1, an FA-1D port and director,
  a PD, an SDC, a zone and a port group and opens each hit. `web/test/objecthref.test.ts`
  checks the helper and that no page links a name only to `/luns?group=`.

## Audit 2026-12-11

Every object SANset reads, whether it has a page, and where it is reached from. "Link
everywhere" means its name is a link on every page that shows it.

| Object | Page | Reached from | Gaps fixed this round |
|---|---|---|---|
| NetApp cluster | /arrays/<c>?platform=ontap | search, LUN, every NetApp page breadcrumb | |
| NetApp node | netapp-node | volume, aggregate, SVM, LUN, LIF, array front end | |
| NetApp SVM | netapp-svm | search, LUN, volume, node, LIF, igroup | igroups table added |
| NetApp aggregate | netapp-aggr | search, volume, node, LUN | |
| NetApp volume | netapp-volume | search, LUN, aggregate, SVM, LIF, igroup | |
| NetApp LUN | /luns/<naa> | search, volume, aggregate, LIF, igroup | igroup chips on the LUN page |
| NetApp FC LIF | **netapp-lif** (new) | search, node and SVM LIF tables, array front end, target ports, SAN path card, LUN masking table, zone and devices pages, igroup | was a plain name everywhere |
| NetApp igroup | **netapp-igroup** (new) | search, LUN page, SVM, LIF | had no page |
| NetApp LUN map | on netapp-igroup and netapp-lif (reporting nodes) | | not a page: a map is one row (LUN, igroup, nodes) |
| NetApp NVMe namespace | /luns/<eui> and ocp-pvc | OpenShift volumes | none needed |
| PowerMax array | /arrays/<serial> | everywhere | |
| PowerMax SRP | pmax-srp | array, SG, LUN | |
| PowerMax storage group | pmax-sg | search, LUN, SRP, director, port, IG, masking view | |
| PowerMax device | /luns/<naa> | search, SG | |
| PowerMax director | pmax-director | port, SG ports, array front end | |
| PowerMax FE port | pmax-port | SG, director, IG, masking view, array, zone and devices pages | zone and devices pages now link it |
| PowerMax port group | on pmax-mview (its ports) and pmax-ig | masking view | not a page of its own: it is a list of ports, each linked |
| PowerMax initiator group | **pmax-ig** (new) | search, SG masking table, masking view | had no page |
| PowerMax masking view | **pmax-mview** (new) | search, SG masking table, LUN page chips, IG | had no page |
| PowerFlex system, PD, pool, SDS, SDC, volume | pflex-* | search, LUN, each other | |
| PowerFlex device (disk) | worst disk latency per SDS on pflex-sds | SDS | gap: disks are not read one by one, so no page |
| VAST cluster, view, volume | vast-* | search, LUN | |
| VAST host | on the LUN page "Mapped to" and vast-volume | | gap: no page; the ESXi host page is the useful one |
| VAST quota | not read | | gap: SANset does not read quotas |
| vCenter, ESXi cluster, datastore | vcenter, vm-cluster, datastore | everywhere | |
| ESXi host, VM | /hosts, /vms | everywhere | initiator tables on the new pages link hosts |
| ESXi HBA | on the host page (fabric hops) and initiator tables | | gap: no page of its own; the host page lists each HBA with its switch port |
| Datastore cluster | not read | | gap: not in the kuparashit export |
| MDS switch, port | /fabric/<sw>?port= | everywhere | |
| MDS port-channel | /fabric/<sw>?port=port-channelN | fabric map, switch page | already a switch port page (members listed there) |
| MDS zone | mds-zone | zones page, LIF, port | zone page members now open the LIF or FE port |
| fcalias, device alias | shown as "Alias" / "Zoned as" on zone and devices pages | | gap: no page; an alias is one name for one WWPN |
| VSAN | filter on the zones page | | gap: no page; few per fabric |
| UCS domain, FI, uplink, FI port-channel | /fabric/fi/<domain>/<side> | host page, zone page, SAN path | |
| UCS vHBA, server, service profile | vHBA in initiator tables (hover shows profile and server), host page "Profile" | | gap: no page; one ESXi host per profile, the host page is that page |
| OpenShift cluster, PVC, PV, storage class | /ocp, ocp-pvc | search, LUN | |
| OpenShift namespace | filter on /ocp | | gap: no page; a filtered list answers "what does this namespace use" |

Demo: NetApp ESXi LUNs get one FC igroup per ESXi cluster and LUN maps reported by the
LUN's node and its HA partner (internal/demo/netapp_igroups.go); every PowerMax array
gets masking views per storage group and cluster, port groups of the ports those HBAs are
zoned to (internal/demo/pmax_masking.go). Both keep the zoned paths as they were.

## PowerMax service level and busiest devices (2026-12-11)

- Service level per storage group: read in the same hourly Unisphere call as the host I/O limits
  (`v1/systems/{id}/storage-groups?select=id,host_io_limit_io_sec,host_io_limit_mb_sec,service_level`), so no new call.
  Series `sanset_powermax_storage_group_slo_info{array,id,slo}` = 1, re-emitted every cycle.
  ASSUMPTION to check with `sanset probe` on site: the enhanced list calls the field `service_level`
  (the classic API calls it `slo`). The parser also takes `slo`, `serviceLevel`, `sloId` and a nested `{name}`.
  A Unisphere that refuses the field drops it from the select; if neither limits nor levels come back the call is
  skipped for an hour.
- Expected response time per level (Dell H17108, arrays without SCM drives, an average target, not a limit):
  Diamond 0.6 ms, Platinum 0.8, Gold 1, Silver 3.6, Bronze 7.2, Optimized none.
  The storage group page shows the level as a fact and a problem line when the group's average response time
  (reads and writes weighted by rate) is at least twice the target and 1 ms over it (crit at 4x and 3 ms over).
  Group tables have a Service level column and tone the write ms cell on the same rule.
- Director and front-end port pages: "Busiest devices through it" = devices of the storage groups masked through
  the port groups holding its ports (child groups included), ranked by their own IOPS from the per-device pull
  (`unisphere.device_metrics`), first 15, with MB/s, read/write ms, group and VMs on the device, plus a members
  chart of their IOPS. Unisphere does not count I/O per device per port, so the note says these are the devices
  that use it. Without per-device numbers the table is left out and the busiest storage groups table stays.

## Time windows on one page (VM page, 2026-12-11)

Every panel states its own window next to its title, in plain words. The range picker (1h to 30d,
default 6h, `?range=`) drives the charts and every panel that can read a range; a panel never shows a
window it did not read.

| Panel | Window | Follows the picker |
|---|---|---|
| How fast its disks answer, Where the latency comes from | the picker | yes |
| What changed (`/api/vms/{vc}/{name}/rises?window=`) | 1h, 3h, 6h or 12h | yes, up to 12h; past that "last 12 hours (its longest; the chart shows 7 days)" |
| Who is hurting it (`/api/contention?window=`) | 1h, 3h, 6h or 12h | yes, up to 12h, same wording |
| Why is it slow / Is anything off on the path (diagnosis) | "now (last 15 min)" | no: a reading of now |
| The chart's last hour at 20 s (vCenter-fed VMs) | ranges of 24 h or less | the last hour of it |

Load: both checks read stored metrics only (VictoriaMetrics range queries at 5-minute steps, 144
points per series at 12h); no source call, so the load rules in CLAUDE.md are untouched. The 6h answer
is the default and is shared with the plain answer's check list, so the page asks once until the picker
moves. Windows past 12h are capped because the rise and contention checks compare a before and an after
inside the window; a week would bury a 20-minute step. Helpers: `web/src/panelwin.ts`.

## Totals and capacity on every aggregate object (WP3, 2026-12-11)

The UX audit (docs/review-2026-12-11-ux-audit.md, section 2.1 items 1 to 3) found that pool, controller
and container pages charted their members but never the object itself. Now every one of them draws a
**Totals** row above its tabs, so it shows on the default tab too:

- API: a `metricSpec` with `Total: true` is the object's own number; `ObjMetric.Total` marks it in the
  answer and `NormalLo`/`NormalHi` carry its usual range (10th and 90th percentile of the same 7 days
  the normal is the median of; no extra query). Sums are one `sum(max by (...) (...))` series; latency
  is weighted by rate with `wavgQ` (`sum(lat * rate) / sum(rate)`), so VictoriaMetrics answers one line
  for a pool of 2,000 volumes. One range query per line plus one for its normal; nothing is asked of a
  source. The demo's fake store reads the same weighted shape (internal/demo/weighted.go).
- Pools carry `ObjPage.Capacity`: used of size (%), free, growth a day, days to full and the daily high
  history, from the same cached 90-day trend as the Capacity page (`objCapPool`), so the numbers agree;
  its link opens that pool's forecast (`/capacity?view=pools&pool=...`), as does the SRP and pool
  "Capacity" action. The SRP's Space chart has its size as the limit line.
- UI: `TotalsRow` in web/src/pages/ObjectPage.tsx draws one chart per group (IOPS, throughput,
  latency, then others), a line per metric, its usual range shaded, limits dashed, and the capacity tile
  and chart (size dashed red, the trend ahead dashed). Totals are left off the Graphs tab's group charts
  (they would repeat). `ObjTotals` fetches the same answer for pages outside `/o/`.

| Page | Totals row | Source of the lines |
|---|---|---|
| NetApp aggregate | read/write IOPS, MB/s, IOPS-weighted read/write latency; capacity tile, growth and full-in facts | its volumes (Harvest volume perf) |
| NetApp node | same | every volume on the node (`node` label) |
| NetApp volume | read/write IOPS, MB/s, read/write latency | the volume |
| PowerMax SRP | IOPS, MB/s (SRP HostIOs/HostMBs); read/write response time weighted by each group's reads or writes (one-SRP arrays); capacity | Unisphere SRP and storage group |
| PowerMax director | IOPS, MB/s (FEDirector HostIOs/HostMBs), its ports' response time weighted by their I/O | Unisphere |
| PowerMax FE port | IOPS, MB/s, response time (read/write where the release sends them) | Unisphere FEPort |
| PowerMax storage group | reads, writes, MB/s, read/write response time | Unisphere |
| PowerFlex pool, PD, system | read/write IOPS (pool counters), MB/s and IOPS-weighted latency of its volumes; pool capacity | PowerFlex |
| vSphere cluster | read/write IOPS, MB/s, IOPS-weighted latency of its VMs (up to 600 VMs; past that a note) | Aria or vCenter |
| Array page (`/api/obj/array?platform=&name=`) | "Performance" block: the above per platform, PowerMax adds cache write pending | as above |
| ESXi host page (`/api/obj/esx-host?vc=&host=`) | "Performance" block: its HBAs together | Aria or vCenter |
| Incident detail | the main object over the incident ±2 h (`at=` ends the range then), totals plus latency and busy, red start mark, dashed signal starts | the object's kind |
| Capacity Overview | used space over the trend window, per platform and the estate, size and trend ahead | the `/api/capacity` answer the page already reads |

`TestObjTotals` (internal/api/obj_totals_test.go, quick tier) checks over a small demo estate that each
of these kinds answers IOPS, MB/s and latency totals with history and a normal band, a capacity tile on
pools, and Up links.

Not done here: SDS and SDC totals (no per-SDS or per-SDC rate is collected yet), OpenShift PVC IOPS
(F73), MDS switch, FI and fabric totals (F131), and port speed or RAID facts (F75, F98).

## Verdicts roll up, one normal (UX audit WP4)

- One normal for a storage object's write latency (`internal/api/normal.go`, `latNorms`): its
  hour-of-week normal when stored, else the stored 4-week median, else (storage groups) the live
  4-week median. The array page's groups and volumes, the health score's "slow" line, Insights and the
  object pages' write latency tiles (`metricSpec.NormalOf`) all use it, so one group reads the same
  "× its normal" everywhere (`TestOneNormalDemo`). A "worst volume" tile takes the normal of the
  volume slowest now.
- A pool, director or port verdict rolls up its storage groups: one slow group (the array page's slow
  rule) or one well over its service level makes the SRP "Worth a look" with a link to it; a director
  or port that is not busy says the cause is elsewhere (`TestSRPProblemRollsUpFromSG`).
- A PowerFlex system page shows its array page's health reasons as its problems; its pools and
  protection domains point at them. A vSphere cluster shows its Failure pairs answer.
- NetApp aggregate, SVM and igroup pages: "Worst volume write latency" is the array page's series
  (LUN write latency); the verdict names the slowest volume with a link, and the node's consistency
  points with a link to the node. The array-load page reads fixed windows (`Range: "fixed"`, no range
  picker) and counts its pools past a limit in the verdict.
- Headroom values say their window (`windowLabel`, `headroomText` in `web/src/format.ts`): 15-minute
  average on Health and Noisy neighbours, busiest daily p95 of 7 days on Capacity, now on object tiles.
