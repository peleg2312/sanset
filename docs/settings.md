# Settings screen

`/settings` shows SANset's own config and lets admins change part of it in the
UI. It never writes to a source system: it only changes what SANset reads and
how it judges what it reads.

| Tab | What you can change | Applies |
|---|---|---|
| Sources | Pause or resume a source, add, edit or remove one (URL, user, password file, interval, budget, MDS fabric and zones, Unisphere arrays, UCS mode) | Collector and api within about a minute, no restart |
| Thresholds | What is slow (ms and times normal) and the switch port and PowerMax front-end limits used by "Why is it slow" | Within a minute (cached answers age out) |
| Capacity owners | The owner rules of the Capacity page, with a box to try a name | Within a minute |
| Apps | App rules and CSV tags (docs/apps.md), with a box to try a name | Within a minute |
| Sign-in | AD URLs, domain, allowed group, admin group, base DN, CA, StartTLS. Save needs a test sign-in by a new admin (docs/signin.md) | Within a minute, no restart |
| AI gateway | Gateway URL, model, key header (the key file stays in config.yaml) | After the api pods restart |
| Metrics database | External VictoriaMetrics URL (empty = built-in), Harvest exporters or Harvest's own database | Live, within a minute |
| System | Read only: session length, metrics URLs, topology source, MCP, where settings are saved | Change in Helm values |
| History | The last 30 changes, who and what | |

## Metrics database

Live, no helm. "Test connection" must pass before save (the api tests again on save).

- **No URL** (default): the built-in VictoriaMetrics on the 3 nodes. Nothing to set.
- **External URL** (base, e.g. `http://vm01:8428`): the api reads from it. The collector also writes to it
  (`/api/v1/import/prometheus`), best effort with retry; the 5-minute re-emit fills gaps. The built-in keeps
  getting every write, so going back is safe.
- **Harvest, exporters** (`host:port` list): the active collector scrapes each `/metrics` once a minute
  (GET only, two at a time) and pushes with `job="harvest"`, `instance=host:port`, Harvest's labels kept.
- **Harvest, its database** (query URL): every Harvest query (`lun_*`, `volume_*`, `aggr_*`, `qos_*`,
  `snapmirror_*`...) is read there. Read only: SANset never writes to it. The test counts `lun_labels`.
- Password or token: name a key of the credentials Secret (mounted at `secrets_dir`). Never stored in the
  ConfigMap. A key that is not mounted fails the test. A secret typed on the screen is used for the test only.
- No Prometheus option as SANset's store (docs/deploy.md).
- The overlay key is `metrics`. An old `metrics_db` plan still parses and is ignored.

## Who can change settings

    api:
      auth:
        group: SANset Users          # who may sign in
        admin_group: SANset Admins   # who may change settings (also needs group)
      settings:
        editors: admins              # admins (default) | everyone | nobody

Membership is checked at sign-in (nested groups count). Without sign-in
(`api.auth` empty) nobody is an admin: the screen is view-only, except the
Sign-in tab, unless `editors: everyone` (labs only). The browser demo always lets you edit, and its
changes stay in the tab.

## Where changes go

Changes are an overlay on top of config.yaml: a section saved on the screen
(sources, owners, apps, thresholds, ai, auth) replaces the same section of config.yaml;
"Back to config.yaml" drops it again. In Kubernetes the overlay is the
ConfigMap `<release>-settings` (key `settings.yaml`):

- Helm creates it once and keeps it across upgrades (`helm.sh/resource-policy: keep`).
- Every api and collector pod mounts it at `/etc/sanset/settings` and reloads
  within about a minute.
- The api's service account has a Role that may `get` and `update` that one
  ConfigMap and nothing else (`api.settings.enabled: false` in values removes
  the Role, the ConfigMap and the screen's write access).
- Two people saving at once: the second gets "settings changed since you
  opened them" and reloads.

Outside Kubernetes the api writes `api.settings.file` directly.

## Safety rules (in code)

- Passwords are never shown or stored here. A source names a password file,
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
