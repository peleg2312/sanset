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
| Array port | where hosts reach the array | FC LIF (on node page) | FE port | none (IP to SDS) | none | pmax-port |
| Container | holds LUNs, carries QoS / I/O limit | volume (FlexVol) | storage group | none | view | netapp-volume, pmax-sg, vast-view |
| LUN | the disk a host sees | LUN | device | volume | block volume | /luns/<naa> (host side) + pflex-volume, vast-volume (array side) |
| Host connection | how one host reaches the array | igroup + zones | masking view + zones | SDC | host | pflex-sdc; masking views on the SG page |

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
