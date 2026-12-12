# OpenShift 4.10 to 4.17 / Kubernetes 1.23 to 1.30: what SANset reads

SANset reads only four things (read-only GET). It reads no snapshot, CSI-driver, VolumeAttachment, Trident or Dell CSM
object, so no CRD and no `/apis` discovery is needed: a missing CRD cannot break it. Sources: k8s.io/api (core/v1,
storage/v1), OpenShift docs for the OAuth well-known path.

| Call | Group/version | All versions | If refused or missing |
|---|---|---|---|
| `/api/v1/persistentvolumes?limit=` | core v1 | yes (paged, 410 continue handled) | the source fails: PVs are the data |
| `/api/v1/pods?fieldSelector=status.phase!=Succeeded,status.phase!=Failed` | core v1 | yes | 400/404/405/501/303/web page: asked again without the selector, remembered 1 hour per cluster (`versions.go`); 403: PVs kept, pod links from last read, plain line |
| `/apis/storage.k8s.io/v1/storageclasses` | storage v1 (v1beta1 removed in 1.22) | yes | any error: noted, Trident SAN/NAS read from the PV alone |
| `/api/v1/nodes` (hourly; `spec.taints`, `status.addresses`, `status.volumesAttached`, Ready condition, CSI nodeid annotation) | core v1 | yes | 403: noted; no SDC-to-node match, no attachment or fenced-node checks |
| `/version` | - | yes | probe step only |
| `/.well-known/oauth-authorization-server` | OAuth (user+password sign-in only) | classic clusters | 404/405/501/web page: `https://oauth-openshift.apps.<domain>/oauth/authorize` derived from `api.<domain>`, else set `openshift.oauth_url` |
| Thanos `/api/v1/query` (optional, `thanos_url`) | Prometheus HTTP API | route `thanos-querier-openshift-monitoring.apps.<domain>` | 401/403: token/role sentence; 404/400/405/web page: "URL must be the querier route, no path" sentence; PVC fullness is optional and never fails the source |
| Thanos node-exporter series (optional): `node_disk_info{device,path,serial,wwn}`, `node_disk_device_mapper_info{device,uuid}`, `node_disk_{read,write}_time_seconds_total`, `node_disk_{reads,writes}_completed_total` | node-exporter 1.4+ (OpenShift 4.10+; the device-mapper series needs udev data) | site check: `instance` = node name, /run/udev visible | errors: last paths kept, `node_paths` source problem; never fails the source |

Not confirmed without a site capture: exact 400 text of a refused field selector (any 400 is treated as refused).

VAST CSI PVs (`csi.vastdata.com`, `block.csi.vastdata.com`) are read from the PV and its storage class alone: every CSI release shape, see docs/vendor/vast.md.
