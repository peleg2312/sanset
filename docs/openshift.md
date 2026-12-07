# OpenShift collector

One source per cluster (`type: openshift`). Hourly it lists
`/api/v1/persistentvolumes` and `/api/v1/pods` in pages of 500 and saves
`collector.inventory_dir/ocp-<cluster>.json`. The 5-minute cycle makes no API
call; it only re-emits `sanset_ocp_pvs{device=san_lun|powerflex|other}`.

## Read-only account

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: sanset-reader}
rules:
  - apiGroups: [""]
    resources: [persistentvolumes, pods]
    verbs: [get, list]
```

Bind it to a service account in its own namespace and put a long-lived token
for it in the Secret named by `password_file`.

## PV to device

| PV | Device |
| --- | --- |
| `csi-powermax.dellemc.com`, handle `csi-<cluster>-<prefix>-<name>-<array>-<dev>` | `naa.60000970` + array id + `53` + device id as ASCII hex |
| `csi-vxflexos.dellemc.com`, handle `<system id>-<volume id>` or `<volume id>` | the PowerFlex volume, then its ESXi device if any |
| `spec.fc.wwids` (static FC) | `naa.` + WWID without the leading `3` |
| anything else (Trident, NFS, ...) | kept, no device |

The LUN page lists the claims and pods on a device, and the delete check says
"in use" for any PV on it. `pv_unbound` marks Released or Available PVs that
still hold a device (reclaim candidates).

Check on site: `sanset probe -source ocp-prod` prints, per CSI driver, how many
PVs resolved to a device.

## OpenShift volumes page

`/ocp` in the UI lists every PV of every cluster with the device behind it.

- One card per cluster: volumes, space claimed, a bar of the arrays behind
  them (PowerMax, PowerFlex, other FC array, no block device), released PVs
  and PVs whose device the array does not list. Click a card to filter.
- Filters: text (claim, PV, namespace, pod or NAA), cluster, array, storage
  class, and Show: released but still holding a device, bound with no pod
  mounting it, or device not found on the array.
- Order: slowest first (default), largest, claim name, most pods. Slowest
  first reads the write latency now of every PowerMax storage group and
  PowerFlex volume in one query each (cached 1 min) and sorts the matching PVs
  by it; without metrics the list falls back to claim order.
- Latency cells: PowerMax PVs show their storage group (Unisphere, 5 min),
  PowerFlex PVs their volume (`/api/pflexstats`). NFS/Trident PVs have none.
- Largest namespaces: space claimed per namespace, a stand-in for the owner.
- A claim with no block device is still found by the search box and opens
  this page on its row.

API: `GET /api/ocp` (cards, namespaces, storage classes) and
`GET /api/ocp/pvs?q=&cluster=&ns=&backend=&class=&health=&sort=&offset=&limit=`
(`sort`: `claim`, `size`, `pods`, `lat`, `-` for descending).

Full-scale simulator (4 clusters, 12,400 PVs): every list call 7-45 ms, the
summary 80 ms.
