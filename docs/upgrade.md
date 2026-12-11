# Upgrade by hand

The normal way is one signed file and one command or upload: docs/upgrades.md. This page is the manual way,
for a site without the upgrade agent, and what to watch when rolling back by hand.

One bundle per version. Nothing on the sources changes; SANset only reads them.

## Before
1. Read the release notes of the new bundle for value changes.
2. Save what Helm does not hold (the upgrade agent does this by itself, with every state ConfigMap:
   docs/upgrades.md "Settings backups"; Settings > System lists and restores them):
   ```
   kubectl -n sanset get cm sanset-settings -o yaml > settings-backup.yaml   # Settings screen
   helm -n sanset get values sanset > values-backup.yaml
   sudo /usr/local/bin/k3s etcd-snapshot save --name pre-upgrade            # on one node
   ```
3. All pods Ready, all 3 nodes Ready (`kubectl get nodes`). Do not upgrade with a node down: the api has no spare
   node and waits for it.

## Order
1. `./install.sh verify`, then images: `./install.sh k3s` on each node, or `REGISTRY=... ./install.sh push` once.
2. The chart:
   ```
   helm upgrade sanset sanset-<v>.tgz -n sanset -f site-values.yaml --timeout 15m --wait
   ```
   No values file at hand? `--reset-then-reuse-values` (Helm 3.14+, the bundle's `bin/helm`): the new chart's
   defaults with your own values on top, as the upgrade agent does. Not `--reuse-values`: it keeps the defaults
   of the chart you installed before (api memory, VictoriaMetrics sizes and image tags). The chart adds the keys an
   older chart lacks so it still installs, and NOTES then says to run it again with `--reset-then-reuse-values`.
   `--timeout 15m`: the api rolls one pod at a time (each up to 2 minutes to load the topology), the two
   VictoriaMetrics one at a time (each flushes on stop, up to 60 s, and reopens its data), then vmagent,
   collectors and Harvest pollers. Helm's default 5 minutes is too short and marks a good upgrade failed.
3. Check: `kubectl -n sanset get pods`, the Sources page (every source green within 10 minutes), Grafana
   `sanset_gap_coverage_ratio`. Samples missed during the restart are refilled (docs/gaps.md).

**Grafana sign-in (first upgrade that brings it):** vmauth (30427) now asks every reader to sign in. Until the
Grafana data source has basic auth (user `grafana`, password in the Secret `sanset-vmauth-auth`), its SANset
panels and alerts answer 401. Steps: docs/grafana.md "Sign in to SANset's vmauth".

k3s itself: upgrade one node at a time with the new bundle's `./install.sh k3s-node` (same arguments as at
install), waiting for the node to be Ready before the next. Restarting k3s also renews certificates due within 90
days (docs/deploy.md "k3s certificates and etcd").

## Upgrade agent after a manual upgrade
A manual upgrade does not restart the node agents. If the new bundle brings agent TLS (an older install had
the agent on plain HTTP and 9440 open to everyone), run `sudo ./install.sh agent` from the new bundle on each node
afterwards: it restarts the agent on HTTPS and narrows firewalld to the nodes and the pod network. Until then the
upload on Settings > System says the agent is an older one; `sudo sanset-upgrade` on a node still works.
docs/upgrades.md "Agent security".

## Rollback
```
helm -n sanset history sanset
helm -n sanset rollback sanset <revision> --timeout 15m --wait
```
Caveats:
- **Settings screen.** The `<release>-settings` ConfigMap is in the chart with its data copied from the cluster
  (`lookup`) at each install or upgrade. A rollback re-applies the copy stored with that old revision, so
  settings saved on the screen after that revision are lost. After a rollback, compare and put them back:
  `kubectl apply -f settings-backup.yaml` (the pods pick it up within a minute). The same happens with
  `helm template`/GitOps tools, where `lookup` finds nothing: manage that ConfigMap outside the tool there.
- **Session key.** Not affected (kept with `helm.sh/resource-policy: keep`, data copied by `lookup`); with
  `api.session.existingSecret` Helm does not touch it.
- **Data formats.** VictoriaMetrics keeps reading data written by a newer patch release, not always by a newer
  minor. If the bundle moved VictoriaMetrics to a new minor, check its release notes before rolling back; when
  in doubt roll back the SANset image only (`--set images.sanset.tag=<old>`) and keep VictoriaMetrics.
- **topology.db** is rebuilt by the collector from the sources; an older collector rebuilds it in its own format
  within the hour. The api pods download it again.
- **StatefulSet volume sizes** cannot shrink or grow in place; a rollback across a size change fails. See
  docs/deploy.md "Upgrades".
