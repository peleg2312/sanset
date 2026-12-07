# Deploying SANset (Helm + air-gap bundle)

## What runs
| Component | Kind | Replicas | Storage | Notes |
|---|---|---|---|---|
| `sanset collector` | StatefulSet | 2 | 20 Gi PVC each (topology.db, inventory) | One active via the Lease `<release>-collector`. The standby proxies `/topology.db` to the leader (`collector.peer_service`), so the API can poll either pod. |
| `sanset api` + UI | Deployment | 3, one per node | emptyDir (snapshot re-downloaded on restart) | Ready once a topology snapshot is loaded. NodePort 30081 by default. |
| VictoriaMetrics single-node | StatefulSet | 2, on different nodes | 140 Gi PVC each | Retention 1y, dedup 1m. Each holds a full copy. |
| vmagent | StatefulSet | 2, on different nodes | 20 Gi PVC each (on-disk queue, 8 GiB per target) | Writes every sample to both VictoriaMetrics. Scrapes the pods of this release annotated `sanset.io/scrape`. |
| vmauth | Deployment | 2 | none | Read paths only (`/api/v1/query*`, series, labels, metadata, status, export), first available VictoriaMetrics, retry on 5xx. NodePort 30427 for Grafana. |
| Harvest | Deployment per ONTAP poller | 1 each | none | Unchanged image. Rest 1h, RestPerf 5m, jitter 1m, objects trimmed, `autosupport_disabled: true`. |

Sizing check: about 1M active series at 5-minute resolution is about 288M samples a day, roughly 0.3 GB/day after
VictoriaMetrics compression, so 1 year is about 110 GB per copy. Raise `victoriametrics.persistence.size` if
`vm_free_disk_space_bytes` says otherwise after the first weeks.

## Use the Harvest and VictoriaMetrics you already have
Both bundled parts are optional. Nothing changes for the sources: SANset still only reads them.

**VictoriaMetrics.** Set `victoriametrics.external`:
```yaml
victoriametrics:
  external:
    enabled: true
    writeURLs: [http://vm01.corp.local:8428/api/v1/write]   # one per copy you keep
    readURL: http://vm01.corp.local:8428
    # username: sanset            # only if it sits behind vmauth or a proxy
    # passwordKey: vm-password    # key in credentials.existingSecret
    # caFile: ca.crt              # for https, a file in credentials.caSecret/caConfigMap
```
The chart then runs no VictoriaMetrics and no vmauth. SANset pushes into your VictoriaMetrics; you do not need to
add a scrape job there. We push rather than let your VictoriaMetrics scrape SANset because the collector writes
samples with the source's own timestamp and refills missed windows hours later (docs/gaps.md); a scrape only takes
"now" and would drop both. vmagent stays (2 pods): it keeps an on-disk queue, so nothing is lost while your
VictoriaMetrics is down or restarting, and it scrapes SANset's own `/metrics` (`sanset_pull_*`). The API and the gap
checker read from `readURL` (Prometheus query API, reads only). Grafana keeps using your VictoriaMetrics.
Size it for about 1M more active series at 5-minute resolution, roughly 0.3 GB/day.
`victoriametrics.replicas`, `vmauth.*` and the 140 Gi volumes no longer apply.

**Harvest.** Leave `harvest.pollers` empty, so the chart starts no poller. SANset reads Harvest's metrics
(`lun_*`, `volume_*`, `aggr_space_*`, `qos_detail_*`) from the same VictoriaMetrics, by their
usual names and labels. Then either:
- your Harvest already lands in the VictoriaMetrics SANset reads: nothing more to set; or
- it does not: list its Prometheus exporter ports and SANset's vmagent scrapes them (plain GET `/metrics`, it never
  talks to ONTAP):
  ```yaml
  harvest:
    external:
      scrapeTargets: [harvest01.corp.local:12990, harvest01.corp.local:12991]   # one port per poller
  ```
SANset needs Harvest's default Rest `Lun`, `Volume` and `Aggregate` templates (it finds NetApp LUNs by
`lun_labels{serial_hex}`) and RestPerf `Lun` and `Volume`. `WorkloadDetail` is optional (where ONTAP spends the time).

**Bundle.** Leave the images out of the air-gap tarball:
`EXTERNAL="harvest victoriametrics" VERSION=v0.1.0 deploy/bundle/build.sh`. Compressed image sizes (amd64):

| Image | Size |
|---|---|
| sanset | ~11 MB |
| vmagent v1.157.0 | ~16.5 MB |
| VictoriaMetrics v1.157.0 | ~19 MB (left out) |
| vmauth v1.157.0 | ~12.6 MB (left out) |
| Harvest 26.11.0-1 | ~35.7 MB (left out) |

So the bundle drops from about 95 MB to about 28 MB.

## Hardening in the chart
- Every pod: non-root (65532, except Harvest which keeps its image user), read-only root filesystem, no privilege
  escalation, all capabilities dropped, seccomp RuntimeDefault.
- Service account tokens are mounted only where needed: the collector (Lease get/create/update on its own Lease name)
  and vmagent (list pods in the namespace for scraping).
- NetworkPolicies (`networkPolicy.enabled`): VictoriaMetrics only from vmagent and vmauth; vmagent only from the
  collector; the collector only from the API, the other collector and vmagent; Harvest only from vmagent.
  The API and vmauth stay reachable from outside for users and Grafana.
- vmauth routes no write paths, so Grafana and the API cannot change stored data.
- Credentials never go in values: create the Secret `credentials.existingSecret` yourself.

## Before installing
1. Secret with one key per password file, plus the Harvest credentials file if ONTAP is used:
   ```
   kubectl -n sanset create secret generic sanset-credentials \
     --from-file=aria-1=./aria-1.pw --from-file=unisphere-1=./u1.pw ... \
     --from-file=harvest-credentials.yaml=./harvest-credentials.yaml
   ```
   `harvest-credentials.yaml` has Harvest's format: `Pollers: {ontap01: {username: harvest, password: ...}}`.
2. CA bundle for the sources: `credentials.caConfigMap` (or `caSecret`), mounted at `/etc/sanset/ca`; set `ca_file`
   per source. The sanset image has no system CA roots on purpose.
3. Where the kuparashit exports land: `kuparashit.volume` takes any volume source (NFS, hostPath, PVC). The default
   emptyDir only exists so the chart installs; NOTES warns about it.
4. `config.sources` and `harvest.pollers` in your values file. The chart fills every in-cluster URL and path.

## Air-gap bundle
On a connected build machine (go, npm, helm, docker or podman):
```
VERSION=v0.1.0 deploy/bundle/build.sh      # -> dist/sanset-bundle-v0.1.0.tar.gz
```
The image list comes from `images:` in the chart's values, so the bundle and the chart cannot disagree.
Carry the tarball in, unpack it, then either:
```
REGISTRY=registry.local:5000 ./install.sh push       # internal registry
helm upgrade --install sanset sanset-*.tgz -n sanset --create-namespace -f site-values.yaml \
  --set global.imageRegistry=registry.local:5000
```
or, without a registry, on each of the 3 nodes `./install.sh k3s`, then the same helm command without
`global.imageRegistry`. `./install.sh verify` checks SHA256SUMS; both modes run it first.

The bundle also carries k3s (`k3s/`: binary, air-gap images, install script, pinned by `K3S_VERSION`,
default `v1.36.7+k3s1`, checked against k3s's own checksums at build time), so it is the only thing carried in.
`K3S=0` leaves it out (about 255 MB smaller). To install k3s from it, as root on each node:
```
./install.sh k3s-node --cluster-init                                   # first node
K3S_TOKEN=<from /var/lib/rancher/k3s/server/token on node 1> \
  ./install.sh k3s-node --server https://<node1>:6443                  # nodes 2 and 3
```
Helm itself is not in the bundle; carry the `helm` binary in if the site has none.

## Upgrades
`helm upgrade` with a new bundle. The API rolls one pod at a time (no spare node, so maxSurge 0), StatefulSets roll
one pod at a time, and PodDisruptionBudgets keep 2 API pods and one of each other component up during node drains.
Sources reload without a restart: both binaries re-read the mounted config every 30 s (Kubernetes updates the
ConfigMap file within about a minute of `helm upgrade`). Only the changed, added or removed sources restart their
jobs; the others keep their state. A config that does not parse or validate is logged and ignored. A change to the
`collector` or `api` settings restarts those pods (checksum annotation); the standby collector takes the Lease within
15 s, and samples missed meanwhile are refilled (docs/gaps.md).

## Grafana
Add a Prometheus data source pointing at `http://<node>:30427` (vmauth), or at your own VictoriaMetrics when it is
external. Pull health per source:
`sanset_pull_*` and `sanset_source_last_success_timestamp`; gaps: `sanset_gap_coverage_ratio`.
Both collector pods are scraped; after a failover the old leader keeps its last pull gauges until it restarts,
so use `max by (source, instance)`.
Ready dashboards and alert rules: `grafana/` in the bundle, docs/grafana.md.

## Assumptions to confirm on site
- Harvest image `netapp/harvest:26.11.0-1` (bundled from `ghcr.io/netapp/harvest`), started with
  `--poller <name> --promPort 12990 --config /etc/harvest/harvest.yml`, and custom templates named in
  `collectors: [Rest: [sanset.yaml]]` replacing the default object list. The RestPerf object template names
  (`fcp.yaml`, `system_node.yaml`, ...) follow Harvest's `conf/restperf/default.yaml`; check them against the
  bundled version with `harvest doctor` if a poller logs a missing template.
- VictoriaMetrics, vmagent and vmauth v1.157.0 (latest stable on Dec 7 2026).
- k3s local-path storage. Any RWO storage class works (`global.storageClass`).
