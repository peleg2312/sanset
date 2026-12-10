# Active IQ Unified Manager (OCUM) as a NetApp source

SANset reads a Unified Manager 9.x (Active IQ Unified Manager, formerly OnCommand Unified Manager) as one source
that covers every cluster it manages. Source type `netapp` (= `ontap-rest`), address of Unified Manager, a
read-only Unified Manager user (any role can GET). `ontap.kind` is found on its own.

## Calls

| When | Call | What |
|---|---|---|
| detection | `GET /api/cluster` (404 on Unified Manager), then `GET /api/datacenter/cluster/clusters?max_records=1&fields=name` | tells Unified Manager from a cluster |
| hourly | `GET /api/datacenter/cluster/clusters?fields=name,uuid,key,version` | the clusters, their UUID (the gateway key) |
| hourly | `GET /api/gateways` | the clusters the gateway serves (ONTAP 9.5+, added over HTTPS) |
| every cycle, per cluster | `GET /api/gateways/<cluster uuid>/<ONTAP path without /api/>` | the same calls as a direct read (docs/vendor/ontap-rest.md): inventory hourly with `fields=`, counter tables every 5 min, EMS |

The gateway (Unified Manager 9.5+; docs.netapp.com "Gateway APIs") passes the request to the cluster with
Unified Manager's stored cluster credentials and returns ONTAP's answer unchanged. Next links come back as ONTAP
paths (`/api/storage/luns?start...`) or gateway paths; both are followed. GET only.

## What has to be on

- **API Gateway** must be enabled in Unified Manager (General > Feature Settings > API Gateway). When the gateway
  answers 404, Settings > NetApp and `sanset probe` list each cluster as "no API gateway" with that step, and nothing
  else is asked.
- A cluster added to Unified Manager over HTTP, or older than ONTAP 9.5, is not on `/api/gateways`: listed with the reason.

## Load

One budget for the address (default 1 call at a time, a few a second): Unified Manager is one VM for all clusters.
Clusters read by their own `ontap-rest` source in the same collector are skipped (the direct read wins every kind
anyway), and so are excluded clusters. Measured numbers: docs/source-load.md.

## Not used (yet), and why

- Unified Manager's own 5-minute analytics (`/api/datacenter/...` objects' metrics): one call per object per
  window, too many calls for ~24k LUNs; the gateway's counter tables give every LUN in a few pages.
- `/api/management-server/events`: ONTAP's EMS through the gateway gives the storage events SANset uses.

## A site probe must confirm

- That `/api/gateways` lists the clusters and that counter tables (`cluster/counter/tables/...`) pass through the
  gateway (documented: any ONTAP REST GET). If a release refuses counter tables through the gateway, the reader
  falls back to the objects' `statistics` (as on ONTAP 9.7-9.10).
- The gateway's next-link spelling.
