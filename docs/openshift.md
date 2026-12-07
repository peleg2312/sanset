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
