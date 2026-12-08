# Upgrades on the dark site

One signed file per release. Upload it on **Settings > System**, or run one command on any node.
SANset checks it, loads it on all 3 nodes, backs up, rolls the pods one at a time with no downtime,
checks health, and goes back to the previous version by itself if anything fails.

```
sudo sanset-upgrade apply sanset-bundle-v1.5.0.tar.gz     # or upload it in the UI
sudo sanset-upgrade status                                # same steps the UI shows
sudo sanset-upgrade rollback                              # back to the version before
```

## How others do it, and what we took

| Tool | How an air-gapped upgrade works | Taken | Left out |
|---|---|---|---|
| k3s air-gap | Image tarballs in `/var/lib/rancher/k3s/agent/images/` are imported when k3s starts; `ctr images import` loads them now. k3s itself: replace the binary, restart, one node at a time (system-upgrade-controller automates this with privileged pods per node). | Import with `k3s ctr` on every node, and keep the tar in the images folder so a restarted node still has it. k3s binary swapped one node at a time. | system-upgrade-controller: privileged pods and a CRD for 3 nodes is more moving parts than a small host service. |
| Zarf | One package file (images, charts, manifests) signed with cosign; `zarf package deploy` pushes images into an in-cluster registry and runs Helm. | One signed file holding everything, verified before anything changes. | An in-cluster registry and mutating webhook: with 3 nodes, importing into each node's containerd is simpler and has nothing to keep running. |
| Replicated KOTS / Embedded Cluster | Admin console in the cluster; upload the air-gap bundle in the browser; preflight checks; deploy; version history with rollback. Embedded Cluster also upgrades k0s itself. | Upload in the UI, preflight checks, a history with one-click rollback, k3s upgrade from the same file. | The admin console holding cluster-admin rights. Here the UI pod stays unprivileged and only forwards the file; the node agent checks the signature itself. |
| Gravity (archived) | Whole cluster image incl. Kubernetes in one tarball, `gravity upgrade` on a node. | "The file is everything the site needs, nothing is downloaded." | Shipping our own Kubernetes distribution. |
| Helm | `helm upgrade --rollback-on-failure` (Helm 4; `--atomic` in Helm 3) waits for readiness and rolls back on failure; `helm rollback` to any kept revision. | Used as the engine for the apps, plus our own health checks after Helm says ready. | |

## The upgrade file
It is the same `sanset-bundle-<version>.tar.gz` used to install, so there is one file per release.
Extra files for upgrades:

| File | What |
|---|---|
| `release.json` | Version, oldest version it can upgrade from (`min_upgrade_from`), chart, images, k3s version, topology schema, notes, and the sha256 of every other file. |
| `release.sig` | ed25519 signature of `release.json` (key id + base64). |
| `bin/sanset` | The static sanset binary: the node agent, `sanset-upgrade` and `sanset config check` of the new version. |
| `bin/helm` | Helm, so the site needs none of its own. |
| `release.pub` | The public key, installed on the nodes at first install only. |

Signing happens on the build machine
(`SANSET_SIGNING_KEY=release.key SANSET_PUBLIC_KEY=release.pub deploy/bundle/build.sh`).
Make the key once with `sanset release keygen` and keep the private half off the site.
A file whose signature does not match a key in `/etc/sanset/release.pub`, or whose files do not match
`release.json`, is refused before anything is unpacked into place. Several keys may be listed (key change:
trust the new key with `./install.sh trust-key new.pub` while the old one is still trusted).

## Versions
- Any newer version can be installed straight away, skipping the ones between, as long as the installed version
  is at or above the new file's `min_upgrade_from`. Otherwise the agent says which version to install first.
- The same version again repairs (re-imports images, re-applies the chart).
- An older version is refused; use rollback. `--allow-downgrade` exists for support only.
- The node agent upgrades itself first (it is in the file), so a new release can change how upgrades work.

## What it does, step by step
The agent on the node that got the file leads. The UI shows every step live.

1. **Verify**: signature and checksums; version path (above).
2. **Preflight**: all nodes Ready and their agents answering; every SANset pod ready; each node has free disk
   for the images plus 20%; etcd healthy; no other upgrade running (a Lease). The **new** binary checks the
   current config.yaml and Settings overlay (`sanset config check`): settings the new version cannot read stop
   the upgrade here, before anything changed.
3. **Stage**: every node's agent fetches the verified file from the leader, checks it again, imports the images
   into its containerd (`k3s ctr -n k8s.io images import`) and keeps the tar in k3s' images folder. Nothing is
   running the new images yet.
4. **Backup**: an etcd snapshot (`k3s etcd-snapshot save`), the Helm values and revision, and the Settings
   ConfigMap, under `/var/lib/sanset/upgrade/backups/<time>/` on the leader.
5. **k3s** (only when the file carries a newer k3s): one node at a time, replace the binary, restart k3s, wait
   until the node is Ready and its pods are back, then the next. Pods keep running during a k3s restart.
   A node that does not come back in 10 minutes gets its old binary back and the upgrade stops.
6. **Apply**: `helm upgrade --reset-then-reuse-values --rollback-on-failure --wait --timeout 30m` with the new chart.
   Your values and the Settings screen's overlay are kept (the overlay ConfigMap is never touched by Helm).
   Pods roll one at a time (api `maxUnavailable 1`, StatefulSets one by one, PDBs), so 2 api pods always serve.
7. **Health**: every SANset pod runs the new image and is ready, every api pod has a topology snapshot of the new
   schema loaded, the collector holds its Lease, `/healthz` answers through the Service. Waits up to 20 minutes
   (a new collector waits one source cycle before its first build).
8. **Done**, or **roll back**: `helm rollback` to the saved revision; if the old version cannot read the current
   Settings overlay, the saved one is put back. Images of the previous version stay on the nodes, so a rollback
   needs no file. The previous version is kept for manual rollback later (`sanset-upgrade rollback`).

Only the last 2 versions' images and files are kept on the nodes.

## Keeping data and settings
- **Settings screen changes** live in the `<release>-settings` ConfigMap, which Helm never overwrites.
- **Helm values** are reused (`--reset-then-reuse-values`: new chart defaults, your values on top).
- **Metrics** in VictoriaMetrics: the PVCs stay. Metric names are never renamed in place (add the new one, keep
  writing the old one for a release).
- **Topology** (`topology.db`) is rebuilt from the sources, never migrated: a new schema just means the new
  collector builds a new file. Old api pods keep serving their loaded snapshot until they are replaced.
- **Config and overlay format**: a key is never removed or renamed in one step. The new version still reads the
  old key for at least one release (expand, then contract), and `sanset config check` proves it before the upgrade.

## Zero downtime
- 3 api pods, one per node; the rolling update replaces one at a time and waits for it to be ready
  (a topology snapshot loaded). Users on the virtual IP keep working; at worst a page reloads.
- Collector: the standby takes the Lease within 15 s; missed samples are refilled (docs/gaps.md).
- VictoriaMetrics: two copies, rolled one at a time; vmauth reads from whichever is up; vmagent queues.

## Pieces
| Piece | Where | Rights |
|---|---|---|
| `sanset-upgrade-agent` (systemd, one per node) | the sanset binary from the file, at `/usr/local/bin/sanset-upgrade`, state in `/var/lib/sanset/upgrade/` | root on its node (it runs `k3s` and `helm`). Listens on port 9440 for the api and the other agents; every call needs the token. |
| Upgrade status | ConfigMap `<release>-upgrade-status`, written by the agents | |
| Upload and status in the UI | api pod, Settings > System | none extra: reads the status ConfigMap, forwards the file to the agent on its own node. Only admins (`api.settings.editors`). |
| Token | Secret `<release>-upgrade` (`token`), made once by Helm and kept | |

The api never gets cluster rights for upgrades. An attacker who controls the api can at most hand the agent a
file, and the agent only applies files signed by the release key.

### Agent API (port 9440, `Authorization: Bearer <token>`)
| Call | What |
|---|---|
| `POST /v1/upload?by=<user>[&allow_downgrade=true][&force=true]` | Body: the upgrade file. Verifies, then starts the upgrade. `202` with the status JSON; `400` with the reason if refused, `409` if one is running (checked before the body is read too), `413` if larger than `max_upload`. |
| `GET /v1/status` | The status JSON (below). |
| `POST /v1/rollback?by=<user>` | Back to the previous version. `202` with the status JSON; `400` if there is no previous version, `409` if one is running. |
| `GET /v1/releases/<version>/<path>` | A verified file, for the other agents: only `release.json`, `release.sig` and files listed in `release.json`. |
| `POST /v1/stage` `{"version","from"}` | Leader to peers: fetch the version from `from` (the leader's agent URL) unless a verified copy is here, check it, import its images. Answers the node info. |
| `POST /v1/k3s` `{"version"}` | Leader to one node: upgrade this node's k3s from the staged version, wait until it is back. |
| `GET /v1/node` | This node: `{"name","agent","k3s","staged","seen","free"}` (`free` in bytes, -1 unknown). Preflight uses it. |
| `POST /v1/prune` `{"keep":[...]}` | Drop release folders and image archives of other versions. |

Errors are `{"error": "<plain text>"}`. Go callers (the CLI, the api pod) use `upgrade.Client`
(`Upload`, `Status`, `Rollback`; errors are `*upgrade.AgentError` with the HTTP code) and decode the ConfigMap
with `upgrade.DecodeStatus`.

### Status JSON (ConfigMap key `status.json`, also `GET /api/system/upgrade`)
```json
{
  "installed": "v1.4.0", "previous": "v1.3.0",
  "state": "idle | running | done | failed | rolled_back",
  "target": "v1.5.0", "by": "gilad", "leader": "node-1",
  "started": "2026-12-08T12:00:00Z", "finished": "",
  "steps": [{"name": "verify", "state": "pending | running | done | failed | skipped",
             "detail": "signed by key 1a2b...", "started": "...", "finished": "..."}],
  "nodes": [{"name": "node-1", "agent": "v1.5.0", "k3s": "v1.36.7+k3s1", "staged": ["v1.4.0", "v1.5.0"],
             "seen": "..."}],
  "error": "",
  "history": [{"from": "v1.3.0", "to": "v1.4.0", "result": "done", "at": "...", "by": "gilad"}]
}
```

Step names, in order: `verify`, `preflight`, `stage`, `backup`, `k3s`, `apply`, `health`. A `rollback` step is
added when an upgrade goes back by itself. A manual rollback runs `backup`, `rollback`, `health`.
`state` ends `done`, `failed` (nothing to undo: it stopped before `apply`, or the rollback itself failed) or
`rolled_back` (after an automatic or a manual rollback). After a manual rollback `previous` is empty.

### The agent as built
- Config `/etc/sanset/upgrade-agent.yaml` (all optional): `namespace` (sanset), `release` (sanset), `port` (9440),
  `state_dir` (`/var/lib/sanset/upgrade`), `trust_file` (`/etc/sanset/release.pub`), `node_name` (hostname; must be
  the Kubernetes node name), `token_file` (else the Secret is read with `k3s kubectl`), `k3s`, `k3s_binary`
  (`/usr/local/bin/k3s`), `k3s_service`, `images_dir` (`/var/lib/rancher/k3s/agent/images`), `helm` (used when the file
  has no `bin/helm`), `self_path` (`/usr/local/bin/sanset-upgrade`), `keep` (2), `max_upload`, `collector_lease`
  (`<release>-collector`), `peers` (node name to `host:port`, when InternalIP:port is not the way), `health_timeout`
  (20m), `k3s_timeout` (10m per node), `helm_timeout` (30m), `poll_every` (10s), `lease_duration` (2m).
- It talks to the cluster only through `k3s kubectl` (the node's own admin kubeconfig); no client library.
- The installed version is `installed` in the status ConfigMap; before the first upgrade it is read from
  `<state_dir>/installed` (one line, written by `install.sh agent`). Empty means "first registration": any version.
- Lock: Lease `<release>-upgrade`, holder `<node>#<run id>`, renewed every third of `lease_duration`.
- The config check runs `bin/sanset config check -config <config.yaml> -settings <settings.yaml>` with the data of
  ConfigMaps `<release>-config` and `<release>-settings`. A binary without that mode (exit 2 with its usage) marks
  the check skipped in the preflight detail; any other failure stops the upgrade.
- k3s comes from `k3s/k3s` in the file; `k3s/k3s-airgap-images-amd64.tar.zst` is copied to the images folder first.
  The leader's own node goes last. The old binary is kept in `<state_dir>/k3s-backup/`.
- Health checks: every pod of the release ready, every container of the `sanset/sanset` image on the new tag (from
  `image_list` in release.json, else the version), at least one api pod, the collector Lease held. The api pod's
  readiness already waits for a loaded topology snapshot, so the agent does not check the schema or `/healthz`
  through the Service itself.
- Self-update: when the file's `bin/sanset` is newer than the running agent it is copied over `self_path`
  (temporary file and rename). The running agent goes on; the new one is used from its next restart.
- Prune: after a successful upgrade every node keeps the new and the previous version's folder and image archive.
  Images already in containerd are left to kubelet's image garbage collection.
- An agent that restarts while it leads a run marks it `failed` ("agent restarted during <step>") and does not
  retry; the lock is freed. Read the status, then upload again or roll back.

## First install
`./install.sh agent` on each node after k3s (docs/deploy.md): installs `sanset-upgrade` (`/usr/local/bin`, linked
from `/usr/bin` for sudo on RHEL), Helm (`/usr/local/lib/sanset/helm`), the public key (`/etc/sanset/release.pub`,
only if there is none), `/etc/sanset/upgrade-agent.yaml` (namespace, release, port) and the systemd unit
`sanset-upgrade-agent`, opens 9440/tcp in firewalld, and records this bundle as the installed version
(`/var/lib/sanset/upgrade/releases/<version>/`, `/var/lib/sanset/upgrade/installed`). From then on every upgrade
is the one command or the upload (`./install.sh upgrade` in the unpacked bundle does the same).

## Assumptions to confirm on site
- RHEL with SELinux enforcing: the agent runs as an unconfined systemd service, like k3s itself.
- Port 9440 open between the 3 nodes (host firewall).
