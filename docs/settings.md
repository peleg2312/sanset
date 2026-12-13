# Settings screen

`/settings` shows SANset's own config and lets admins change part of it in the
UI. It never writes to a source system: it only changes what SANset reads and
how it judges what it reads. (Game lab only lets lab game days change listed lab
systems with lab-only accounts: docs/gamedays.md, "Lab mode".)

| Group, section | What you can change | Applies |
|---|---|---|
| Sources, Sources | Pause or resume a source, add, edit or remove one (URL, user, password file, interval, budget, MDS fabric and zones, Unisphere arrays, UCS mode) | Collector and api within about a minute, no restart |
| Sources, Sites | Your data centers and which vCenters, arrays and switches are at each (docs/sites.md) | Within a minute |
| Sources, NetApp | Which NetApp clusters and SVMs SANset watches (docs/netapp.md) | Within a minute |
| Sources, Metrics | External VictoriaMetrics URL (empty = built-in). Harvest: its own database (default), its exporters, or SANset's database | Live, within a minute |
| Rules and thresholds, Thresholds | What is slow (ms and times normal) and the switch port and PowerMax front-end limits used by "Why is it slow" | Within a minute (cached answers age out) |
| Rules and thresholds, Golden rules | Switch config sections every MDS switch (or every switch of a fabric) must have alike | Within a minute |
| Rules and thresholds, End dates | Licences and support contracts to warn about (docs/expiry.md) | Within a minute |
| People and owners, Owners | The owner rules of the Capacity page, with a box to try a name | Within a minute |
| People and owners, Sign-in | AD URLs, domain, allowed group, admin group, base DN, CA file or no certificate check, StartTLS or plain LDAP. Save needs a test sign-in by a new admin (docs/signin.md) | Within a minute, no restart |
| AI, AI gateway | Gateway URL, model, key header, certificate check. No key is fine (the key file, if any, stays in config.yaml) | Within a minute, no restart (answers already running finish on the old gateway) |
| AI, AI activity | Nothing: every model call, who asked, tokens, tools | |
| AI, Brain | The team brain's GitLab repository (URL, project, branch, plugin and notes folders, CA), the read-only GitLab token (kept in the `<release>-brain` Secret, never here), Test, Sync now, what was found, and each brain MCP server on or off with its call budget (docs/brain.md) | Live, within a minute |
| System, Version and upgrades | Version and upgrades: installed and previous version, upload an upgrade file and watch its steps, roll back, the last 30 upgrades (admins). Metric storage per VictoriaMetrics copy: used, free, GB/day, days left, steady state at retention (docs/metrics-storage.md). Read only below it: session length, metrics URLs, topology source, MCP, where settings are saved | Upgrades: at once, no downtime. The rest: in Helm values |
| System, Game lab | Lab mode on or off, the auto-undo time (5-240 min), and the lab systems: add, edit, remove, Test connection (read only). Each has its own lab account; the password is a file under the secrets folder, never a source's. Shows the allow-list of changes a game may make | Within a minute |
| System, History | The last 30 changes, who and what | |

Sections sit in five groups. On a wide screen (1400 px and up) the groups are a list on the left; narrower, one
select at the top picks the section. Every section fits a 375 px phone with no sideways scroll: edit tables turn
into one card per row and tables of numbers scroll inside their own box.

Old links keep working: `?tab=` takes a section id (`sources`, `sites`, `netapp`, `metrics`, `thresholds`,
`golden`, `dates`, `owners`, `signin`, `ai`, `aiactivity`, `brain`, `system`, `gamelab`, `history`) or an older
name (`auth`, `expiries`, `netapp_exclude`, `game_lab`, `upgrade`, `ai_gateway`...), and `#thresholds`,
`#sign-in` and the like work as well (web/src/pages/settingsnav.ts). Anything else opens Sources.

## Sources: one list, two pages

Settings > Sources is the edit form only: on or off, name, type, URL, interval, sessions and cap, and the form
under Edit. It shows no status. Each row's Status link opens that source on the Sources page
(`/sources?open=<type>&src=<name>`); the link turns red and says "failing" or "late" when the source is, so a
broken source still stands out while you edit it. The Sources page is the status page: last success, errors,
answer changes, calls a minute (Used /min), certificates and end dates. For people who may change settings
each source there has an Edit link (`/settings?tab=sources&edit=<name>`) that opens its form.

Check the layout on a running UI with `node web/test/settingswidth.mjs http://127.0.0.1:18100` (Playwright;
375 and 1440 px by default, `--sizes`): it opens every section, the old links and the Sources page, fails on
any element wider than the window, and saves screenshots to `/tmp/settingswidth`. Not part of CI, like crawl.mjs.

## Passwords typed on the screen

An admin types a source's password (or token: kuparashit, OpenShift token sign-in, VAST API token) in the
source's form. On Save SANset writes it as one key of the credentials Secret (`credentials.existingSecret`,
default `sanset-credentials`) and sets the source's `password_file` (`token_file`) to
`<secrets_dir>/<key>` itself. The key is the source's own: the key its file already names when no other
source uses that file (a typed password then replaces it in place), else `src-<source name>`. Removing a
source removes its `src-` key; keys made by hand are never removed. The collector mounts the whole Secret,
so a new or changed key reaches it within about a minute; a refused sign-in is never retried with the same
password (AD lockout guard), a changed one is tried at once.

- The password is never sent back, never logged, never written to the settings overlay or its history
  (history says "Password typed for <source>"). It is one line, at most 16 KB.
- The api may only `patch` that one Secret (Helm Role, `credentials.typedPasswords: true`, the default). It
  has no `get`, so it never reads a password back. `credentials.typedPasswords: false` turns typing off:
  the form shows only the file path, as before.
- One process without Kubernetes (`api.settings.configmap` empty): the file is written into `secrets_dir`
  (0600). Browser demo: nothing is kept.
- The file path way keeps working: "Use a file instead" shows the Password file field.
- **Test sign-in** (`POST /api/settings/sources/test`, admins): one light read-only sign-in with the form as
  it is, without saving. A typed password is used from a private temporary file, removed right after. With
  no typed password the saved one is used only where this page can read it (the api pods do not mount the
  source keys: type it, or look at the Sources page after saving). The call per type: Aria token acquire +
  release, Unisphere `/version`, MDS `show clock`, PowerFlex login, UCS login + logout, OpenShift one PV
  (`limit=1`), kuparashit the datastore download's status only, VAST the API root + one cluster, vCenter
  session + logout, NetApp the address detection (ONTAP `/api/cluster`, Unified Manager, Console, Harvest).

## Metrics database

Live, no helm. "Test connection" must pass before save (the api tests again on save).

- **No URL** (default): the built-in VictoriaMetrics on the 3 nodes. Nothing to set.
- **External URL** (base, e.g. `http://vm01:8428`): the api reads from it. The collector also writes to it
  (`/api/v1/import/prometheus`), best effort with retry; the 5-minute re-emit fills gaps. The built-in keeps
  getting every write, so going back is safe. The leader also copies its own metrics there once a minute
  (`sanset_pull_*`, last success, gap coverage, leader), so the Sources page and the Grafana pack work on it. The test reads the oldest `sanset_` sample of the last 28 days.
  Under 3 days of history it warns ("normal" needs 3 days; slow-VM checks use the plain ms limit until then).
  A warning does not block; the screen asks to confirm it before Save.
- **Harvest, its database** is the default choice: SANset reads Harvest where Harvest already writes, never
  where SANset writes its own metrics. Until its URL is set the screen says "Harvest: not set" and NetApp
  pages stay empty. "SANset's database" (`same_db: true`) is only for Harvest that writes into SANset's own
  database: the chart's own pollers or `harvest.external.scrapeTargets` (Helm sets it then).
- **Harvest, exporters** (`host:port` list): the active collector scrapes each `/metrics` once a minute
  (GET only, two at a time) and pushes with `job="harvest"`, `instance=host:port`, Harvest's labels kept.
  An exporter with no `lun_labels` yet passes with a warning: Harvest's Rest poller runs hourly.
- **Harvest, its database** (query URL): every Harvest query (`lun_*`, `volume_*`, `aggr_*`, `qos_*`,
  `snapmirror_*`...) is read there. Read only: SANset never writes to it. The test counts `lun_labels`;
  0 fails the test and the save ("No NetApp LUNs found in this database. Is it Harvest's?").
  Routing looks at metric names only. Label names (in `{...}`, `by (...)`, `on (...)`, `group_left (...)`)
  do not count. A query that reads any `sanset_` metric always stays on SANset's database.
- Password or token: name a key of the credentials Secret (mounted at `secrets_dir`). Never stored in the
  ConfigMap. A key that is not mounted fails the test. A secret typed on the screen is used for the test only.
- No Prometheus option as SANset's store (docs/deploy.md).
- The overlay key is `metrics`. An old `metrics_db` plan still parses and is ignored.

## Upgrades

Settings > System shows the installed version and takes the release's upgrade file
(`sanset-bundle-<version>.tar.gz`). The api only streams the file (up to 8 GiB) to the upgrade agent on its own
node and reads the status ConfigMap the agents write; the agent checks the signature and runs the steps, which
the screen shows live. Upload and rollback are for the same people who may change settings. Every upload and
rollback is logged with the user. Or on any node: `sudo sanset-upgrade apply <file>`. How it works:
docs/upgrades.md.

    api:
      upgrade:
        enabled: true                            # the chart sets these
        status_configmap: sanset-upgrade-status  # <release>-upgrade-status; empty: ask the agent
        agent_port: 9440                         # default
        token_file: /etc/sanset/upgrade/token    # default; the <release>-upgrade Secret
        ca_file: /etc/sanset/upgrade/ca.crt      # default; kube-root-ca.crt (k3s' server CA): verifies the agent's HTTPS
        host_ip_env: HOST_IP                     # default; the node's IP (status.hostIP)

`GET /api/version` (and the `/healthz` body) says the binary's version, the topology schema it reads and the
schema of the loaded snapshot. The demos (browser and `sanset-demo`, `upgrade: {demo: true}`) make up a history
and run any upload, or "Try a sample upgrade", through the steps in about 20 seconds.

## Own health

Settings > System has a short strip on SANset itself (`GET /api/system/health`, cached 30 s). It never calls a
polled source: the collector answers from memory, ConfigMaps are read from the Kubernetes API, disks by statfs.

- **Collector leader**: who holds the `sanset-collector` Lease, since when, and the last 10 changes with the
  reason (`acquired`, `new holder`, `lease lost`, `step-down`, `etcd stall`, `release on shutdown`). The
  collector keeps them in memory and answers on its `GET /status/self` (a standby hands it to the leader, like
  `/status/sources`). Warns with no holder, or at 3 or more changes in an hour.
  Metric: `sanset_leader_transitions_total{lease,reason}` (counted by each replica, for what it saw).
- **ConfigMap fill**: every ConfigMap SANset writes its own state to (settings overlay, plans, game days, views,
  migrations, team state parts, incidents and investigations, memory, sign-outs, advisories, interop) with
  all its keys against the 1 MiB limit. Warns at 75 %. A write that would leave more than 1000 KiB of data is
  refused with a message naming the ConfigMap ("not saved: ... remove old entries"), before the API server
  answers with an opaque error. Stores in files (dev) have no such limit.
- **Disk free**: the collector's topology build dir and each api's snapshot dir. Warns under 15 % free or under
  twice the current topology.db. Metric: `sanset_volume_free_bytes{role,what}`, every minute.

Outside Kubernetes (dev, `sanset-demo`) a line says "Not known" where there is no Lease or statfs; the browser
demo shows a made-up leader history and its in-memory stores.

## Who can change settings

    api:
      auth:
        group: SANset Users          # who may sign in
        admin_group: SANset Admins   # who may change settings (also needs group)
      settings:
        editors: admins              # admins (default) | everyone | nobody

Membership is checked at sign-in (nested groups count); admin rights last
the whole session (docs/signin.md). Without sign-in
(`api.auth` empty) nobody is an admin: the screen is view-only, except the
Sign-in tab, unless `editors: everyone` (labs only). The browser demo always lets you edit, and its
changes stay in the tab.

## Where changes go

Changes are an overlay on top of config.yaml: a section saved on the screen
(sources, owners, thresholds, ai, auth, metrics, brain) replaces the same section of config.yaml;
"Back to config.yaml" drops it again. In Kubernetes the overlay is the
ConfigMap `<release>-settings` (key `settings.yaml`):

- Helm creates it once and keeps it across upgrades (`helm.sh/resource-policy: keep`).
- Every api and collector pod mounts it at `/etc/sanset/settings` and reloads
  within about a minute.
- The api's service account has a Role that may `get` and `update` that one
  ConfigMap and nothing else (`api.settings.enabled: false` in values removes
  the Role, the ConfigMap and the screen's write access).
- Rotated Secrets and CAs apply without a restart too: every file the config
  names (`*_file`: passwords, tokens, CA files, the AI key, the api's HTTPS
  certificate) is looked at with the config, every 30 s. A changed file
  restarts only the sources that name it (their new client reads the new CA);
  passwords and tokens are read on every login or request. A password file
  that is mounted late starts its source then.
- Two people saving at once: the second gets "settings changed since you
  opened them" and reloads.

Outside Kubernetes the api writes `api.settings.file` directly.

## Safety rules (in code)

- Passwords are never shown or stored in the overlay. A typed one goes to the
  credentials Secret (above). A source names a password file,
  which must be under `api.settings.secrets_dir` (default
  `/etc/sanset/secrets`) or already be used in config.yaml; SANset's own
  secrets (session key, MCP tokens, AI key, metrics password) are refused.
  The same holds for a kuparashit `token_file`, and for the Metrics tab's
  password and token keys (test and save).
  `password_env` and `token_env` may only name a variable config.yaml already uses.
- CA files must be under the secrets folder or `/etc/sanset/ca`.
- The whole result is validated like config.yaml before it is saved (https
  URLs, budgets, plain `show` commands for MDS...). A bad overlay never stops
  a pod: it starts from config.yaml plus each overlay section that still
  validates on its own, and logs the ones left out. Sign-in is tried first,
  so a section that a newer SANset rejects (after an upgrade) or a key an
  older one does not know (after a rollback) never brings a pod up without
  sign-in.
- Every save is logged (`settings changed`, user, section, what).
