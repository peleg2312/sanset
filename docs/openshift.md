# OpenShift collector

One source per cluster (`type: openshift`). Hourly it lists the storage
classes (one call), `/api/v1/persistentvolumes` and `/api/v1/pods` in pages of
500 and saves `collector.inventory_dir/ocp-<cluster>.json`. Between those reads
the 5-minute cycle makes one small call (`persistentvolumes?limit=1`): it proves
the cluster answers, the token is good and the account may list PVs, so a
cluster gone or a token expired shows within minutes. When the PV count it sees
(`remainingItemCount`) differs from the inventory, the inventory is read again
(at most every 15 minutes). The cycle re-emits
`sanset_ocp_pvs{device=san_lun|powerflex|ontap_san|other}`.

Every failure has one plain reason (`httpx.Why`, exported as `sanset_source_last_error_timestamp{kind,reason}`; what a cycle could not read, such as pods refused, is a partial outcome):
The Sources page shows it next to the status, the OpenShift page shows it on
the cluster's card (and a card for a configured cluster with no volumes in the
snapshot), and `sanset probe` prints it as `why`. A 410 Gone goes on with the
fresh continue token at most 5 times, then the list starts over once. A 429
(API Priority and Fairness) is waited out per its Retry-After.

## Read-only account

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: sanset-reader}
rules:
  - apiGroups: [""]
    resources: [persistentvolumes, pods, nodes]
    verbs: [get, list]
  - apiGroups: [storage.k8s.io]
    resources: [storageclasses]
    verbs: [get, list]
```

Bind it to a service account in its own namespace and put a long-lived token
for it in the Secret named by `password_file`.

## Sign in with a user name and password

Instead of a token, a source can sign in as a user (an AD account the cluster's
identity provider knows), as `oc login -u` does. Set `username`; `password_file`
(or `password_env`) then holds that user's password, not a token. The user needs
the `sanset-reader` ClusterRole above (bind it to the user or its group).

1. SANset reads `<url>/.well-known/oauth-authorization-server` (once; or set
   `openshift.oauth_url`) for the authorize endpoint.
2. It asks that endpoint (`client_id=openshift-challenging-client`,
   `response_type=token`, `X-CSRF-Token: 1`, Basic auth) and does not follow the
   302: the token and `expires_in` are in the `Location` fragment.
3. The token is the bearer for the API server and, unless `thanos_token_file` /
   `thanos_token_env` is set, the Thanos querier. It is renewed at 80% of its
   life (`expires_in`, 24 h when missing) and once more after a 401 from the API
   (at most one new sign-in per 30 seconds).
4. A refused sign-in (401 from OAuth) is never sent again with the same password
   for 30 minutes (the AD lockout is 5 wrong passwords). One ERROR line is logged,
   the source shows "the source refused the user name or password", then "sign-in
   paused until HH:MM". A changed password in the Secret is tried at once.

`openshift.oauth_ca_file` is the CA of the OAuth route when it is signed by the
ingress CA and not the API server's (default: the source's `ca_file`).
`sanset probe -source ocp-prod` prints a `sign-in` step with the token's end.
Settings > Sources: "Sign in with" Token or Username / password. In the
simulation: `ocp-oauth-expiry`, `ocp-oauth-bad-password` (docs/simulation.md).

## PVC fullness (optional)

With `openshift.thanos_url` set, every 15 minutes the collector asks the
cluster's Thanos querier (or Prometheus) two instant queries,
`max by (namespace, persistentvolumeclaim)` of `kubelet_volume_stats_used_bytes`
and `kubelet_volume_stats_capacity_bytes`, and stores them as
`sanset_pvc_used_bytes` / `sanset_pvc_capacity_bytes{instance,namespace,pvc}`.
The token (`thanos_token_file` / `thanos_token_env`, default the source's own)
needs the `cluster-monitoring-view` ClusterRole. A Thanos failure does not fail
the inventory; it is a `pvc_fullness` source problem and a WARN in `sanset probe`
(403: the role is missing; 401: the token, with its expiry when it has one).
A Thanos that answers for several clusters (ACM observability, a central Thanos;
series with more than one `cluster` label value) is refused, since its claims would
be stored as this cluster's: set `openshift.thanos_selector`, e.g. `cluster="ocp-prod-01"`.
A claim's namespace is read from `exported_namespace` when the kubelet was scraped
without honor_labels. See docs/capacity-surge.md.

Tokens: `oc create token` gives a bound token that lasts 1 hour by default. The
collector and `sanset probe` read the token's expiry (not verified, only read) and
warn when it ends within 30 days or has ended; a 401 names it. Use a long-lived
token from a `kubernetes.io/service-account-token` Secret.

The querier's route is signed by the ingress CA, not the API server's: set
`thanos_ca_file` (default `ca_file`). An error answer or a partial response
(`warnings`) is logged once when it starts and once when it ends, and shown on
the Sources page.

## Node paths and latency (optional, with Thanos)

The PV page's "why is it slow / at risk" (docs/diagnosis.md, `ocp-*` causes) and four
health checks read what the nodes themselves see of the PVs' SAN devices, from the
cluster's own node-exporter through the same Thanos querier and token as the PVC fullness:

- Hourly, with the inventory, one instant query: every sd device's udev `path` and
  `serial` (`node_disk_info`) and every dm-multipath device (`node_disk_device_mapper_info`,
  `uuid` `mpath-<wwid>`), seen in the last 15 minutes. Saved in the inventory as
  `node_luns`: per node and NAA, the ID_PATH of each sd device and whether multipath holds
  it. The topology compares each node's paths with the other nodes reaching the same target
  ports (`ocp_node_luns`: paths, expected, missing targets).
- Every 5 minutes, one instant query: await (ms) and IOPS of each multipath device doing
  20 IOPS or more, stored as `sanset_ocp_node_dev_await_ms` and `sanset_ocp_node_dev_iops`
  `{instance=<cluster>, node, naa}` with Thanos' evaluation time.
- From the hourly lists already made: the nodes' `spec.taints`, `status.volumesAttached`
  and Ready condition, and the pods' `spec.nodeName` (which node each claim's pods run on).
  A PV attached to a node where none of its pods runs is kept with the time first seen
  (`stale_attach`), judged only when nodes and pods were both read fresh.

Checks: `ocp_path_lost`, `ocp_no_multipath`, `ocp_attach_stale`, `ocp_node_fenced`
(docs/checks.md). A failed read keeps the last paths and shows as the `node_paths` source
problem; it never fails the cycle. `sanset probe` reads both queries once and warns when no
SAN device comes back (node-exporter without /run/udev).

Check on site: node-exporter's `instance` label is the node name on OpenShift (a `node`
label wins when present); `serial` is ID_SERIAL_SHORT, the device's NAA (else a 128-bit
`wwn`). NVMe/TCP namespaces under native NVMe multipath have no sd devices: their paths are
not counted and their node-side latency is not read.

## PV to device

| PV | Device |
| --- | --- |
| `csi-powermax.dellemc.com`, handle `csi-<cluster>-<prefix>-<name>-<array>-<dev>` | `naa.60000970` + array id + `53` + device id as ASCII hex |
| `csi-vxflexos.dellemc.com`, handle `<system id>-<volume id>` or `<volume id>` | the PowerFlex volume, then its ESXi device if any |
| `spec.fc.wwids` (static FC) | `naa.` + WWID without the leading `3` |
| `csi.trident.netapp.io`, `protocol: block` (ontap-san: NVMe/TCP or iSCSI/FC) | the FlexVol Trident made (`internalName`, `trident_pvc_...`); the NVMe namespace or LUN in it comes from Harvest |
| `csi.trident.netapp.io`, ontap-san-economy (`internalName` is a LUN in a shared `trident_lun_pool_...` FlexVol) | that LUN, by name (in use, never on Reclaim; no latency cell yet) |
| `csi.trident.netapp.io`, ontap-nas | the FlexVol (NFS, no LUN); backend ONTAP, never "LUN not on the array" |
| anything else (NFS, ...) | kept, no device |

Other forms read: PowerMax SRDF Metro / replicated handles
(`...-<array>:<remote array>-<dev>:<remote dev>`, the first pair is the PV's
device), a PowerMax driver under another name (by the handle's shape), PowerFlex
handles with the system's name instead of its id (matched by volume id), Trident
PVs without `protocol` (SAN or NAS from the storage class's `backendType`, a
`Block` volume mode or NFS mount options) or without `internalName`
(`<storagePrefix>_<PV name with _>`). A PV whose device is not linked says why on
the page: the array or PowerFlex system is not read by SANset, the device is
not on it, or the handle is in a form SANset does not read (also counted on
the source's problems and in the probe).

The LUN page lists the claims and pods on a device, and the delete check says
"in use" for any PV on it. A device no host uses is "safe to unmask" only when every
configured OpenShift cluster was read in the last 3 hours (`OCPMaxAge`). Otherwise it is
"check first" and names the cluster ("ocp-edge-01 (not read)"). Reclaim says the same.
The collector saves each cluster's inventory on every read, so its time is the last
success. Paused (disabled) sources are not expected. The build stores the gaps in `ocp_unread` (schema 13). `pv_unbound` marks Released, Available or Failed PVs that
still hold a device (reclaim candidates). The setup check `volume_two_owners`
flags a volume bound by PVs in two clusters, or by a PV and an ESXi datastore
or RDM (docs/checks.md).

Pods link only to a Bound PV (a Released, Failed or Available PV holds no
mount; a pod naming a deleted claim waits for a new PV). Pods link to a claim's Bound PV (a claim made again leaves the old PV
Released with the same claim) and to generic ephemeral volumes (claim
`<pod>-<volume>`).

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
- NetApp ONTAP (Trident ontap-san): Trident puts one NVMe namespace
  (`sanType: nvme`) or one LUN (`iscsi`, `fcp`) in a FlexVol of its own, named
  by the PV's `volumeAttributes.internalName`. No extra Kubernetes rights are
  needed: `/api/ontapstats?v=<flexvol>` finds it in Harvest's metrics,
  `namespace_*{path=~"/vol/<flexvol>/.*"}` first, then `lun_*{volume="<flexvol>"}`,
  and returns kind (nvme or lun), cluster, SVM, path, the NVMe subsystem from
  `namespace_labels`, write/read latency (Harvest µs / 1000), IOPS and a 24 h
  trend. Slowest-first includes them. Assumption to check on site: Harvest's
  namespace templates label perf series with `path` and `svm` and
  `namespace_labels` with `volume` and `subsystem` (Harvest REST/RestPerf
  `namespace` objects enabled).
- Largest namespaces: space claimed per namespace, a stand-in for the owner.
- A claim with no block device is still found by the search box and opens
  this page on its row.

API: `GET /api/ocp` (cards, namespaces, storage classes) and
`GET /api/ocp/pvs?q=&cluster=&ns=&backend=&class=&health=&sort=&offset=&limit=`
(`sort`: `claim`, `size`, `pods`, `lat`, `-` for descending).

Full-scale simulator (4 clusters, 12,400 PVs, 1,240 Trident NVMe and 1,240
Trident NFS): every list call 7-45 ms, the summary 70-80 ms. The simulator has
no Harvest, so NVMe latency is checked against the demo estate.

## Sign-in: token or user name + password

- **User name + password**: set `username` and `password_file` (or `password_env`). SANset signs in through the cluster's OAuth server (openshift-challenging-client) and renews the token before it expires.
- **Service-account token** (no expiry worries, read-only):
  `oc create sa sanset-reader -n sanset; oc adm policy add-cluster-role-to-user cluster-reader -z sanset-reader -n sanset; oc create token sanset-reader -n sanset --duration=8760h`, then put the token in the Secret named by `token_file`.
- A 403 for `system:anonymous` means no credential reached OpenShift. Sources saved on the Settings screen before v1.0.11 replaced config.yaml's sources whole; since then config.yaml's sign-in fields win when they changed after the screen saved the source, and sources new in config.yaml are added (config/settings_sources.go). "Back to config.yaml" on Settings > Sources drops the screen's copy.
