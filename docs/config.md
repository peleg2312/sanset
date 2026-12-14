# config.yaml: every key

`sanset collector`, `sanset api` and `sanset probe` read one YAML file (`-config`, default
`/etc/sanset/config.yaml`). In Kubernetes the chart writes it from `config:` in the Helm values and fills
the in-cluster URLs and paths itself (marked **chart** below); anything set under `config:` wins.
A worked example: `deploy/config.example.yaml`. Check a file before an upgrade:
`sanset config check -config FILE [-settings FILE]`.

- **Unknown keys are errors.** A misspelled key stops `sanset` at start with the line and the key
  (`field slow_mss not found in type config.Thresholds`), so a typo never silently falls back to a default.
  A Settings overlay with an unknown key (after a rollback) does not stop a pod: every section that still
  reads is used, the rest comes from config.yaml, and the error is logged.
- **Every problem at once.** Missing required keys and bad values are listed together, each with its path
  (`sources[2] "u4p-dc1": set exactly one of password_file or password_env`).
- **Secrets never live here.** Files (`*_file`, mounted Secrets) or environment variables (`*_env`) are named;
  they are read on every use, so a rotated Secret needs no restart.
- Durations: `30s`, `5m`, `1h`, `24h`. Empty or 0 means the default.
- The Settings screen keeps its changes in an overlay (`api.settings.file`) whose sections replace the same
  sections here: sources, owners, checks, triage, expiries, golden rules, thresholds, ai, auth, metrics, brain, sites
  ([docs/settings.md](settings.md)).

`docs/config.md` is checked by `go test ./internal/config/` (TestConfigKeysDocumented): a key the code reads
that is not listed here, or a key listed here the code does not read, fails the test.

## api (`sanset api`)

| Key | Default | What |
|---|---|---|
| `api.listen` | `:8081` | HTTP (or HTTPS with `api.tls`) address for the UI and API. |
| `api.collector_url` | **chart** | Where to download `topology.db`, e.g. `http://sanset-collector:8080`. |
| `api.snapshot_dir` | `/data/api` | Local copies of the topology snapshot. |
| `api.topology_path` | | Instead of `collector_url`: serve this local file (dev, demos). |
| `api.vmauth_url` | **chart** | Metrics reads: the bundled vmauth, or an external VictoriaMetrics. |
| `api.metrics` | | Credentials and CA for `vmauth_url` (external VictoriaMetrics only). |
| `api.fine_read_urls` | **chart** | The 20 s store's copies (`vmfine`), read for the VM chart's 20 s lines over 30 days. Empty: 20 s only for the last hour, from vCenter. |
| `api.metrics.username` | | Basic auth user. |
| `api.metrics.password_file` | | Basic auth password file. |
| `api.metrics.bearer_token_file` | | Instead of basic auth: `Authorization: Bearer <file content>`. |
| `api.metrics.ca_file` | | CA for an `https://` URL. |
| `api.metrics.insecure_skip_verify` | false | Skip the certificate check (lab only). |
| `api.poll` | `30s` | How often the api asks the collector for a new snapshot. |
| `api.warm_parallel` | 3 | Page first answers the warm pass loads at once ([docs/backend.md](backend.md) "Request time vs precomputed"). |
| `api.stale_after` | per source type | Map of source type to age, e.g. `{unisphere: 10m}`: when pages mark numbers stale ([docs/freshness.md](freshness.md)). |
| `api.vcenter_hosts` | | Map of vCenter name (as in the topology) to the host name a browser reaches it by, for "Open in vCenter" links. Unset: the host in the export url, else the vCenter name. |
| `api.owners` | | Owner of each storage group on Capacity ([docs/capacity.md](capacity.md)); first match wins. |
| `api.owners[].match` | required | Go regular expression. |
| `api.owners[].on` | `group` | What is matched: `group`, `cluster` or `namespace`. |
| `api.owners[].owner` | `$1` | Template with `$1`, `${name}`. |
| `api.check_ignores` | | Accepted health check findings, set from the Health checks page (overlay section `checks`). |
| `api.check_ignores[].check` | | Check id, e.g. `host_single_hba`. |
| `api.check_ignores[].object` | | The finding's object; `*` matches any run of characters. |
| `api.check_ignores[].reason` | required | Why it is accepted. |
| `api.check_ignores[].by` | | Who (written by the UI). |
| `api.check_ignores[].at` | | When (written by the UI). |
| `api.triage` | | Acks, assignees, snoozes and maintenance windows ([docs/triage.md](triage.md)). Written by the pages into the overlay; rarely set by hand. |
| `api.triage.marks` | | One per finding or root cause. |
| `api.triage.marks[].key` | | `check:<id>\|<object>`, `cause:<key>` or `drift:<source>/<field>`. |
| `api.triage.marks[].ack` | | Acknowledged. |
| `api.triage.marks[].ack_by` | | |
| `api.triage.marks[].ack_at` | | |
| `api.triage.marks[].note` | | |
| `api.triage.marks[].assignee` | | A person or team, free text. |
| `api.triage.marks[].snooze_until` | | RFC 3339 time. |
| `api.triage.marks[].by` | | Last change by. |
| `api.triage.marks[].at` | | Last change at. |
| `api.triage.windows` | | Maintenance windows. |
| `api.triage.windows[].id` | | |
| `api.triage.windows[].object` | | What is in maintenance. |
| `api.triage.windows[].from` | | RFC 3339 time. |
| `api.triage.windows[].to` | | RFC 3339 time. |
| `api.triage.windows[].reason` | | |
| `api.triage.windows[].by` | | |
| `api.triage.windows[].at` | | |
| `api.triage.audit` | | Last changes, newest last (written by the api). |
| `api.triage.audit[].at` | | |
| `api.triage.audit[].user` | | |
| `api.triage.audit[].key` | | |
| `api.triage.audit[].what` | | |
| `api.team_store` | | Where triage marks and maintenance windows are kept since 2026-12: ConfigMaps `<release>-team-0` ... `-7` made by the api, or files ([docs/triage.md](triage.md)). `api.triage` is then only read once, by the move. |
| `api.team_store.dir` | `team/` next to `api.settings.file` | The files `team-0.json` ... `team-7.json` when there is no Settings ConfigMap (one node, dev, the demo). |
| `api.team_store.keep_days` | `30` | Ended maintenance windows, marks on setup-check findings that are gone, and audit lines are kept this long. |
| `api.team_store.idle_days` | `90` | Marks on root causes and source answer changes nobody touched this long are dropped (unless still snoozed). |
| `api.expiries` | | Licences and support contracts to warn about ([docs/expiry.md](expiry.md)). |
| `api.expiries[].name` | required | |
| `api.expiries[].kind` | | `licence`, `support`, `certificate` or `other`. |
| `api.expiries[].ends` | required | `YYYY-MM-DD`. |
| `api.expiries[].note` | | |
| `api.cluster_certs` | on | SANset's own certificates whose end the api reads hourly: k3s API server, cluster CA, kubelet, upgrade agent, vmauth (https), own HTTPS ([docs/expiry.md](expiry.md)). |
| `api.cluster_certs.off` | `false` | `true`: do not read them. |
| `api.cluster_certs.watch` | | More TLS endpoints to watch, e.g. the ingress in front of SANset. |
| `api.cluster_certs.watch[].name` | required | Shown in the list and the metric's `name` label. |
| `api.cluster_certs.watch[].address` | required | `host:port`. |
| `api.cluster_certs.demo` | `false` | Made-up certificates (demo builds only). |
| `api.golden_rules` | built-in rules | MDS config sections every switch must have alike ([docs/config-backup.md](config-backup.md)); overlay section `golden`. |
| `api.golden_rules[].name` | | |
| `api.golden_rules[].match` | | Top-level running-config line prefix, e.g. `ntp server`. |
| `api.golden_rules[].fabric` | both | `A`, `B` or empty. |
| `api.apps` | | No longer used (the Apps page was removed); still read so an old file loads. |
| `api.apps.rules` | | |
| `api.apps.rules[].kind` | | |
| `api.apps.rules[].match` | | |
| `api.apps.rules[].app` | | |
| `api.apps.rules[].owner` | | |
| `api.apps.tags` | | |
| `api.thresholds` | | What is slow or busy ([docs/diagnosis.md](diagnosis.md)). 0 or unset takes the default. |
| `api.thresholds.slow_ms` | 5 | Write latency floor for "slow", ms. |
| `api.thresholds.slow_ratio` | 2 | And at least this many times its 4-week normal. |
| `api.thresholds.port_warn` | 70 | MDS port, % of line rate. |
| `api.thresholds.port_bad` | 90 | |
| `api.thresholds.txwait_warn` | 1 | % of time at zero Tx credits. |
| `api.thresholds.txwait_bad` | 10 | |
| `api.thresholds.fe_busy_warn` | 50 | PowerMax FE port % busy. |
| `api.thresholds.fe_busy_bad` | 70 | |
| `api.thresholds.dir_busy_warn` | 60 | PowerMax FE director % busy. |
| `api.thresholds.dir_busy_bad` | 80 | |
| `api.thresholds.queue_warn` | 50 | FE director queue depth use, %. |
| `api.thresholds.queue_bad` | 80 | |
| `api.thresholds.io_limit_warn` | 5 | % of time over the host I/O limit. |
| `api.thresholds.io_limit_bad` | 25 | |
| `api.thresholds.iops_jump` | 1.8 | IOPS this many times normal = the workload grew. |
| `api.thresholds.anomaly_z` | 3 | Seasonal anomaly score ([docs/anomaly.md](anomaly.md)). |
| `api.thresholds.learn_days` | 14 | History before an object has a normal. |
| `api.thresholds.surge_tb` | 5 | Capacity surge: TB grown in 3 hours ([docs/capacity-surge.md](capacity-surge.md)). |
| `api.thresholds.surge_pct` | 3 | Or % of the pool's size in 3 hours. |
| `api.thresholds.pvc_full_pct` | 90 | OpenShift PVC full at. |
| `api.thresholds.pvc_empty_pct` | 5 | PVC "barely used" under this %... |
| `api.thresholds.pvc_empty_gib` | 200 | ...when at least this big. |
| `api.auth` | off | Sign-in with AD ([docs/signin.md](signin.md)). Empty `ldap_urls`: no sign-in (lab only). |
| `api.auth.ldap_urls` | | `ldaps://dc1.corp.local:636`, tried in order. `ldap://` needs `start_tls` or `allow_plain_ldap`. |
| `api.auth.gc_urls` | | Optional, for a forest with more than one domain: Global Catalog servers (`ldaps://dc1.corp.local:3269`, or `ldap://...:3268` with `start_tls`). A user not under `base_dn` (another domain's UPN, or `DOMAIN\user`) or a group in another domain is looked up there; membership is read from the user's token groups. Empty: one domain, unchanged. |
| `api.auth.tls_server_name` | | Name to check the DC certificate against when it is not the host in `ldap_urls`. Use it when the certificate has a SAN for a name but the URL uses an IP, or the certificate has only a common name (reissue it with a SAN, or set this to a SAN name). Verification stays on. |
| `api.auth.start_tls` | false | StartTLS on `ldap://` URLs. |
| `api.auth.ca_file` | required with TLS | CA of the DCs' certificates (the image has no CA roots). |
| `api.auth.insecure_skip_verify` | false | TLS without checking the DCs' certificate, instead of `ca_file`. |
| `api.auth.allow_plain_ldap` | false | `ldap://` without StartTLS: passwords in clear. |
| `api.auth.domain` | required | UPN suffix, e.g. `corp.local`. |
| `api.auth.base_dn` | from domain | e.g. `DC=corp,DC=local`. |
| `api.auth.group` | required (or `groups`) | AD group allowed in: name or full DN (nested groups count). |
| `api.auth.groups` | | More allowed groups (list, name or DN each). Any one of `group` and `groups` lets a person in; `group` may be left empty when `groups` is set. |
| `api.auth.admin_group` | | May change settings in the UI. Empty: nobody edits in the UI. |
| `api.auth.admin_groups` | | More admin groups (list). A member of any of `admin_group` and `admin_groups` is an admin. |
| `api.auth.netbios_domain` | read from AD | Short domain name (`CORP` in `CORP\jdoe`). A plain username binds as `CORP\jdoe`. Empty: `jdoe@domain` until the name is read from AD at the first sign-in on each api pod. |
| `api.auth.session_key_file` | **chart** (required) | Signs the session cookie; shared by all api replicas. |
| `api.auth.session_ttl` | `12h` | |
| `api.auth.max_failures` | 1 | Wrong passwords per username per api pod in 30 minutes. |
| `api.auth.max_failures_per_ip` | 20 | Per client address per api pod. |
| `api.auth.trusted_proxies` | none | IPs or CIDRs of the load balancer or ingress in front of the api. Only requests from them have X-Forwarded-For read for the client address (docs/signin.md). |
| `api.auth.allow_insecure_login` | false | Take passwords over plain HTTP (lab only). |
| `api.tls` | off | HTTPS on `listen`; both files or neither. |
| `api.tls.cert_file` | **chart** | PEM chain (`api.tls.secret` in the Helm values). |
| `api.tls.key_file` | **chart** | PEM key. |
| `api.mcp` | off | SANset as a read-only MCP server at `/mcp` ([docs/ai.md](ai.md)). |
| `api.mcp.tokens_file` | | `<client-name> <token>` per line. Empty: `/mcp` off. |
| `api.mcp.per_client` | 4 | Calls one client may run at once. |
| `api.ai` | off | Ask SANset through the site's model gateway ([docs/ai.md](ai.md)). |
| `api.ai.base_url` | | e.g. `https://ai-gateway.corp.local`. Empty: SANset's own answers only. |
| `api.ai.key_file` | | Optional key. |
| `api.ai.key_header` | `x-api-key` | Or `bearer`. |
| `api.ai.model` | `claude-opus-5-5` | The name your gateway knows. |
| `api.ai.ca_file` | | CA of the gateway. |
| `api.ai.insecure_skip_verify` | false | Lab only. |
| `api.ai.off` | false | Every model call off; SANset gives its own answers ([docs/ai-guardrails.md](ai-guardrails.md)). |
| `api.ai.disabled_features` | | Single features off: `ask`, `ask_tables`, `change_plan`, `alert_drafts`, `incident_titles`. |
| `api.ai.tokens_per_day` | 0 | Model tokens each API pod may spend in a site day, every feature; 0 = no cap ([docs/ai-duty.md](ai-duty.md)). |
| `api.ai.denied_tools` | | Tools the model may not call: groups `configs`, `brain`, `live`, `metrics`, `people`, `logs`, or tool names. |
| `api.ai.background` | | AI on duty: work the model does with nobody asking ([docs/ai-duty.md](ai-duty.md)). |
| `api.ai.background.off` | false | No background model calls (auto investigations, incident titles). |
| `api.ai.background.model` | | Model for background calls on the same gateway; empty = `api.ai.model`. |
| `api.ai.background.tokens_per_day` | 400000 | Background tokens a site day; -1 = no cap. |
| `api.ai.background.investigate` | crit | New incidents at this severity get an investigation within minutes: `crit`, `warn`, `off`. |
| `api.ai.background.per_hour` | 3 | Auto investigations an hour. |
| `api.ai.background.hours` | | `HH:MM-HH:MM` site time when background calls may run; empty = always. |
| `api.events` | off | Syslog events in VictoriaLogs ([docs/events.md](events.md)). |
| `api.events.url` | **chart** with `victorialogs.enabled` | e.g. `http://sanset-vlogs:9428`. Empty: events off. |
| `api.events.max_lines` | 20000 | Lines one read brings back. |
| `api.events.username` | | Basic auth. |
| `api.events.password_file` | | |
| `api.events.bearer_token_file` | | |
| `api.events.ca_file` | | |
| `api.events.insecure_skip_verify` | false | |
| `api.settings` | | The Settings screen ([docs/settings.md](settings.md)). |
| `api.settings.file` | `/etc/sanset/settings/settings.yaml` | The overlay as the pods see it; missing = no overlay. |
| `api.settings.configmap` | **chart** | Where the api saves changes. Empty: it writes `file` (one node, dev). |
| `api.settings.namespace` | the pod's | |
| `api.settings.editors` | `admins` | `admins`, `everyone` (labs without sign-in) or `nobody`. |
| `api.settings.secrets_dir` | `/etc/sanset/secrets` | Password and CA files set in the UI must be under it. |
| `api.upgrade` | | Upgrades from Settings > System ([docs/upgrades.md](upgrades.md)). |
| `api.upgrade.enabled` | **chart** | |
| `api.upgrade.agent_port` | 9440 | The node agent's port. |
| `api.upgrade.token_file` | `/etc/sanset/upgrade/token` | |
| `api.upgrade.ca_file` | `/etc/sanset/upgrade/ca.crt` | CA of the agents' certificates. |
| `api.upgrade.status_configmap` | **chart** | Empty: status is asked of the agent. |
| `api.upgrade.namespace` | the pod's | |
| `api.upgrade.host_ip_env` | `HOST_IP` | Variable holding this node's IP. |
| `api.upgrade.demo` | false | Made-up upgrades (demos only). |
| `api.advisories` | | Signed advisory pack ([docs/advisories.md](advisories.md)). |
| `api.advisories.keys_file` | `/etc/sanset/release.pub` (**chart**: `/etc/sanset/advisory-keys/release.pub`) | Trusted signing keys. |
| `api.advisories.configmap` | **chart** | Empty: the api writes `file`. |
| `api.advisories.namespace` | the pod's | |
| `api.advisories.file` | `/data/api/advisories.json` | |
| `api.advisories.demo` | false | Sample pack (demos only). |
| `api.interop` | | Interop (HCL) pack and imports ([docs/interop.md](interop.md)); signed by the `api.advisories.keys_file` keys. Sample pack when `api.advisories.demo` is on. |
| `api.interop.configmap` | **chart** | Empty: the api writes `file`. |
| `api.interop.namespace` | the pod's | |
| `api.interop.file` | `/data/api/interop.json` | |
| `api.incidents` | on | Incidents ([docs/incidents.md](incidents.md)). |
| `api.incidents.disabled` | false | No incidents page, series or webhook. |
| `api.incidents.configmap` | **chart** | History shared by the replicas. Empty: `file`. |
| `api.incidents.namespace` | the pod's | |
| `api.incidents.file` | `<snapshot_dir>/incidents.state` | |
| `api.incidents.webhook_token_file` | **chart** from `api.incidents.webhookTokenKey` | Grafana webhook token(s). Empty: webhook off. |
| `api.memory` | on | Past incidents, notes on objects and runbook drafts ([docs/memory.md](memory.md)). |
| `api.memory.disabled` | false | No records, notes or "Seen before". |
| `api.memory.configmap` | **chart** | Shared by the api replicas. Empty: `file`. |
| `api.memory.namespace` | the pod's | |
| `api.memory.file` | `<snapshot_dir>/memory.state` | |
| `api.investigations` | on | The investigation agent ([docs/investigations.md](investigations.md)). |
| `api.investigations.disabled` | false | No investigations page, Ask "investigate ..." or MCP tool. |
| `api.investigations.file` | `<snapshot_dir>/investigations.state` | Used without the incidents ConfigMap; with it, its `investigations` key. |
| `api.investigations.daily_at` | empty (off) | `"07:00"` (site time): investigate the top open incidents each day. |
| `api.investigations.daily_top` | 3 | How many incidents the daily run takes. |
| `api.tuner` | | Rule tuner: threshold proposals from the team's verdicts ([docs/rule-tuner.md](rule-tuner.md)). |
| `api.tuner.disabled` | false | true: no Tune rules page answers, no MCP `rule_tuning`. |
| `api.tuner.min_verdicts` | 5 | Firings with a verdict (noise or real) a rule needs before anything is proposed. |
| `api.tuner.min_confirmed` | 1 | Confirmed real cases a rule needs; a proposal must still catch every one. |
| `api.tuner.days` | 30 | Days of history replayed (1 to 30). |
| `api.tuner.decisions` | | Accepted and rejected proposals. Written by the Tune rules page into the overlay (section `tuner`). |
| `api.tuner.decisions[].rule` | | Threshold key, e.g. `dir_busy_bad`. |
| `api.tuner.decisions[].from` | | The threshold when it was proposed. |
| `api.tuner.decisions[].value` | | The proposed threshold. |
| `api.tuner.decisions[].action` | | `accepted` or `rejected`. |
| `api.tuner.decisions[].by` | | Who (written by the page). |
| `api.tuner.decisions[].at` | | When, RFC 3339. |
| `api.tuner.decisions[].note` | | Optional reason. |
| `api.defchange` | | "Definition changed" markers: a source upgrade that changes how a number is computed ([docs/definition-changes.md](definition-changes.md)). |
| `api.defchange.disabled` | false | true: no markers; every baseline sees the raw numbers. |
| `api.defchange.window_hours` | 2 | Hours each side of an upgrade compared (median before vs after; 15 minutes right at the upgrade are left out). |
| `api.defchange.min_step_pct` | 15 | Smallest step marked, in % of the level before (it must also be 4 noise widths). |
| `api.defchange.driver_tol_pct` | 25 | IOPS and MB/s count as unchanged when they moved less than this %. |
| `api.defchange.known` | | Extra rows for the known-changes table (added to the rows in code). |
| `api.defchange.known[].vendor` | | `ontap`, `powermax`, `powerflex`, `mds`, `esxi`, `unisphere`, `vcenter`, `aria` or `harvest`. |
| `api.defchange.known[].scope` | per vendor | `object`: each ONTAP node or ESXi host at its own upgrade; `system`: an ONTAP cluster when its last node is done (effective cluster version), an array, a switch, a source. Empty: `esxi` per host, every other vendor `system`. |
| `api.defchange.known[].version` | | First version with the new definition; an upgrade from below it to it or later matches. |
| `api.defchange.known[].family` | | `latency`, `capacity` or `workload`. |
| `api.defchange.known[].metric` | | What changed, in words. |
| `api.defchange.known[].note` | | Shown with the marker. |
| `api.defchange.known[].link` | | The vendor's release note (shown as text; SANset fetches nothing). |
| `api.defchange.dismissed` | | Markers an admin said were real. Written by the What changed page into the overlay (section `defchange_dismissed`). |
| `api.defchange.dismissed[].id` | | Marker id: platform, system, family, from and to version joined by a bar. |
| `api.defchange.dismissed[].by` | | Who (written by the page). |
| `api.defchange.dismissed[].at` | | When, RFC 3339. |
| `api.defchange.dismissed[].note` | | Optional reason. |
| `api.decommission` | | Array decommission check ([docs/decommission.md](decommission.md)). |
| `api.decommission.idle_days` | 30 | Days every device of the array must have had no I/O before the array is called empty (at most 90). |
| `api.decommission.idle_iops` | 1 | Under this many IOPS at every sample counts as no I/O. |
| `api.optics_forecast` | | Optics trend forecast ([docs/optics.md](optics.md), Forecast). |
| `api.optics_forecast.days` | 30 | Days of Rx/Tx power and temperature fitted per port (at most 90). |
| `api.optics_forecast.min_days` | 14 | History a port needs before it is judged. |
| `api.optics_forecast.min_drop_db` | 0.5 | The fitted line must fall at least this much over the history, dB. |
| `api.optics_forecast.horizon_days` | 60 | Flag only a crossing of the optic's level within this many days. |
| `api.ticket` | | "Copy as ticket" on incidents, checks, VM verdicts and investigations ([docs/tickets.md](tickets.md)); also Settings > Tickets (overlay section `ticket`). SANset calls no ticket system. |
| `api.ticket.title` | `[SANset] {severity}: {title}` | Ticket title template with `{placeholders}`. |
| `api.ticket.template` | built in | Ticket body template with `{placeholders}` (what, where, since, evidence, links, next step). |
| `api.ticket.base_url` | the browser's address | Start of the links back to SANset in a ticket, e.g. `https://sanset.example.local`. |
| `api.optics_forecast.error_growth` | 2 | Port errors: this week at least this many times last week... |
| `api.optics_forecast.min_errors` | 100 | ...and at least this many errors this week. |
| `api.slow_drain` | | Slow-drain protection coverage ([docs/slow-drain-protection.md](slow-drain-protection.md)). |
| `api.slow_drain.min_windows` | 4 | A repeat offender: at least this many slow-drain 15-minute windows or credit losses in 30 days... |
| `api.slow_drain.min_days` | 2 | ...on at least this many different days. |
| `api.slow_drain.host_fpin` | | Site rows for HBA driver FPIN support, tried before the built-in table (first match wins). |
| `api.slow_drain.host_fpin[].driver` | | ESXi driver name: `nfnic`, `lpfc`, `qlnativefc`. |
| `api.slow_drain.host_fpin[].min_version` | | Lowest driver version the row covers (empty: any). |
| `api.slow_drain.host_fpin[].min_esxi` | | Lowest ESXi release the row covers, e.g. `8.0U3e` (empty: any). |
| `api.slow_drain.host_fpin[].verdict` | yes | `yes` (acts on FPIN) or `no`. |
| `api.slow_drain.host_fpin[].note` | | Where the fact comes from, shown on the page. |
| `api.metrics_db` | **chart** | The metrics database as deployed, shown on Settings > Metrics database. Written by the chart; not set by hand. |
| `api.metrics_db.mode` | | `builtin` or `external`. |
| `api.metrics_db.replicas` | | |
| `api.metrics_db.retention` | | |
| `api.metrics_db.dedup` | | |
| `api.metrics_db.min_free_disk` | | |
| `api.metrics_db.disk_size` | | |
| `api.metrics_db.storage_class` | | |
| `api.metrics_db.write_urls` | | |
| `api.metrics_db.read_url` | | |
| `api.metrics_db.username` | | |
| `api.metrics_db.password_key` | | |
| `api.metrics_db.bearer_token_key` | | |
| `api.metrics_db.ca_file` | | |
| `api.metrics_db.insecure_skip_verify` | | |
| `api.metrics_db.release` | | |
| `api.metrics_db.namespace` | | |

## collector (`sanset collector`)

| Key | Default | What |
|---|---|---|
| `collector.listen` | `:8080` | `/metrics`, `/healthz`, `/topology.db`. |
| `collector.vmagent_url` | **chart** | Where samples go, e.g. `http://vmagent:8429/api/v1/import/prometheus`. |
| `collector.vmauth_url` | **chart** | Reads for the gap checker and refill. Empty: no gap checker. |
| `collector.metrics` | | Credentials and CA for `vmauth_url`, as `api.metrics`. |
| `collector.fine_write_urls` | **chart** | Import URLs of the 20 s store's copies; vcenter sources write their VMs' 20 s samples there. Empty: off. |
| `collector.metrics.username` | | |
| `collector.metrics.password_file` | | |
| `collector.metrics.bearer_token_file` | | |
| `collector.metrics.ca_file` | | |
| `collector.metrics.insecure_skip_verify` | false | |
| `collector.kuparashit_dir` | `<inventory_dir>/kuparashit` with a kuparashit source (**chart**: `/kuparashit`) | Folder of kuparashit exports, one JSON per vCenter. |
| `collector.topology_path` | `/data/topology.db` | |
| `collector.inventory_dir` | `<topology dir>/inventory` | Saved switch, PowerFlex, OpenShift and UCS inventories. |
| `collector.lease_name` | `sanset-collector` (**chart**: `<release>-collector`) | Kubernetes Lease for leader election. |
| `collector.peer_service` | **chart** | Headless Service; standbys proxy `/topology.db` to the leader through it. |
| `collector.election` | true inside Kubernetes | `false` outside Kubernetes (one collector). |
| `collector.refill_max` | `24h` | How far back a missed window is refilled ([docs/gaps.md](gaps.md)). |
| `collector.drift_every` | `1h` | How often one cycle per source is sampled for answer changes ([docs/drift.md](drift.md)); also how often each kind of call is checked for expected fields ([docs/field-checks.md](field-checks.md)). |
| `collector.reemit` | `5m` | Last-value re-emit interval. |
| `collector.topology_gap` | `5m` | Least time between two topology rebuilds after the first. |
| `collector.topology_warmup` | `6m` | A new leader with a topology on disk waits this long before its first build. |
| `collector.min_queue_depth` | 32 | ESXi device queue depth below which `mp_queue_depth` flags a LUN ([docs/multipath.md](multipath.md)). |
| `collector.port_monitor` | | MDS port-monitor policy audit ([docs/port-monitor.md](port-monitor.md)). Read at each topology build. |
| `collector.port_monitor.slowport_ms` | 1 | Slowport-monitor delay expected on core and edge ports, ms (Cisco: 1). |
| `collector.port_monitor.reference` | Cisco sample policies | Replaces the reference values of single counters, per port type. |
| `collector.port_monitor.reference[].type` | | `edge` or `core`. |
| `collector.port_monitor.reference[].counter` | | Counter name as in the config, e.g. `txwait`. |
| `collector.port_monitor.reference[].poll` | | Poll interval, seconds. |
| `collector.port_monitor.reference[].mode` | | `delta` or `absolute`. |
| `collector.port_monitor.reference[].rising` | | Rising threshold. |
| `collector.port_monitor.reference[].falling` | | Falling threshold. |
| `collector.port_monitor.reference[].event` | | Event level of both thresholds. |
| `collector.port_monitor.reference[].off` | false | The reference does not monitor this counter. |
| `collector.vsphere` | | Datastore space and ESXi config-max checks ([docs/vsphere-facts.md](vsphere-facts.md)). Read at each topology build. |
| `collector.vsphere.ds_warn_pct` | 85 | Datastore used % (as vSphere sees it) that `ds_filling` warns at. |
| `collector.vsphere.ds_crit_pct` | 95 | Datastore used % that `ds_full` flags as critical. |
| `collector.vsphere.overcommit_pct` | 150 | Provisioned / capacity % above which `ds_overcommit` flags a thin overcommitted datastore. |
| `collector.vsphere.esx_max_luns` | 0 | LUNs per ESXi host maximum for every release; 0 = by release (1,024 on 7.0 and 8.0). |
| `collector.vsphere.esx_max_paths` | 0 | Paths per ESXi host maximum for every release; 0 = by release (4,096 on 7.0 and 8.0). |
| `collector.fingerprints` | | Workload fingerprints job ([docs/fingerprints.md](fingerprints.md)). |
| `collector.fingerprints.off` | false | Stop the fingerprints job (no reads, no state). |
| `collector.fingerprints.kinds` | all | Kinds fingerprinted: `sg`, `pflex`, `ontap`, `vm`, `dev`. |
| `collector.fingerprints.min_iops` | 20 | Objects under this IOPS and `min_mbps`, now and normally, are not judged. |
| `collector.fingerprints.min_mbps` | 1 | Throughput floor, with `min_iops`. |
| `collector.fingerprints.z_enter` | 4 | Distance (z) at which an object counts as changed. |
| `collector.fingerprints.z_exit` | 2.5 | A changed object stays changed while its distance is over this (hysteresis). |
| `collector.fingerprints.arl_days` | 180 | CUSUM run length without a false alarm, per stream, in days (sets its threshold). |
| `collector.telemetry` | | OTLP/HTTP receiver for PowerMax 10.5 metric streams ([docs/powermax-telemetry.md](powermax-telemetry.md)). Restart to change. |
| `collector.telemetry.listen` | empty (off) | Receiver address, e.g. `:4318`. **chart**: set by `telemetry.enabled`. |
| `collector.telemetry.token_file` | | Bearer token the arrays send (a key of a Secret). Required with `listen`. |
| `collector.telemetry.no_token` | false | Accept pushes without a token (lab only). |
| `collector.telemetry.tls_cert_file` | | Serve HTTPS with this certificate (PEM). Empty: plain HTTP. |
| `collector.telemetry.tls_key_file` | | Its key. |
| `collector.telemetry.max_body_mb` | 64 | Largest request after gunzip. |
| `collector.telemetry.array_attribute` | | The attribute naming the array when none of the usual names is sent. |

## sources

One entry per system read. Common keys first, then the per-type blocks.

| Key | Default | What |
|---|---|---|
| `sources[].name` | required | Unique; the `instance` label. Spaces, Hebrew, dots and capitals are fine; no space at the start or end, no line breaks, and two names that differ only by `/` or `\` (`dc1/pmax`, `dc1_pmax`) are refused (same saved file). |
| `sources[].type` | required | `aria`, `unisphere`, `mds`, `powerflex`, `openshift`, `ucs`, `kuparashit` or `vast`. |
| `sources[].type: ontap-rest` | | One NetApp ONTAP cluster read directly over REST, instead of or as well as Harvest (docs/vendor/ontap-rest.md). |
| `sources[].url` | required | `https://host[:port]`, no path. IPv6 in brackets (`https://[fd00::10]:8443`). No `user:password@`, no `?query`, no spaces; a bad port is named at load. |
| `sources[].disabled` | false | Paused (kept, shown as paused). |
| `sources[].site` | "" | The data center its objects are in: a `sites[].name` (docs/sites.md). |
| `sources[].username` | required except openshift, kuparashit | A read-only or monitor account. |
| `sources[].password_file` | one of the two | Mounted Secret, e.g. `/etc/sanset/secrets/aria-1`. For openshift: the service account token. |
| `sources[].password_env` | one of the two | Environment variable name instead. |
| `sources[].auth_source` | local | Aria only: LDAP/AD source name. |
| `sources[].token_file` | kuparashit: one of token or password | kuparashit API token file. |
| `sources[].token_env` | | kuparashit API token variable. |
| `sources[].ca_file` | | CA of the source's certificate. |
| `sources[].tls_server_name` | the URL's host | Name to check the certificate against when `url` is an IP. |
| `sources[].insecure_skip_verify` | false | Lab only. |
| `sources[].tls_legacy` | false | Also allow TLS 1.0/1.1 and RSA-key-exchange/CBC ciphers, for old gear that offers nothing newer (docs/tls.md). |
| `sources[].interval` | `5m` (kuparashit `1h`) | Metric cycle; at least 30s. Deadline is 60% of it. |
| `sources[].budget` | per type | Load cap on the source ([docs/source-load.md](source-load.md)). |
| `sources[].budget.max_sessions` | 1 (aria 2) | Concurrent requests. |
| `sources[].budget.max_calls_per_second` | aria 5, unisphere 10, mds 1, ucs 2, kuparashit 1, powerflex 5, openshift 5, vast 4 | |
| `sources[].budget.retries` | 3 | On 429, 5xx and network errors; `0` = none. |
| `sources[].aria` | | Aria / VCF Operations ([docs/sources.md](sources.md)). |
| `sources[].aria.batch_size` | 1000 | Resource IDs per stats query. |
| `sources[].aria.page_size` | 5000 | Resources per list page. |
| `sources[].aria.resource_kind` | `VirtualMachine` | |
| `sources[].aria.stat_keys` | 10 built-in keys | Latency avg and peak, IOPS, throughput, OIO, CPU ready. |
| `sources[].aria.hosts` | true | Also read each ESXi host's paths (total, active, policy, HBA WWPNs; hourly) and its HBA and per-LUN latency (every cycle). docs/sources.md, "ESXi hosts from Aria". |
| `sources[].aria.host_luns` | 16 | Per-LUN DAVG/KAVG series kept per host (LUNs its VMs use first); -1 = none. |
| `sources[].aria.vcenters` | automatic | Map of Aria adapter (VCURL, host, name or UUID) to kuparashit vCenter name. |
| `sources[].vcenter` | | vCenter read directly ([docs/vcenter.md](vcenter.md)). Only `url`, `username`, the password and `ca_file` are needed; everything below is a hidden override. |
| `sources[].vcenter.name` | automatic | The vCenter's name in SANset (default: the kuparashit name of the same vCenter, else its FQDN). |
| `sources[].vcenter.host_luns` | 8 | Per-LUN DAVG/KAVG/QAVG series per host (the LUNs its VMs use most first); -1 = none. |
| `sources[].vcenter.path_luns` | 0 | LUNs per host whose per-path I/O is read every cycle (0 = none; path state is always read). The pages read per-path I/O live on demand either way; storing it costs about 81,000 series per LUN per host at site scale (docs/vcenter.md). |
| `sources[].vcenter.concurrency` | 1 | QueryPerf calls at once (one: never two SANset queries in vCenter at the same moment). |
| `sources[].vcenter.max_entities` | 250 | VMs or hosts per QueryPerf call. |
| `sources[].vcenter.max_query_metrics` | 4000 | Metric ids per real-time QueryPerf call. vCenter's vpxd.stats.maxQueryMetrics limits historical queries only; if vCenter refuses a batch for its size anyway, SANset drops to that limit (256 when unreadable, 1,024 when unlimited) and then halves. |
| `sources[].vcenter.per_disk` | false | Per-virtual-disk series for VMs with more than one disk (the VM page's chart shows the VM's 20 s numbers without them). |
| `sources[].vcenter.export_every` | 15m | Shortest time between two writes of a changed inventory file. |
| `sources[].vcenter.full_every` | 168h | Full inventory re-read, a weekly safety net (every change is read every cycle). |
| `sources[].vcenter.events` | true | Read VM reconfigure and vMotion events (one `QueryEvents` per cycle, docs/vcenter.md "Events"); `false` turns it off for this vCenter. |
| `sources[].unisphere` | | Unisphere for PowerMax. |
| `sources[].unisphere.arrays` | every local array | |
| `sources[].unisphere.categories` | `StorageGroup, FEPort, SRP, FEDirector` | |
| `sources[].unisphere.device_metrics` | `false` | Per-device latency and IOPS every 5 min in ranged calls (docs/per-lun.md). Turn on after `sanset probe` says OK. |
| `sources[].unisphere.device_range` | `1000` | Devices per ranged call. |
| `sources[].unisphere.bulk_perf` | `auto` | Unisphere 10.5 bulk performance read: every category (and the devices) of an array in one call. `auto` when the server reports 10.5+ and answers it, `on` on any version, `off` never. Falls back per call (docs/powermax-105.md). |
| `sources[].unisphere.fpin` | `auto` | Read the FPIN notices the arrays logged from the 10.5 REST API (one call per array per 5 min). `auto` on 10.5+, `on` on any version, `off` never (docs/powermax-105.md). |
| `sources[].unisphere.perf_source` | `poll` | Where performance numbers come from: `poll` (REST), `telemetry` (the array's OpenTelemetry stream; REST when it stops for 2 intervals) or `auto` (stream where a 10.5+ array sends one). Arrays below 10.5 always poll. Hot-reload; Settings > Sources (docs/powermax-telemetry.md). |
| `sources[].unisphere.perf_source_arrays` | | Per array override: serial -> `poll`, `telemetry` or `auto`. |
| `sources[].mds` | | One source per MDS switch ([docs/mds.md](mds.md)). |
| `sources[].mds.fabric` | | `A` or `B`; empty for a switch that carries both fabrics as VSANs. |
| `sources[].mds.vsan_fabrics` | detected | A switch with both fabrics: VSAN -> `A`/`B`, e.g. `{10: A, 20: B}`. Empty = found from the UCS FI side, the same VSAN on other switches, the VSAN name (docs/vsan-fabrics.md). |
| `sources[].mds.counter_commands` | `show interface`, `show interface counters detailed` | Plain `show` commands only. |
| `sources[].mds.zones` | true | Read the active zoneset hourly (one switch per fabric is enough). |
| `sources[].mds.optics` | true | SFP readings hourly. |
| `sources[].mds.health` | true | Switch health checks ([docs/switch-health.md](switch-health.md)). |
| `sources[].mds.health_every` | `6h` (at least `1h`) | |
| `sources[].mds.answer_timeout` | `150s` | How long one NX-API call may take to start answering. A joined call that times out is split, one command per call, for that switch from then on. |
| `sources[].mds.config_backup` | true | Daily running-config copy ([docs/config-backup.md](config-backup.md)). |
| `sources[].mds.itl` | | Per initiator-target-LUN SAN Analytics read: per-path latency ([docs/path-latency.md](path-latency.md)). |
| `sources[].mds.itl.enabled` | true | Read ITL rows where the switch has SAN Analytics. |
| `sources[].mds.itl.every` | `15m` (at least `5m`) | How often the ITL rows are read. |
| `sources[].mds.itl.top_n` | 50 (at most 500) | ITLs per switch kept as their own series, slowest first. |
| `sources[].mds.itl.max_rows` | 100000 (at least 1000) | ITL rows read per switch per round; more is reported as partial. |
| `sources[].mds.itl.side` | `auto` | `auto` (initiator view, then target view when it has no rows), `initiator` or `target`. |
| `sources[].ucs` | | UCS Central or Manager ([docs/ucs.md](ucs.md)). |
| `sources[].ucs.mode` | `central` | Or `manager` (one source per domain). |
| `sources[].ucs.endpoint` | `/xmlIM/central-mgr` (manager: `/nuova`) | |
| `sources[].ucs.server_ports` | `true` | The blade side of each path: FI server ports, IOM ports, VIC vHBA counters (2 calls an hour, 3 per 5 min where the source keeps counters; docs/ucs.md). `false` skips them. |
| `sources[].kuparashit` | | kuparashit HTTP API ([docs/kuparashit.md](kuparashit.md)). |
| `sources[].kuparashit.token_header` | `Authorization` | |
| `sources[].kuparashit.token_prefix` | `Bearer ` with Authorization, else none | `""` = no prefix. |
| `sources[].kuparashit.esx_path` | `/esx` | May carry a query. |
| `sources[].kuparashit.vms_path` | `/vm` | |
| `sources[].kuparashit.ds_path` | `/ds` | |
| `sources[].ontap` | | `ontap-rest` only: one NetApp ONTAP cluster read over REST ([docs/vendor/ontap-rest.md](vendor/ontap-rest.md)). Budget default 1 session, 4 calls/s. |
| `sources[].ontap.kind` | `auto` | What the address is: found on its own (`auto`): `ontap` (a cluster), `aiqum` (Active IQ Unified Manager / OCUM: every cluster it manages, through its API gateway), `console` (NetApp Console agent: volumes and space only) or `harvest` (a Harvest exporter's `/metrics`). Set only to skip the detection. `type: netapp` is the same type as `ontap-rest`. |
| `sources[].ontap.prefer` | `direct` | Kept for old configs; since 1.1.5 Harvest always wins what it has. When Harvest also reports this cluster, the direct source only fills the kinds Harvest lacks (numbers, events, inventory, paths) and, in the topology, the LUN serials, LUN maps and FC LIFs Harvest has none of. It does not even read numbers or events Harvest already has. |
| `sources[].ontap.inventory_every` | `1h` | Full inventory read (at least `5m`); a count check every 15 min reads it early when LUNs, volumes or maps came or went. |
| `sources[].ontap.max_records` | `1000` | Records per page. |
| `sources[].ontap.qos_detail` | `true` | Read where ONTAP spends the time per volume (delay centers). |
| `sources[].ontap.ems` | `true` | Read storage EMS events. |
| `sources[].openshift` | | OpenShift PVC fullness ([docs/openshift.md](openshift.md)). |
| `sources[].openshift.thanos_url` | | Thanos querier. Empty: no PVC fullness. |
| `sources[].openshift.thanos_token_file` | the source's token | cluster-monitoring-view token. |
| `sources[].openshift.thanos_token_env` | | |
| `sources[].openshift.thanos_ca_file` | the source's `ca_file` | CA of the querier route (the ingress CA; the API server CA does not sign it). |
| `sources[].openshift.thanos_selector` | | Label matchers for a Thanos that answers for several clusters (ACM observability), e.g. `cluster="ocp-prod-01"`. Without it such an answer is refused. |
| `sources[].openshift.oauth_url` | found at `/.well-known/oauth-authorization-server` | OpenShift with `username` set: the OAuth server's authorize URL, for a cluster whose well-known document cannot be read. |
| `sources[].openshift.oauth_ca_file` | the source's `ca_file` | OpenShift with `username` set: CA of the OAuth route when it is the ingress CA, not the API server's. |

## metrics (Settings > Metrics database)

External VictoriaMetrics and Harvest, live without helm ([docs/settings.md](settings.md)). `*_key` names a key of
the mounted credentials Secret, never the secret itself.

| Key | Default | What |
|---|---|---|
| `metrics.url` | built-in | An external VictoriaMetrics; the api reads it and the collector also writes to it. |
| `metrics.write_url` | same host as `url` | Only when vminsert is on another host or port than vmselect (no vmauth): `http://vminsert:8480`; the tenant comes from `url`. |
| `metrics.username` | | |
| `metrics.password_key` | | |
| `metrics.bearer_token_key` | | |
| `metrics.ca_file` | | Under `/etc/sanset/ca` or the secrets folder. |
| `metrics.insecure_skip_verify` | false | |
| `metrics.harvest` | **chart** | Where Harvest's NetApp metrics are ([docs/deploy.md](deploy.md)). |
| `metrics.harvest.url` | | Query API of the database Harvest writes to (read only). |
| `metrics.harvest.exporters` | | Or `host:port` of Harvest exporters to scrape (up to 64). |
| `metrics.harvest.same_db` | false | Harvest writes into SANset's own database. |
| `metrics.harvest.username` | | |
| `metrics.harvest.password_key` | | |
| `metrics.harvest.bearer_token_key` | | |
| `metrics.harvest.ca_file` | | |
| `metrics.harvest.insecure_skip_verify` | false | |

## sites (data centers)

[docs/sites.md](sites.md). Empty: no sites (no site picker).

| Key | Default | What it does |
| --- | --- | --- |
| `sites[].name` | required | The site's name, as pages show it; the list order is the order pages use. |
| `sites[].match` | [] | Globs (any case) on object names: vCenter, PowerMax array id, ONTAP cluster, PowerFlex system, MDS switch, OpenShift cluster, UCS domain. First match wins, before the source's `site`. |

## netapp_exclude (Settings > NetApp)

NetApp clusters and SVMs from Harvest that SANset leaves out everywhere (docs/netapp-exclude.md).

| Key | Default | Meaning |
|---|---|---|
| `netapp_exclude[].cluster` | required | The cluster's name as Harvest's `cluster` label has it. |
| `netapp_exclude[].svm` | "" | One SVM of that cluster; empty leaves out the whole cluster. |

## brain (the storage team's Claude Code brain in GitLab)

[docs/brain.md](brain.md). Empty `gitlab_url`: off.

| Key | Default | What |
|---|---|---|
| `brain.gitlab_url` | | e.g. `https://gitlab.corp.local`. |
| `brain.project` | | `group/name` or the numeric id. |
| `brain.ref` | `main` | Branch or tag. |
| `brain.plugin` | the folder with `.claude-plugin/plugin.json` | |
| `brain.docs` | every Markdown file outside skills/agents | Folders to keep, e.g. `[knowledge, rules]`. |
| `brain.token_file` | `/etc/sanset/brain/gitlab-token` | Read-only GitLab token. |
| `brain.token_header` | `private-token` | Or `bearer`. |
| `brain.ca_file` | | The site CA, for GitLab and the brain's MCP servers. |
| `brain.insecure_skip_verify` | false | |
| `brain.every` | `15m` (at least `5m`) | How often to ask GitLab for a new commit. |
| `brain.ask` | true | Ask SANset may use the brain. |
| `brain.servers` | | Per MCP server in the brain's `.mcp.json`. |
| `brain.servers[].name` | | |
| `brain.servers[].disabled` | false | |
| `brain.servers[].calls_per_minute` | 30 | Whole SANset. |
| `brain.servers[].max_concurrent` | 2 | Per api replica. |
| `brain.servers[].deny` | | Tool names to hide; `*` wildcard. |
| `brain.live` | the brain's own servers | "Check live" buttons. |
| `brain.live[].on` | | `sg`, `array_port`, `switch_port` or `wwpn`. |
| `brain.live[].server` | | |
| `brain.live[].tool` | | |
| `brain.live[].args` | | Values may hold `{name}`, `{array}`, `{director}`, `{port}`, `{switch}`, `{interface}`, `{wwpn}`. |
| `brain.demo` | false | Built-in sample brain (demos only). |

## game_lab (Settings > Game lab)

Game days lab mode ([docs/gamedays.md](gamedays.md), "Lab mode"): the only place SANset may change a system,
and only a lab system listed here, with its own lab-only account. Off by default. The collectors never read it.
Settings > Game lab can change all of it (lab systems saved there replace this list; their password files must be under the secrets folder).

| Key | Default | What |
|---|---|---|
| `game_lab.enabled` | false | Lab mode on. |
| `game_lab.auto_undo_minutes` | 60 (5 to 240) | A game's changes are undone by themselves this long after the first one. |
| `game_lab.systems` | | The lab systems a game may change. |
| `game_lab.systems[].name` | required | The ONTAP cluster, MDS switch or vCenter name SANset shows. The player types it to confirm. |
| `game_lab.systems[].type` | required | `ontap`, `mds` or `vcenter`. |
| `game_lab.systems[].url` | required | `https://host[:port]`. |
| `game_lab.systems[].username` | required | A lab-only account. Never a source's account on the same host. |
| `game_lab.systems[].password_file` | | One of these two; never a source's file or variable. |
| `game_lab.systems[].password_env` | | |
| `game_lab.systems[].ca_file` | | The lab CA. |
| `game_lab.systems[].tls_server_name` | | |
| `game_lab.systems[].insecure_skip_verify` | false | |

## Environment (logs)

`SANSET_LOG_FORMAT` (`json`|`text`) and `SANSET_LOG_LEVEL` (`debug`|`info`|`warn`|`error`) are read by every
`sanset` mode; Helm `global.logFormat` and `global.logLevel` set them ([docs/logging.md](logging.md)).
