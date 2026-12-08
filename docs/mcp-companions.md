# Read-only MCP companions for the brain

SANset answers the joined-up questions (path, diagnosis, impact, capacity).
For the raw layer underneath, the team's brain can add five open-source MCP
servers. They run in the brain's namespace, not in SANset, and each is set up
read only. All five are optional; none is enabled by default.

`deploy/brain/companions/mcp.json` is a fragment for the team's `.mcp.json`
with all five. Its `HOST` and `TOKEN` placeholders keep them off: the brain
cannot reach them and SANset does not use them (docs/brain.md) until you fill
them in.

| Server | Reads | Write tools | Client auth | Outbound to switch off |
| --- | --- | --- | --- | --- |
| VictoriaMetrics MCP | SANset's metrics through vmauth | none by default | `MCP_AUTH_TOKEN` | none known; docs are built in |
| Grafana MCP | the site's Grafana | removed by `--disable-write` | `MCP_GRAFANA_SERVER_TOKEN` | **usage stats are on by default**: `--usage-stats=disabled` |
| kubernetes-mcp-server | OpenShift / k3s objects, events, logs | removed by `read_only = true` | none (OAuth only): NetworkPolicy | OTel only if an endpoint is set |
| ONTAP MCP | ONTAP REST, live | removed by `--read-only` | OAuth (`McpAuth`) or none: NetworkPolicy | not documented: check `start --help` |
| Harvest MCP | Harvest's time-series DB | rule-file tools only when `HARVEST_RULES_PATH` is set | none: NetworkPolicy | none in the source |

Images: mirror each into the internal registry (`ghcr.io/victoriametrics/mcp-victoriametrics`,
`grafana/mcp-grafana`, `ghcr.io/netapp/ontap-mcp`, `ghcr.io/netapp/harvest-mcp`; kubernetes-mcp-server: the
image its Helm chart's `values.yaml` names, unverified here) and pin a tag. Flags below were checked against each project's README
or source on 2026-12-08; check them again against the tag you mirror (`--help`).

## VictoriaMetrics MCP (github.com/VictoriaMetrics-Community/mcp-victoriametrics)

Point it at SANset's vmauth. vmauth routes only query paths (`/api/v1/query`, `query_range`, `series`,
`labels`, `label/*/values`, `metadata`, `status/*`, `export`); writes are not routed, so this server
cannot change stored data. vmauth in the chart takes no token: if the site puts auth in front, set
`VM_INSTANCE_BEARER_TOKEN`.

```yaml
env:
  - {name: VM_INSTANCE_ENTRYPOINT, value: "http://<release>-vmauth.<sanset-namespace>.svc:8427"}
  - {name: VM_INSTANCE_TYPE, value: single}
  - {name: MCP_SERVER_MODE, value: http}          # Streamable HTTP at /mcp
  - {name: MCP_LISTEN_ADDR, value: ":8080"}
  - {name: MCP_AUTH_TOKEN, valueFrom: {secretKeyRef: {name: brain-mcp, key: victoriametrics-token}}}
  # Setting this replaces the default list, so keep the defaults. alerts and rules: vmauth does not
  # route /api/v1/alerts or /api/v1/rules. Add documentation to save memory (it loads an embedded index).
  - {name: MCP_DISABLED_TOOLS, value: "export,flags,metric_relabel_debug,downsampling_filters_debug,retention_filters_debug,test_rules,alerts,rules"}
  # - {name: VM_INSTANCE_BEARER_TOKEN, valueFrom: ...}   # only with auth in front of vmauth
  # - {name: VM_INSTANCE_CA_CERT_FILE, value: /etc/ca/corp-ca.pem}   # for https
```

`.mcp.json`: `"victoriametrics": {"type": "http", "url": "http://victoriametrics-mcp.brain.svc:8080/mcp", "headers": {"Authorization": "Bearer <token>"}}`.

The `documentation` tool searches docs built into the image: no internet needed. Unverified: whether
`explain_query` and `prettify_query` reach vmauth paths it routes (they may answer "not found").

SANset's own `query_metrics` tool already runs whitelisted MetricsQL on the same data for Ask, so in
SANset's brain settings this server is best left off (`disabled: true`, below).

## Grafana MCP (github.com/grafana/mcp-grafana)

Service account in Grafana with role **Viewer**. `--disable-write` removes every write tool (including the
Assistant tools). `--enabled-tools` replaces the default list, so name every category you want.

```yaml
args:
  - -t
  - streamable-http
  - --address=0.0.0.0:8000
  - --allowed-hosts=grafana-mcp.brain.svc:8000   # Host check: defaults to loopback only
  - --disable-write
  - --enabled-tools=search,datasource,prometheus,dashboard,alerting,annotations,navigation
  - --usage-stats=disabled                       # on by default: reports to Grafana Labs every 4 h
  - --tls-ca-file=/etc/ca/corp-ca.pem            # Grafana's CA
env:
  - {name: GRAFANA_URL, value: "https://grafana.corp.local"}
  - {name: GRAFANA_SERVICE_ACCOUNT_TOKEN, valueFrom: {secretKeyRef: {name: brain-mcp, key: grafana-sa-token}}}
  - {name: MCP_GRAFANA_SERVER_TOKEN, valueFrom: {secretKeyRef: {name: brain-mcp, key: grafana-mcp-token}}}
  - {name: DO_NOT_TRACK, value: "1"}             # belt and braces for the usage stats
```

Leave `OTEL_EXPORTER_OTLP_ENDPOINT` unset (traces and logs export only when it is set). For SANset's
data source the queries are MetricsQL: `query_prometheus` passes them through.

## kubernetes-mcp-server (github.com/containers/kubernetes-mcp-server)

Current releases take settings from TOML only; `--port`, `--read-only`, `--disable-destructive`,
`--toolsets` were dropped as flags (docs/configuration-changes.md upstream). Older releases still take
the flags (`--read-only --disable-destructive --port 8080`). With `read_only = true` only tools marked
`readOnlyHint` are registered (`disable_destructive` then adds nothing, set it anyway for older builds).

```toml
# /etc/kubernetes-mcp-server/config.toml  (run: kubernetes-mcp-server --config /etc/kubernetes-mcp-server/config.toml)
port = "8080"
read_only = true
disable_destructive = true
toolsets = ["core"]                 # not config (kubeconfig tools), not helm
kubeconfig = "/etc/kubernetes-mcp-server/kubeconfig"   # one per OpenShift cluster, or leave empty in-cluster
stateless = true

[[denied_resources]]
group = ""
version = "v1"
kind = "Secret"
```

The real guard is RBAC: bind its ServiceAccount (or the kubeconfig's user) to the built-in `view`
ClusterRole, which already excludes Secrets. It has no token auth of its own (OAuth only): allow only the
brain's pods to reach it with a NetworkPolicy. No `[telemetry]` table and no `OTEL_*` variables: nothing
leaves.

## ONTAP MCP (github.com/NetApp/ontap-mcp)

It reads ONTAP live (REST), so it adds load on the clusters: keep its budget small. `--read-only` registers
read tools only. Give it a user with a read-only role, so even a bug cannot write:

```
security login role create -vserver <cluster> -role mcp_ro -cmddirname DEFAULT -access readonly
security login create -vserver <cluster> -user-or-group-name mcp-ro -application http -role mcp_ro -authentication-method password
```

(or the built-in `readonly` role). `ontap.yaml`, mounted at `/opt/mcp/ontap.yaml`; passwords in a
`credentials_file` from a Secret:

```yaml
Pollers:
  ontap01:
    addr: ontap01.corp.local
    credentials_file: /etc/ontap-mcp/credentials.yaml   # same shape: Pollers: {ontap01: {username, password}}
  ontap02:
    addr: ontap02.corp.local
    credentials_file: /etc/ontap-mcp/credentials.yaml
```

```yaml
args: [start, --port, "8083", --host, 0.0.0.0, --read-only, --json-response]
```

`--json-response` answers plain JSON instead of an event stream (SANset reads both). Unverified: the option
for the ONTAP CA (the docs show only `use_insecure_tls`; do not set it), and any telemetry or update check:
run `docker run --rm <image> start --help` on the mirrored tag. Client auth is OAuth (`McpAuth` in
`ontap.yaml`) or none: NetworkPolicy.

## Harvest MCP (github.com/NetApp/harvest, `mcp/`)

Reads Harvest's metrics from its time-series DB: Harvest's own Prometheus/VictoriaMetrics
(`harvest.external.url`), or SANset's vmauth when Harvest writes into SANset's VictoriaMetrics.

```yaml
args: [start, --http, --port, "8082", --host, 0.0.0.0]
env:
  - {name: HARVEST_TSDB_URL, value: "http://<release>-vmauth.<sanset-namespace>.svc:8427"}   # or Harvest's DB
  - {name: HARVEST_TSDB_LABEL_FILTER, value: 'job="harvest"'}   # only when the DB holds other series; use your label
  # - {name: HARVEST_TSDB_CA_FILE, value: /etc/ca/corp-ca.pem}
  # Do NOT set HARVEST_RULES_PATH: with it the server adds create/update/delete_alert_rule and reload_prometheus_rules.
```

It has no client auth and answers CORS `*`: only the brain's pods may reach it (NetworkPolicy). The source
makes no call other than to `HARVEST_TSDB_URL`. `.mcp.json`: `"harvest": {"type": "http", "url": "http://harvest-mcp.brain.svc:8082"}`
(no `/mcp` path).

## In SANset's brain settings

When the team's `.mcp.json` carries these, SANset's Ask can call them too (docs/brain.md), inside its
read-only guard (it hides `create_*`, `update_*`, `delete_*`, `reload_*`, `pods_exec`... whatever the server
says) and budgets. Suggested:

```yaml
brain:
  servers:
    - {name: victoriametrics, disabled: true}   # Ask has query_metrics over the same data
    - {name: kubernetes, disabled: true}        # Ask has openshift_volumes and pvc_fullness
    - {name: grafana, calls_per_minute: 10, max_concurrent: 1}
    - {name: harvest, calls_per_minute: 20, max_concurrent: 2}
    - {name: ontap, calls_per_minute: 10, max_concurrent: 1}   # live ONTAP reads
```

## Assumptions to check on site

- Image tags and flags of the mirrored versions (`--help` on each).
- Service names and namespace of SANset's vmauth (`<release>-vmauth`, port 8427 in the chart).
- Which label tells Harvest's series apart in a shared DB (`HARVEST_TSDB_LABEL_FILTER`).
- ONTAP MCP: CA option and any outbound call (not in its docs).
- Whether the brain's pods may reach these services (NetworkPolicy, as for the other brain servers).
