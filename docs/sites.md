# Sites (data centers)

Every object can belong to a site: one data center with its own vCenters,
arrays, fabrics and OpenShift clusters. With sites set, a site picker in the
top bar narrows every page that supports it, lists show a Site column, and
placement on What if stays inside the workload's vCenter and site.

## Setting sites

```yaml
sites:                       # order = the order pages list them
  - name: maof
    match: ["vc-maof-*", "0001979005*"]
  - name: fn
    match: ["vc-fn-*"]
sources:
  - name: unisphere-maof
    type: unisphere
    site: maof               # every array this server reports is at maof...
  - name: mds-fn-a1
    type: mds
    site: fn
```

An object's site is decided in this order:

1. `match`: shell globs, any case, on the object's own name: vCenter, PowerMax
   array id, ONTAP cluster, PowerFlex system, MDS switch, OpenShift cluster, UCS
   domain. The first site in order whose pattern matches wins. Use it for a
   source that spans sites (kuparashit covers every vCenter; one Unisphere may
   manage arrays in two rooms; Harvest reads every ONTAP cluster).
2. `site` on the source the object came from.
3. What uses it (`how = used`): a vCenter from the arrays its hosts see, an
   array (or ONTAP cluster, PowerFlex system) from the vCenters whose hosts see
   its devices, a switch from the hosts that log in on it, a UCS domain from
   the hosts on its vHBAs, an OpenShift cluster from the storage under its
   volumes. The site with the most hosts wins.

A LUN is at its storage's site, else at the site of the hosts that see it.
VMs and hosts are at their vCenter's site.

`site:` on sources alone is enough: with no `sites:` list, the sources' sites
make the list. With a list, a source naming a site not in it is a config
error. Sites can also be edited from Settings (overlay section `sites`).

### On the Settings screen

Settings > Sites edits the same list: add, rename and delete a site, edit its
name patterns, and set each source's site, in one save (overlay section
`sites`). A rename carries every source on the old name over to the new one;
a deleted site's sources lose their site. The preview under the table shows,
from the current topology, how many vCenters, arrays, switches, OpenShift
clusters and UCS domains land at each site, and which land nowhere. Objects
placed by what uses them are worked out again at the next build, which the
collector starts when the rules change.

## Fabrics per site

Each site has its own fabrics A and B (MDS `fabric:` stays A or B). A switch's
site comes from a pattern or its MDS source's `site:`, else from the vCenters
of the hosts logged in on it. Zones, FCIDs, device aliases and fabric-port
members resolve only among switches of the same site and letter (schema 22:
`switches.site`, `zones.site`), so the same zone name or FCID at two sites
never mixes. With a site picked, the fabric page shows that site's A and B,
"Whole fabric" impact takes that site's fabric (`/api/impact?kind=fabric&value=maof/A`;
`value=A` is fabric A at every site), the switch-config twin of a switch is at
its own site, and zone changes and zoning checks name the site ("maof/A/zone").

## Every page follows the picker

With a site picked, `api()` adds `site=` to every call. Pages that filter
themselves (lists, Home, estate, fabric, OpenShift, capacity, What-if, checks)
do it server side. Every other list answer goes through one filter
(`internal/api/sitefilter.go`): rows that name an object at another site (by
VC, Array, System, Switch, Host, Ref, Refs, Object, Link and similar fields, or
a report table cell) are dropped; rows that name nothing known stay. Pages of
one object (a VM, host, LUN, array or switch) are never cut, so a link to
another site's object still opens whole. Checks count findings per site. Ask
SANset is told the picked site. Totals that are not lists (a few header
counts) can still be estate-wide.

## In the snapshot

`sites(name, ord)`, `object_sites(kind, name, site, how)` with kinds
`vcenter`, `array`, `ontap`, `pflex`, `switch`, `ocp`, `ucs`, and the columns
`vcenters.site`, `luns.site` (schema 21).

## API

- `GET /api/sites`: the sites in order with counts (vCenters, hosts, VMs,
  LUNs, arrays, ONTAP clusters, PowerFlex systems, switches, OpenShift
  clusters, UCS domains). A last row with an empty name counts what has no
  site. An empty list means no sites are set.
- `site=<name>` on a list or summary narrows it to that site. An unknown site
  is a 400. An answer that followed the filter carries the header
  `X-Sanset-Site`, so the UI can mark a page that shows every site anyway.
  Endpoints that read it: `/api/vms`, `/api/hosts`, `/api/luns` (more as
  pages gain it).
  More since: `/api/reclaim` (candidates, tiles, Total and every page are the site's own), `/api/clusters`, `/api/fabric` (switches and UCS FIs), `/api/ocp`
  and `/api/ocp/pvs`, `/api/summary` (counts for the site), `/api/estate`
  (slow VMs, causes, arrays and groups of the site; slow total is the sum of
  the kept causes).
  A cause that spans sites (one fabric cause for slow drain at both sites)
  counts and lists only the site's slow VMs; the slow total is every slow VM
  of the site's vCenters, so the sites add up to all sites.
  `/api/problems` and `/api/health/scores`: the site's arrays, systems,
  switches and the hosts of its vCenters.
- The URL keeps `?site=` on every page while a site is chosen.
- Also site-aware (round 6 hunt): `/api/insights` (off-normal list, counts, owners, filling pools),
  `/api/estate/slow/shared` (slow VMs and the "all VMs" they are compared with are the site's),
  `/api/config-compare` (switches, rules, twins, changes), `/api/whatif/examples`, the freshness notes (a source
  with nothing listed is placed by its name), the export (`site=` leaves out rows naming another site's objects; the
  Estate export button sends it), and Ask SANset (its tools read lists with `site=`). A report table's per-row
  `Links` are cut with its rows, and a cut list's `Total` drops by the rows cut.
- Walk test: `internal/api/sites_walk_test.go` calls every list route with each site and fails on a row naming
  only another site's objects.

## Pages

- Top bar: the site picker (hidden with no sites). One choice for the whole
  app, kept in the URL (`?site=`) and the browser.
- VM, host and LUN lists show each row's site; Home, the VM list's causes,
  Fabrics, OpenShift follow the picker.
- What if, new workload for a host cluster: only storage that cluster's
  vCenter already reaches (devices its hosts see, or arrays the cluster is
  zoned to), and never storage at another site. Below the ranking, the
  datastore clusters the cluster's hosts mount, ranked by the storage under
  them; the verdict names the best fully mounted one. With no cluster and a
  site picked, only that site's storage is ranked.
- Check a change: each step shows the sites it touches; a plan over several
  sites says so, with lost VMs per site.
