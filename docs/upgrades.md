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
   Also SANset's own state and a list of its Secrets (names and keys, never values): "Settings backups" below.
5. **k3s** (only when the file carries a newer k3s): one node at a time, replace the binary, restart k3s, wait
   until the node is Ready and its pods are back, then the next. Pods keep running during a k3s restart.
   A node that does not come back in 10 minutes gets its old binary back and the upgrade stops.
6. **Apply**: `helm upgrade --reset-then-reuse-values --rollback-on-failure --wait --timeout 30m` with the new chart.
   The sanset image tag is set to the new version (a tag pinned in the values would otherwise hold it back).
   Your values and the Settings screen's overlay are kept (the chart copies the live overlay into each revision).
   Pods roll one at a time (api `maxUnavailable 1`, StatefulSets one by one, PDBs), so 2 api pods always serve.
7. **Health**: every SANset pod runs the new image and is ready, and the collector holds its Lease. Waits up to
   20 minutes. An api pod is ready only once it serves a snapshot, and it can only load one of its own schema, so
   a ready api of the new image always has a new-schema snapshot. Its `/healthz` says so too:
   `200 ok version=<v> topology_schema=<N> snapshot_schema=<N> snapshot=<sha256 prefix> loaded=<time>`
   (`503` before), or JSON with `Accept: application/json`.
8. **Done**, or **roll back**: `helm rollback` to the saved revision. Helm's rollback puts back the Settings
   overlay copied into that old revision, so the agent then puts back the newest overlay the old version reads:
   the one live just before the rollback (changes saved during the upgrade are kept), else the one saved before
   the upgrade. Images of the previous version stay on the nodes, so a rollback
   needs no file. The previous version is kept for manual rollback later (`sanset-upgrade rollback`).

Only the last 2 versions' images and files are kept on the nodes.

## Keeping data and settings
- **Settings screen changes** live in the `<release>-settings` ConfigMap. The chart copies the live data into
  every revision (`lookup`), so an upgrade keeps it; a rollback by the agent puts the newest readable one back
  (step 8). A rollback by hand with `helm rollback` does not: see docs/upgrade.md.
- **Team state** (triage marks, snoozes, maintenance windows; docs/triage.md) lives in the ConfigMaps
  `<release>-team-0` ... `-7`, which the api makes itself: they are not in any Helm revision, so neither an upgrade
  nor `helm rollback` writes an old copy over them, and `helm uninstall` leaves them (remove them with
  `kubectl delete cm -l sanset.io/state=team`). A settings backup before an upgrade must include them next to
  `<release>-settings`. The first api of a release with the team store moves the overlay's `triage` section into
  them once and then clears it; an old pod still saving to the overlay during the roll is taken in within
  5 minutes. A rollback to a release from before 2026-12 sees no triage (it reads the overlay), until the next
  upgrade, which finds the team store already in charge and keeps it.
- **Helm values** are reused (`--reset-then-reuse-values`: new chart defaults, your values on top).
- **Metrics** in VictoriaMetrics: the PVCs stay. Metric names are never renamed in place (add the new one, keep
  writing the old one for a release).
- **Topology** (`topology.db`) is rebuilt from the sources, never migrated: a new schema just means the new
  collector builds a new file. Old api pods keep serving their loaded snapshot until they are replaced: an api
  refuses a file whose schema it does not read and keeps the one it has. Each api sends its schema
  (`X-Sanset-Schema`) when it asks for a snapshot, and the collector answers `409` when it only has one of another
  schema, so nothing is downloaded in vain. A collector that takes the Lease with a file of another schema on its
  volume builds at once instead of waiting `collector.topology_warmup`: its own release's api pods could not open
  that file, so waiting would only keep them unready.
- **Config and overlay format: expand, then contract.** The overlay is parsed with unknown keys refused, and it
  lives in a ConfigMap no upgrade rewrites, so every release must read what every release it can be upgraded from
  (`min_upgrade_from`) wrote:
  - a key is never removed or renamed in one step: the new release reads the old key (and translates it, like the
    old `metrics_db` plan, still parsed and ignored); the old key goes only once no supported release writes it;
  - validation never refuses a value an older release accepted without first accepting and translating it;
  - an overlay written by each release with every section filled is committed under
    `internal/config/testdata/overlays/` and never edited; `TestOverlayFromOlderReleaseStillLoads` loads each one
    (with `deploy/config.example.yaml`) strictly, so a change that breaks an old overlay fails CI. Add a fixture
    whenever the overlay format changes.
  - `sanset config check -config FILE [-settings FILE]` (exit 0 ok, 1 invalid, 2 usage) reads config.yaml and the
    overlay strictly: where a pod falls back to config.yaml alone and logs, the check fails. The preflight runs
    the new binary's check on the live files, so settings the new release cannot read stop the upgrade first.
  - Rollback: the old release reads its own overlay format; a section saved with a new key while the new release
    ran would make the old pods fall back to config.yaml alone, so the agent puts the saved overlay back (step 8).

## Settings backups
Before every upgrade, rollback and restore the leading agent saves, in `/var/lib/sanset/upgrade/backups/<UTC time>/`
next to the etcd snapshot name and the Helm values (mode 0600, folder 0700):

| File | What |
|---|---|
| `backup.json` | id, node, time, kind (`upgrade`, `rollback`, `restore`), from and to version, who, Helm revision, etcd snapshot name |
| `configmaps.json` | the data of `<release>-settings` (the Settings overlay: triage, teams, end dates, every screen change), `-signouts`, `-plans`, `-gamedays`, `-advisories`, `-interop`, `-incidents` (incidents and investigations), `-memory`, and `-config` (config.yaml, for reference only) |
| `secrets.json` | every Secret in the namespace: name, type and key names. **Never a value** (Helm's own release Secrets are left out) |
| `settings.yaml`, `values.yaml`, `revision.txt` | as before |

Each node keeps the last 5 (a node keeps those it took as leader).

- **Rollback puts it back by itself.** Before `helm rollback` the agent reads the state ConfigMaps live and puts
  them back after it (Helm would re-apply the old revision's copies); one it cannot read comes from the backup
  instead. The Settings overlay goes back as in step 8 (the newest one the old version reads).
- **Settings > System > Settings backups** lists the backups of all nodes (the api asks its node's agent, which
  asks the others; a node that does not answer is named). An admin (`api.settings.editors`) can restore one,
  after a confirm. The agent then takes the upgrade lock (refused while an upgrade runs), checks that the
  installed version reads the backup's Settings overlay (`sanset config check`), saves the state as it is now
  (a `restore` backup, so a restore can be undone), and puts back the state ConfigMaps that differ. Not
  config.yaml and no Secret: Helm values own them. The pods read the new state within a minute.
- MCP `settings_backups` lists them (read only).
- Agent calls: `GET /v1/backups` (all nodes; `?local=1` this node only) and
  `POST /v1/backups/<id>/restore?by=<user>[&node=<node>]` (`node`: the node that holds it; the call is passed on).
  api: `GET /api/system/backups`, `POST /api/system/backups/<id>/restore` with `{"node": "..."}`.
- An older agent has no backups call: Settings says so until the agents run the new version.
- No new RBAC: the agent reads and writes through the node's own `k3s kubectl`; the api only talks to its agent.

## Zero downtime
- 3 api pods, one per node; the rolling update replaces one at a time and waits for it to be ready
  (a topology snapshot loaded). Users on the virtual IP keep working; at worst a page reloads.
- Collector: the standby takes the Lease within 15 s; missed samples are refilled (docs/gaps.md).
- VictoriaMetrics: two copies, rolled one at a time; vmauth reads from whichever is up; vmagent queues.

## Tested
A process-level test rolls a real collector pair and 3 api processes across a topology schema bump, behind a
proxy that sends only to ready apis (like the Service), with a steady load of search, VM page and LUN list.

```
go test -tags rollout -run TestRollout -v -timeout 60m ./internal/rollout
# knobs: ROLLOUT_SCALE=full|small  ROLLOUT_WARMUP=6m  ROLLOUT_POLL=30s  ROLLOUT_RPS=20  ROLLOUT_DIR=/tmp/ro
#        ROLLOUT_OLD_BIN / ROLLOUT_NEW_BIN: prebuilt binaries (default: this tree, and this tree with
#        topology.SchemaVersion+1 through `go build -overlay`, so the bump is never written to the tree)
```

It runs `sansim`, the old collector-0 as leader (collector-1's volume holds an old-schema `topology.db` from an
earlier term: the worst case), 3 old apis, then: collector-1 (standby) to new, collector-0 to new (stopped; the
standby takes the Lease after 15 s), then each api in turn (out of the Service, 5 s preStop, SIGTERM, a new pod with
an empty snapshot folder, wait until ready, readiness probe every 5 s: `maxSurge 0, maxUnavailable 1`), then the
same back to old (rollback). Leader election is off in the sandbox: a standby is modelled as not polling, and the
collector Service routes to the leader. `result.json` and every process log stay in `ROLLOUT_DIR`.

Measured Dec 8 2026, full scale (36,180 VMs, 101-153 MB snapshot), cloud sandbox with 4 vCPU, default
`topology_warmup` 6 min and api `poll` 30 s, 20 requests/s:

| Run | Requests | Failed | Slowest | First new api ready after (upgrade / rollback) | Snapshots downloaded and thrown away |
|---|---|---|---|---|---|
| Before the fix (old and new = the code before this change) | 19,500 | 0 | 221 ms | 392 s / 393 s | ~3.6 GB (one api fetched the other schema's file every poll for 6.5 min) |
| First upgrade that ships the fix (old = before, new = fixed) | 12,304 | 0 | 43 ms | 30 s / 392 s (the old release still waits) | ~1.6 GB, all by apis of the release before the fix |
| Both releases fixed | 4,704 | 0 | 29 ms | 10 s / 30 s | 0 (`409` instead) |

Also small scale with `ROLLOUT_WARMUP=60s ROLLOUT_POLL=10s`, before the fix: 6,499 requests, 0 failed, first new
api ready after 70 s (upgrade) and 60 s (rollback).

What it shows:
- No request failed in any run: apis leave the Service before they stop, and the others keep serving.
- Old apis kept the snapshot they had when the new collector built a new-schema file (they refused it) and stayed
  ready until replaced. The same for new apis during the rollback.
- Before the fix, the first api of the new release waited the whole `collector.topology_warmup` (the new leader had
  only a file of the old schema, which it would not rebuild until the warm-up was over), so for 6.5 minutes only 2
  apis served, and that api downloaded the 153 MB file it could not open every 30 s. A rollback had the same wait.
- With the fix the collector rebuilds at once when its file has another schema (~10 s build plus up to 30 s for its
  30-second topology job tick), apis name their schema and get `409` instead of a file they cannot open, and an api
  without a snapshot asks every 5 s instead of every `poll`. The rollback's 30 s is the old collector's first tick
  and build after it took the Lease.

## Pieces
| Piece | Where | Rights |
|---|---|---|
| `sanset-upgrade-agent` (systemd, one per node) | the sanset binary from the file, at `/usr/local/bin/sanset-upgrade`, state in `/var/lib/sanset/upgrade/` | root on its node (it runs `k3s` and `helm`). HTTPS on port 9440 of the node IP and 127.0.0.1, for the api, the other agents and the CLI only (allow-list and firewalld); every call needs the token. See "Agent security". |
| Upgrade status | ConfigMap `<release>-upgrade-status`, written by the agents | |
| Upload and status in the UI | api pod, Settings > System | none extra: reads the status ConfigMap, forwards the file to the agent on its own node. Only admins (`api.settings.editors`). |
| Token | Secret `<release>-upgrade` (`token`), made once by Helm and kept | |

The api never gets cluster rights for upgrades. An attacker who controls the api can at most hand the agent a
file, and the agent only applies files signed by the release key.

### Agent security
The agent can start an upgrade or a rollback, so it is closed three ways:

1. **TLS.** HTTPS only, TLS 1.2+. At start the agent issues itself a certificate (P-256, 1 year, never past the CA)
   from k3s' server CA (`/var/lib/rancher/k3s/server/tls/server-ca.crt` and `.key`, present on every k3s server
   node and the same on all three). It covers the node name, the hostname, every address of the node, 127.0.0.1,
   `localhost` and `tls_sans`. The key lives in memory only; the certificate is issued again 30 days before its end
   and when the CA file changes (`k3s certificate rotate-ca`). Callers verify it, never skip it: the api pod against
   the `kube-root-ca.crt` ConfigMap (k3s fills it with the same server CA; mounted at `/etc/sanset/upgrade/ca.crt`),
   the other agents and the CLI against `tls_ca`. A node with no k3s server CA (a k3s agent-only node): set
   `tls_cert`, `tls_key` and `tls_ca` in the agent config, and put that CA in a ConfigMap named by
   `upgrade.caConfigMap`. Until the CA can be read (k3s writes it at its first start) the agent waits and serves nothing.
2. **Who may connect.** The agent listens on the node IP (`node_ip`, else k3s' `node-ip`, else the node's
   InternalIP) and 127.0.0.1, not on every address; when no node IP is known it listens on all and says so in its
   log. It answers `403` before looking at the token to anyone but loopback, this host's addresses, the cluster's
   nodes (InternalIP/ExternalIP, read with `k3s kubectl` every minute and when an unknown address calls, at most
   every 15 s), k3s' `cluster-cidr` (default 10.42.0.0/16; the api pods) and `allow`. One layer down,
   `./install.sh agent` replaces the old "9440 open to all" with firewalld rich rules for the node IPs and the pod
   network (`./install.sh agent-firewall` after adding a node).
3. **Token.** Still required on every call, compared in constant time (sha256 of both, then
   `subtle.ConstantTimeCompare`).
4. **The signature before the file is unpacked.** The agent first reads `release.json` and `release.sig` straight
   out of the uploaded file (the bundle packs them first, so this is a few kilobytes; an older bundle is read
   through once without writing) and checks the signature. Only then does it unpack, and only the files the
   signed `release.json` lists, each checked against its sha256 as it is written: an unlisted or changed file
   stops it there and everything unpacked is deleted. The unpack still trusts nothing: only regular files and
   folders (no links), no absolute or `..` paths, no file twice, at most 8 GiB in all. Upload and unpack stop
   (HTTP 507) when the disk under `state_dir` would drop below a tenth of its size plus 2 GiB (the kubelet evicts
   pods below a tenth), so a wrong or huge file cannot fill the disk that k3s and etcd use. The upload itself is
   still written to `incoming/` first (the signature can only be read from the whole file).

**Upgrading from a release before agent TLS (one time).** The upgrade itself works as before: the agents that run
it are the old ones and talk plain HTTP to each other. The new agent binary is put in place during the upgrade but,
as always, runs only from the agent's next restart. Until then the new api pods refuse to talk plain HTTP to it:
Settings > System says "the upgrade agent on this node is an older one that speaks plain HTTP" and shows the
status from the ConfigMap only. `sudo sanset-upgrade status|rollback` on a node keeps working meanwhile (the new
CLI falls back to plain HTTP on 127.0.0.1 only, where nothing crosses the network). So, once, after that upgrade,
on **each** node from the new bundle's folder:
```
sudo ./install.sh agent          # new config comments, firewalld rich rules, restarts the agent (now HTTPS)
```
(or at least `sudo systemctl restart sanset-upgrade-agent` on all three, then `sudo ./install.sh agent-firewall`).
Do all three before the next upgrade: an old agent and a new one cannot run an upgrade together (the preflight
says which node answers in plain HTTP).

### Agent API (port 9440, HTTPS, `Authorization: Bearer <token>`)
| Call | What |
|---|---|
| `POST /v1/upload?by=<user>[&allow_downgrade=true][&force=true]` | Body: the upgrade file. Verifies, then starts the upgrade. `202` with the status JSON; `400` with the reason if refused, `409` if one is running (checked before the body is read too), `413` if larger than `max_upload`. |
| `GET /v1/upload/check?size=<bytes>` | Would an upload of this size be taken: busy, lock held, too large, no trust key, disk (file + unpacked copy above the 10% + 2 GB margin). `200 {"ok":true}` or the same error an upload would get. The UI asks before sending (a refusal sent while the browser is still uploading reaches it only as "connection dropped"). |
| `GET /v1/upload/parts/<id>` | Upload in parts (the UI's way, 8 MiB parts): `{"size": bytes held}`. `<id>` is 16-64 hex. |
| `PUT /v1/upload/parts/<id>?offset=<n>` | Appends the body (up to 64 MiB) when `n` is the size held; else `409 {"error","size"}` so the sender goes on from `size`. A part cut short is not kept. |
| `POST /v1/upload/parts/<id>/finish?size=<n>&by=<user>` | Size check, then as `POST /v1/upload`. Parts are removed after; `incoming/` is cleared when the agent starts. |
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
  has no `bin/helm`), `systemctl`, `restorecon` (relabels the swapped k3s binary for SELinux), `self_path` (`/usr/local/bin/sanset-upgrade`), `keep` (2), `max_upload`, `collector_lease`
  (`<release>-collector`), `peers` (node name to `host:port`, when InternalIP:port is not the way), `health_timeout`
  (20m), `k3s_timeout` (10m per node), `helm_timeout` (30m), `poll_every` (10s), `lease_duration` (2m);
  security: `listen` (default node IP + 127.0.0.1), `node_ip`, `allow` (extra CIDRs/IPs), `k3s_config`
  (`/etc/rancher/k3s/config.yaml`, read for `node-ip` and `cluster-cidr`), `tls_ca`, `tls_ca_key` (k3s' server CA),
  `tls_cert`, `tls_key`, `tls_sans`. An unknown key (a typo) is logged as a warning at start and ignored.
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
`sanset-upgrade-agent`, lets only the nodes and the pod network reach 9440/tcp in firewalld (rich rules), and records this bundle as the installed version
(`/var/lib/sanset/upgrade/releases/<version>/`, `/var/lib/sanset/upgrade/installed`). From then on every upgrade
is the one command or the upload (`./install.sh upgrade` in the unpacked bundle does the same).

### Big uploads over a slow or flaky link (2026-12-10)
On site a ~400 MB upload ended with "The upload stopped". One request carried the whole file, so any drop (a
reset on the way, a pause over 60 s, or a refusal the server answered while the browser was still sending) lost
it all and hid the reason. Now the UI asks `GET /api/system/upgrade/check` first, then sends 8 MiB parts
(`/api/system/upgrade/parts/<id>`, relayed to the agent), each tried again up to 8 times with backoff, going on
from the size the node holds. The api Service has `sessionAffinity: ClientIP` so every part reaches one pod and
its node's agent. An api or agent without parts answers 404 and the UI sends the file whole as before. Tested:
400 MB through a 4 MB/s proxy that reset the connection twice: resumed, all bytes arrived, finish reached the agent.
Without the browser: `sudo sanset-upgrade apply FILE` on a node.

## Assumptions to confirm on site
- RHEL with SELinux enforcing: the agent runs as an unconfined systemd service, like k3s itself.
- Port 9440 open between the 3 nodes and from the pod network (host firewall; `./install.sh agent` does it with
  firewalld), and closed to everything else, including any network firewall rules the site adds.
- All 3 nodes are k3s servers (they hold the server CA key the agent certificates come from).
- Helm v4.3.3 is the pinned Helm in the bundle (`HELM_VERSION`); `--rollback-on-failure` and
  `--reset-then-reuse-values` need Helm 4 (3.14+ has the second).
